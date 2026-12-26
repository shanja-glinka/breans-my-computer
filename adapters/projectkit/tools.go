package projectkit

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// The home of a command behind the guard is empty and goes away after it, so every tool is told two things (D-243): where the packages it
// brings lie, in the cache of the project, or a run without the network does not find what an installation brought; and where the person
// keeps the tool itself, or it does not start.

// systemCertificates is the file of the certificates every program of the system trusts, where macOS and some of Linux keep it.
const systemCertificates = "/etc/ssl/cert.pem"

// toolEnv is the environment of the tools of every stack; home and tmp are the ones of the run.
func (k *Kit) toolEnv(f fence, home, tmp string) []string {
	at := func(in string) string { return filepath.Join(f.cache, filepath.FromSlash(in)) }
	env := []string{
		"GOFLAGS=-buildvcs=false -modcacherw", "DOTNET_CLI_TELEMETRY_OPTOUT=1", "DOTNET_NOLOGO=1", "DOTNET_CLI_USE_MSBUILD_SERVER=0", "MSBUILDDISABLENODEREUSE=1", "UseSharedCompilation=false",
		"NuGetAudit=false",                                                  // a run has no network to ask about
		"EnableSourceControlManagerQueries=false", "EnableSourceLink=false", // the build reads the configuration of the repository, which is closed
		"TASK_TEMP_DIR=" + tmp, "DENO_NO_UPDATE_CHECK=1",
	}
	for name, in := range map[string]string{
		"npm_config_cache": "npm", "COREPACK_HOME": "corepack", "PNPM_HOME": "pnpm", "YARN_GLOBAL_FOLDER": "yarn", "YARN_CACHE_FOLDER": "yarn-cache",
		"BUN_INSTALL_CACHE_DIR": "bun", "DENO_DIR": "deno",
		"GOCACHE": "go-build", "GOMODCACHE": "go-mod", "CARGO_HOME": "cargo",
		"UV_CACHE_DIR": "uv", "UV_PYTHON_INSTALL_DIR": "python", "PIP_CACHE_DIR": "pip", "POETRY_CACHE_DIR": "poetry",
		"PYTHONPYCACHEPREFIX": "pycache", // the compiled parts are no change of the project
		"COMPOSER_HOME":       "composer", "COMPOSER_CACHE_DIR": "composer/cache",
		"GRADLE_USER_HOME": "gradle", "MAVEN_USER_HOME": "maven", "NUGET_PACKAGES": "nuget", "DOTNET_CLI_HOME": "dotnet",
		"BUNDLE_USER_HOME": "bundle", "BUNDLE_PATH": "gems", // the gems of the system are not written
		"HEX_HOME": "hex", "MIX_HOME": "mix", "PUB_CACHE": "pub", "XDG_CACHE_HOME": "xdg",
	} {
		env = append(env, name+"="+at(in))
	}
	maven := "-Dmaven.repo.local=" + at("maven/repository")
	// Java asks the account for both folders and not the environment.
	env = append(env, "JAVA_TOOL_OPTIONS=-Djava.io.tmpdir="+tmp+" -Duser.home="+home)
	if f.out {
		// Gradle speaks with its daemon over this computer, which is closed to an installation: with the same memory it does the work itself.
		env = append(env, "GRADLE_OPTS=-Dorg.gradle.daemon=false '-Dorg.gradle.jvmargs=-Xms64m -Xmx2g' -Xms64m -Xmx2g")
		env = append(env, "GOPROXY=https://proxy.golang.org,direct")
		if _, err := os.Stat(systemCertificates); err == nil {
			env = append(env, "HEX_CACERTS_PATH="+systemCertificates) // Mix asks the keychain of macOS for them, which is closed
		}
	} else {
		// A run takes what the installation brought and says at once what is missing.
		env = append(env, "GOPROXY=off", "CARGO_NET_OFFLINE=true", "UV_OFFLINE=1", "HEX_OFFLINE=1", "MISE_OFFLINE=1")
		maven = "-o " + maven
	}
	env = append(env, "MAVEN_ARGS="+maven, "MAVEN_OPTS=-Dmaven.repo.local="+at("maven/repository")) // before 3.9 Maven reads the second alone
	return append(env, k.rootEnv(f, home)...)
}

// rootEnv names the folders of the person in which a chooser of versions keeps the tools; the project only reads them (homeTools).
func (k *Kit) rootEnv(f fence, home string) []string {
	var env []string
	first := func(in string) string {
		for _, h := range k.homes() {
			if at := filepath.Join(h, filepath.FromSlash(in)); isDir(at) {
				return at
			}
		}
		return ""
	}
	for _, root := range [][2]string{
		{"RUSTUP_HOME", ".rustup"}, {"PYENV_ROOT", ".pyenv"}, {"RBENV_ROOT", ".rbenv"}, {"VOLTA_HOME", ".volta"}, {"SDKMAN_DIR", ".sdkman"},
	} {
		if at := first(root[1]); at != "" {
			env = append(env, root[0]+"="+at)
		}
	}
	if at := first(".local/share/mise"); at != "" {
		// The project names its versions in a file of its own, which mise asks to be trusted.
		env = append(env, "MISE_DATA_DIR="+at, "MISE_TRUSTED_CONFIG_PATHS="+f.folder)
		writeMiseDefaults(at, home, filepath.Join(f.cache, "mix"))
	}
	// /usr/bin/java of macOS finds the Java of the system alone, and any other by this name.
	if at := k.javaHome(); at != "" {
		env = append(env, "JAVA_HOME="+at)
	}
	return env
}

// javaHome is a Java that lies apart from PATH: the one of SDKMAN, of an editor or of Homebrew, which leaves its versions aside; ""
// without any.
func (k *Kit) javaHome() string {
	var places []string
	for _, h := range k.homes() {
		brought, _ := filepath.Glob(filepath.Join(h, "Library", "Java", "JavaVirtualMachines", "*", "Contents", "Home"))
		places = append(append(places, filepath.Join(h, ".sdkman", "candidates", "java", "current")), brought...)
	}
	for _, brew := range []string{"/opt/homebrew", "/usr/local"} {
		versions, _ := filepath.Glob(brew + "/opt/openjdk*/libexec/openjdk.jdk/Contents/Home")
		slices.SortFunc(versions, func(a, b string) int { return len(a) - len(b) }) // the one without a number is the newest
		places = append(places, versions...)
	}
	if i := slices.IndexFunc(places, isDir); i >= 0 {
		return places[i]
	}
	return ""
}

// writeMiseDefaults tells mise which version to start where the project names none: the newest installed one. The settings of the person
// say it too, but they may hold secrets in their variables. Beside Elixir mise names a folder of its own for the tools of Mix, which is
// only read here: mix is the one of the project.
func writeMiseDefaults(data, home, mix string) {
	var text strings.Builder
	installed, _ := os.ReadDir(filepath.Join(data, "installs"))
	for _, e := range installed {
		if slices.Contains([]string{"node", "python", "ruby", "go", "java", "rust", "erlang", "elixir", "bun", "deno", "php", "dart", "gradle", "maven", "dotnet", "kotlin"}, e.Name()) &&
			isDir(filepath.Join(data, "installs", e.Name(), "latest")) {
			text.WriteString(e.Name() + " = \"latest\"\n")
		}
	}
	dir := filepath.Join(home, ".config", "mise")
	if text.Len() > 0 && os.MkdirAll(dir, 0o700) == nil {
		env := fmt.Sprintf("\n[env]\nMIX_HOME = { value = %q, tools = true }\nMIX_ARCHIVES = { value = %q, tools = true }\n", mix, filepath.Join(mix, "archives"))
		_ = os.WriteFile(filepath.Join(dir, "config.toml"), []byte("[tools]\n"+text.String()+env), 0o600) // without it mise says what it misses
	}
}

func isDir(at string) bool {
	st, err := os.Stat(at) //nolint:gosec // a fixed place of tools or a folder of PATH
	return err == nil && st.IsDir()
}
