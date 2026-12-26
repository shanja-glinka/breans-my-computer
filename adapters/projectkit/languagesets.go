package projectkit

import (
	"context"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/projectdeps"
)

// The managers of packages (D-223, D-243) and the files that ask for them.
const (
	node = "node"
	npm  = "npm"
	pnpm = "pnpm"
	yarn = "yarn"
	bun  = "bun"

	golang   = "go"
	uv       = "uv"
	poetry   = "poetry"
	pip      = "pip"
	composer = "composer"
	cargo    = "cargo"
	java     = "java"
	gradle   = "gradle"
	maven    = "maven"
	dotnet   = "dotnet"
	ruby     = "ruby"
	bundler  = "bundler"

	npmLock      = "package-lock.json"
	pnpmLock     = "pnpm-lock.yaml"
	yarnLock     = "yarn.lock"
	bunLock      = "bun.lock"
	bunLockOld   = "bun.lockb"
	manifest     = "package.json"
	goMod        = "go.mod"
	uvLock       = "uv.lock"
	poetryLock   = "poetry.lock"
	requirements = "requirements.txt"
	pyproject    = "pyproject.toml"
	composerLock = "composer.lock"
	cargoToml    = "Cargo.toml"
	cargoLock    = "Cargo.lock"
	pomXML       = "pom.xml"
	gemfile      = "Gemfile"
	gemfileLock  = "Gemfile.lock"

	maxRequirements = 32
)

// manager is one way the packages of a project are installed: a part of the row of its language (languages).
type manager struct {
	name string
	// locks are the files that ask for the installation, as patterns; beside are the ones next to them that change what it brings, and
	// more finds others.
	locks, beside []string
	more          func(folder, dir string) []string
	// folder is the folder of packages beside the lock file, "" when they lie in the cache of the project alone; whole says the cache
	// holds nothing the packages need after the installation.
	folder string
	whole  bool
	// manifest is the file a package is named in; a change of it may leave the lock file behind. fresh reports the text of a manifest
	// that asks for this manager before there is a lock file.
	manifest string
	fresh    func(text string) bool
	needs    []need
	steps    func(i installing) []command
	// leaves are the folders the installation makes among the sources, as patterns.
	leaves []string
	// tree says a folder is installed with the ones below it (language.above), whose files count as its own.
	tree bool
	// certificates is the need of access.certificates.
	certificates bool
}

// installing is one installation: words start the manager, update lets it write its lock file.
type installing struct {
	folder, cache string
	set           projectdeps.Set
	words         []string
	update        bool
	view          view
}

func (i installing) with(more ...string) []string { return slices.Concat(i.words, more) }

// nodeManagers are in the order one is chosen for a folder.
func nodeManagers() []manager {
	of := func(name, word string, locks ...string) manager {
		return manager{
			name: name, locks: locks, folder: projectdeps.FolderName, manifest: manifest, needs: []need{needOf(word, name)}, steps: nodeSteps,
			whole: name == npm || name == bun,
		}
	}
	return []manager{of(pnpm, pnpm, pnpmLock), of(yarn, yarn, yarnLock), of(npm, node, npmLock), of(bun, bun, bunLock, bunLockOld)}
}

func goManagers() []manager {
	return []manager{{name: golang, locks: []string{goMod}, beside: []string{"go.sum"}, needs: []need{needOf(golang, golang)}, steps: func(i installing) []command {
		return []command{{argv: i.with("mod", "download")}}
	}}}
}

// pythonManagers are in the order one is chosen for a folder: it has one environment.
func pythonManagers() []manager {
	return []manager{
		{
			name: uv, locks: []string{uvLock}, beside: []string{".python-version"}, folder: projectdeps.VenvName, manifest: pyproject,
			fresh: func(text string) bool {
				return strings.Contains(text, "\n[project]") && !strings.Contains(text, "\n[tool.poetry")
			},
			needs: []need{needOf(uv, uv)}, leaves: []string{"*.egg-info"},
			steps: func(i installing) []command {
				if i.update {
					return []command{{argv: i.with("sync")}}
				}
				return []command{{argv: i.with("sync", "--locked")}}
			},
		},
		{
			name: poetry, locks: []string{poetryLock}, beside: []string{".python-version"}, folder: projectdeps.VenvName, manifest: pyproject,
			fresh: func(text string) bool { return strings.Contains(text, "\n[tool.poetry") },
			needs: []need{needOf(poetry, poetry)}, leaves: []string{"*.egg-info"}, steps: poetrySteps,
		},
		{
			name: pip, locks: []string{requirements}, beside: []string{".python-version"}, more: func(folder, dir string) []string {
				_, all := requirementFiles(folder, dir)
				return all
			},
			folder: projectdeps.VenvName, manifest: requirements,
			needs: []need{needOf("python", uv, "python3")}, leaves: []string{"*.egg-info"}, steps: pipSteps,
		},
	}
}

func phpManagers() []manager {
	return []manager{{
		name: composer, locks: []string{composerLock}, folder: projectdeps.VendorName, whole: true, manifest: "composer.json",
		needs: append(phpNeeds(), needOf(composer, composer)),
		steps: func(i installing) []command {
			more := []string{"--no-interaction", "--no-scripts", "--no-plugins", "--prefer-dist"}
			if i.update {
				return []command{{argv: slices.Concat(i.with("update", "--minimal-changes"), more)}}
			}
			return []command{{argv: slices.Concat(i.with("install"), more)}}
		},
	}}
}

func rustManagers() []manager {
	return []manager{{
		name: cargo, locks: []string{cargoLock}, manifest: cargoToml, fresh: func(string) bool { return true }, needs: []need{needOf(cargo, cargo)},
		steps: func(i installing) []command {
			if i.update {
				return []command{{argv: i.with("fetch")}}
			}
			return []command{{argv: i.with("fetch", "--locked")}}
		},
	}}
}

func gradleManagers() []manager {
	return []manager{{
		name: gradle, locks: []string{"gradlew", "settings.gradle", "settings.gradle.kts", "build.gradle", "build.gradle.kts"},
		beside: []string{"gradle.properties", "gradle.lockfile", "gradle/libs.versions.toml", "gradle/wrapper/gradle-wrapper.properties"},
		needs:  gradleNeeds(), tree: true, leaves: []string{".gradle", ".kotlin", "build"}, steps: gradleSteps,
	}}
}

func mavenManagers() []manager {
	return []manager{{
		name: maven, locks: []string{"mvnw", pomXML}, beside: []string{".mvn/extensions.xml", ".mvn/wrapper/maven-wrapper.properties"},
		needs: mavenNeeds(), tree: true, leaves: []string{"target"},
		steps: func(i installing) []command {
			return []command{
				{argv: i.with("-B", "dependency:go-offline", "test-compile")},
				{argv: slices.Concat([]string{"/bin/sh", "-c", mavenRunner, "sh"}, i.with("-B", "-fn", "test")), shown: "maven: the runner of the tests"},
			}
		},
	}}
}

func dotnetManagers() []manager {
	return []manager{{
		name: dotnet, locks: []string{"*.sln", "*.slnx", "*.csproj", "*.fsproj"},
		beside: []string{"global.json", "Directory.Packages.props", "Directory.Build.props", "Directory.Build.targets", "nuget.config", "NuGet.config", "NuGet.Config"},
		needs:  []need{needOf(dotnet, dotnet)}, tree: true, leaves: []string{"obj"}, certificates: true,
		steps: func(i installing) []command {
			return []command{{argv: i.with("restore", dotnetProject(i.view), dotnetAlone)}}
		},
	}}
}

// mavenRunner brings what starts the tests: Maven chooses it only when a test is about to start, so the tests are started on a Java that
// does nothing. That they do not pass says nothing here; that a package did not come does.
const mavenRunner = `java="$TMPDIR/idle/bin/java"; said="$TMPDIR/idle/said"
mkdir -p "$TMPDIR/idle/bin" && printf '#!/bin/sh\nexit 0\n' > "$java" && chmod +x "$java" || exit 1
"$@" -Djvm="$java" > "$said" 2>&1; ! grep 'Could not transfer' "$said"`

func rubyNeeds() []need { return []need{needOf(ruby, "bundle")} }

func rubyManagers() []manager {
	return []manager{{
		name: bundler, locks: []string{gemfileLock}, beside: []string{".ruby-version"}, manifest: gemfile, fresh: func(string) bool { return true }, needs: rubyNeeds(),
		steps: func(i installing) []command {
			c := command{argv: i.with("install")}
			if !i.update {
				c.env = []string{"BUNDLE_FROZEN=true"}
			}
			return []command{c}
		},
	}}
}

// managerNamed is the manager of a name, an empty one for a name of a later program.
func managerNamed(name string) manager {
	for _, l := range languages() {
		if i := slices.IndexFunc(l.sets, func(m manager) bool { return m.name == name }); i >= 0 {
			return l.sets[i]
		}
	}
	return manager{}
}

// chosenPython leaves one manager for a folder. The packages of a site of documentation are not the ones of the project.
func chosenPython(_, dir string, have []string) []string {
	for _, m := range pythonManagers() {
		if slices.Contains(have, m.name) && (m.name != pip || !slices.ContainsFunc(strings.Split(dir, "/"), func(part string) bool {
			return part == "docs" || part == "doc" || part != "." && strings.HasPrefix(part, ".")
		})) {
			return []string{m.name}
		}
	}
	return nil
}

// requirementFiles returns the files of requirements that are installed in a folder, by their names in it, and every file they lead to,
// from the top of the copy.
func requirementFiles(folder, dir string) (installed, all []string) {
	for _, name := range []string{requirements, "requirements-dev.txt", "requirements_dev.txt", "dev-requirements.txt", "requirements-test.txt", "requirements_test.txt", "test-requirements.txt"} {
		if _, err := readInside(folder, path.Join(dir, name), maxManifest); err == nil {
			installed, all = append(installed, name), append(all, path.Join(dir, name))
		}
	}
	for i := 0; i < len(all) && len(all) < maxRequirements; i++ {
		raw, _ := readInside(folder, all[i], maxManifest)
		for line := range strings.Lines(string(raw)) {
			for _, word := range []string{"--requirement", "--constraint", "-r", "-c"} {
				rest, ok := strings.CutPrefix(strings.TrimSpace(line), word)
				if !ok {
					continue
				}
				name := path.Join(path.Dir(all[i]), strings.Trim(rest, "= \t"))
				if filepath.IsLocal(filepath.FromSlash(name)) && !slices.Contains(all, name) {
					all = append(all, name)
				}
				break
			}
		}
	}
	return installed, all
}

// cacheGone reports a ready set a part of which lay in a cache that is no longer there: the modules of Go, the Python of an environment,
// a manager corepack brought.
func (k *Kit) cacheGone(folder string, set projectdeps.Set) bool {
	if managerNamed(set.Manager).whole {
		return false
	}
	born, there := k.cacheBorn(folder)
	return !there || set.At.Before(born)
}

// unlocked finds the projects that name packages and have no lock file yet. Only a participant who may write gets them installed: the
// manager writes the lock file.
func (k *Kit) unlocked(ctx context.Context, folder string, have []projectdeps.Set) []projectdeps.Set {
	var out []projectdeps.Set
	for _, l := range languages() {
		var manifests []string
		for _, m := range l.sets {
			if m.fresh != nil && !slices.Contains(manifests, m.manifest) {
				manifests = append(manifests, m.manifest)
			}
		}
		if len(manifests) == 0 {
			continue
		}
		names, _ := k.listed(ctx, folder, manifests...)
		for _, name := range names {
			dir := path.Dir(name)
			if slices.ContainsFunc(slices.Concat(have, out), func(s projectdeps.Set) bool {
				// A member of a workspace is installed with it.
				return slices.ContainsFunc(l.sets, func(m manager) bool { return m.name == s.Manager }) && (s.Dir == "." || s.Dir == dir || strings.HasPrefix(dir, s.Dir+"/"))
			}) {
				continue
			}
			raw, err := readInside(folder, name, maxManifest)
			if err != nil {
				continue
			}
			if i := slices.IndexFunc(l.sets, func(m manager) bool { return m.fresh != nil && m.fresh("\n"+string(raw)) }); i >= 0 {
				out = append(out, projectdeps.Set{Dir: dir, Manager: l.sets[i].name})
			}
		}
	}
	return out
}

// lackCause is the cause of an installation that did not start for want of a program, by the word of the program.
func lackCause(missing need) string {
	return map[string]string{
		node: projectdeps.CauseNoNPM, pnpm: projectdeps.CauseNoPNPM, yarn: projectdeps.CauseNoYarn, bun: projectdeps.CauseNoBun, golang: projectdeps.CauseNoGo,
		uv: projectdeps.CauseNoUV, poetry: projectdeps.CauseNoPoetry, "python": projectdeps.CauseNoPython, "php": projectdeps.CauseNoPHP, composer: projectdeps.CauseNoComposer,
		cargo: projectdeps.CauseNoCargo, java: projectdeps.CauseNoJava, gradle: projectdeps.CauseNoGradle, maven: projectdeps.CauseNoMaven,
		dotnet: projectdeps.CauseNoDotnet, ruby: projectdeps.CauseNoRuby,
	}[missing.word]
}

func nodeSteps(i installing) []command {
	berry := false
	if i.set.Manager == yarn {
		raw, err := readInside(i.folder, path.Join(i.set.Dir, yarnLock), maxLockFile)
		berry = err == nil && strings.Contains(string(raw), berryLockMarker)
	}
	c := command{argv: i.with(installWords(i.set.Manager, berry, i.update)...), env: managerEnv(i.set.Manager)}
	if i.set.Manager == pnpm {
		c.shown = printable(c.argv)
		c.argv = append(c.argv, "--store-dir="+filepath.Join(i.cache, "pnpm", "store")) // on another disk it would make one in the project
	}
	return []command{c}
}

func poetrySteps(i installing) []command {
	// The environment stays in the folder of the project, the one place a copy cleans.
	env := []string{"POETRY_VIRTUALENVS_CREATE=true", "POETRY_VIRTUALENVS_IN_PROJECT=true"}
	out := []command{{argv: i.with("install", "--no-interaction"), env: env}}
	if i.update {
		out = slices.Insert(out, 0, command{argv: i.with("lock", "--no-interaction"), env: env})
	}
	return out
}

// pipSteps install the requirements by uv, when it is there, or by the pip of Python itself.
func pipSteps(i installing) []command {
	var files []string
	names, _ := requirementFiles(i.folder, i.set.Dir)
	for _, name := range names {
		files = append(files, "-r", name)
	}
	if filepath.Base(i.words[0]) == uv {
		return []command{
			{argv: i.with("venv", "--seed", projectdeps.VenvName)},
			{argv: slices.Concat(i.with("pip", "install", "--python", projectdeps.VenvName), files)},
		}
	}
	python := filepath.Join(projectdeps.VenvName, "bin", "python")
	return []command{
		{argv: i.with("-m", "venv", projectdeps.VenvName)},
		{argv: slices.Concat([]string{python, "-m", "pip", "install", "--disable-pip-version-check"}, files)},
	}
}

// gradleFetch asks Gradle for the packages of every project of a build, for it has no command of its own for that. What a configuration
// cannot choose for itself is no fault of the project; a package that did not come is.
const gradleFetch = `allprojects { project ->
  tasks.register('breansFetch') {
    doLast {
      (project.buildscript.configurations + project.configurations).findAll { it.canBeResolved }.each { c ->
        c.incoming.artifactView { it.lenient(true) }.artifacts.failures.each { failure ->
          def said = []
          for (Throwable t = failure; t != null && said.size() < 20; t = t.cause) { said << String.valueOf(t.message) }
          def text = said.join('\n')
          if (text =~ /Could not (GET|HEAD|find|download|resolve all files)|UnknownHost|timed out/ && !(text =~ /project :/)) { throw new GradleException(text) }
          logger.info(text)
        }
      }
    }
  }
}
`

func gradleSteps(i installing) []command {
	// The script is written behind the guard: what the project may write the kit itself does not.
	const write = `at="$TMPDIR/breans.gradle"; printf %s "$1" > "$at" && shift && exec "$@" --init-script "$at" breansFetch`
	args := i.with("--no-daemon", "--console=plain", "--no-configuration-cache")
	// The Gradle launcher loads its instrumentation agent but the wrapper does not. A mismatch forks a daemon over a blocked local socket.
	if i.view.file("gradlew") != "" {
		args = append(args, "-Dorg.gradle.internal.instrumentation.agent=false")
	}
	return []command{{
		argv:  slices.Concat([]string{"/bin/sh", "-c", write, "sh", gradleFetch}, args),
		shown: "gradle: the packages of every configuration",
	}}
}

// dropMade takes away what the installation left beside the sources of the project: files that were not there before (list) and lie in
// a folder the manager is known to make. A build makes them again, and a delivery must not carry them.
func (k *Kit) dropMade(ctx context.Context, folder string, leaves []string, before map[string]fileState) {
	after, ok := k.changes(ctx, folder)
	root, err := os.OpenRoot(folder)
	if !ok || err != nil {
		return
	}
	defer func() { _ = root.Close() }()
	for name := range after {
		if _, was := before[name]; was || after[name].how != "??" || !slices.ContainsFunc(strings.Split(path.Dir(name), "/"), func(part string) bool {
			return slices.ContainsFunc(leaves, func(leaf string) bool { ok, _ := path.Match(leaf, part); return ok })
		}) {
			continue
		}
		_ = root.Remove(filepath.FromSlash(name))
		dir := path.Dir(name)
		for dir != "." && root.Remove(filepath.FromSlash(dir)) == nil { // the last file lets its folders go
			dir = path.Dir(dir)
		}
	}
}
