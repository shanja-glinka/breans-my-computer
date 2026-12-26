package projectkit

import (
	"encoding/json"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/projectdeps"
)

// language is one way projects are built and run (D-243). All the kit knows of it is one row of the table below: the files it is
// recognized by, the managers that install its packages (languagesets.go), the programs it needs and the names a run takes. A new
// language is a new row.
type language struct {
	// word is what the stack of a folder calls its runner, "" for a language that is only recognized. prefix stands before a name an
	// earlier source of the same folder has taken.
	word, prefix string
	marks        []mark
	// above are the files that make a folder answer for the ones below it: a workspace, a solution, a build of several modules.
	above []above
	sets  []manager
	// pick chooses among the managers whose files lie in one folder; nil takes all of them.
	pick func(folder, dir string, have []string) []string
	// needs are the programs of a folder that has the files of no manager.
	needs []need
	names func(k *Kit, v view) []named
	// declared says a project runs by it only what it names there itself; topOnly, that the stack counts it at the top alone.
	declared, topOnly bool
}

// mark is a file a language is recognized by, with the technology it tells of.
type mark struct{ file, tech string }

// above is a file with a word that must stand in it, "" for any.
type above struct{ file, text string }

// need is a program without which a command does not start: any one of programs will do, and so will a script of the project itself
// (wrapper). word is what the stack calls it when it is missing.
type need struct {
	word     string
	programs []string
	wrapper  string
}

// named is a name a run takes, with the command behind it: start, or else the program of the last need, and then args.
type named struct {
	name  string
	full  string // the name with the prefix of its source; it is always taken
	needs []need
	start []string
	args  []string
	env   []string
	// shell is a script that gets the whole command as its words and starts it.
	shell string
}

// view is one folder of a project as the table reads it.
type view struct {
	folder, dir string   // folder is "" for a folder that is only looked at, never run in
	names       []string // its files
	// has reports a file or a folder below it, by a path that may be a pattern; read returns the text of a file.
	has  func(pattern string) bool
	read func(name string) ([]byte, error)
}

// portMark stands in the words of a server for the port only a look knows.
const portMark = "\x00port"

func needOf(word string, programs ...string) need { return need{word: word, programs: programs} }

func pythonNeeds() []need { return []need{needOf("python", "python3")} }
func phpNeeds() []need    { return []need{needOf("php", "php")} }
func gradleNeeds() []need {
	return []need{needOf("java", java), {word: "gradle", programs: []string{"gradle"}, wrapper: "gradlew"}}
}

func mavenNeeds() []need {
	return []need{needOf("java", java), {word: "maven", programs: []string{"mvn"}, wrapper: "mvnw"}}
}

// languages is the table, in the order a name is looked up.
func languages() []language {
	return []language{
		{
			word: node, marks: []mark{{manifest, node}, {bunLock, node}, {bunLockOld, node}},
			sets: nodeManagers(), pick: chosen, names: packageNames, declared: true,
		},
		{
			word: "php", prefix: "composer", marks: []mark{{"composer.json", "php"}, {composerLock, "php"}, {"artisan", "laravel"}},
			sets: phpManagers(), needs: append(phpNeeds(), needOf(composer, composer)), names: phpNames,
		},
		{
			word: "python", prefix: "python",
			marks: []mark{{pyproject, "python"}, {uvLock, "python"}, {poetryLock, "python"}, {"requirements*.txt", "python"}, {"setup.py", "python"}, {"manage.py", "django"}},
			sets:  pythonManagers(), pick: chosenPython, needs: pythonNeeds(), names: pythonNames,
		},
		{marks: []mark{{"Pipfile", "python"}}},
		{word: golang, prefix: golang, marks: []mark{{goMod, golang}}, sets: goManagers(), needs: []need{needOf(golang, golang)}, names: goNames},
		{
			word: cargo, prefix: cargo, marks: []mark{{cargoToml, "rust"}}, above: []above{{cargoToml, "[workspace"}},
			sets: rustManagers(), needs: []need{needOf(cargo, cargo)}, names: rustNames,
		},
		{
			word: gradle, prefix: gradle, marks: []mark{{"gradlew", "java"}, {"build.gradle", "java"}, {"settings.gradle", "java"}, {"build.gradle.kts", "kotlin"}, {"settings.gradle.kts", "kotlin"}},
			above: []above{{"settings.gradle", ""}, {"settings.gradle.kts", ""}},
			sets:  gradleManagers(), needs: gradleNeeds(), names: gradleNames,
		},
		{
			word: maven, prefix: maven, marks: []mark{{"mvnw", "java"}, {pomXML, "java"}}, above: []above{{pomXML, "<module"}},
			sets: mavenManagers(), needs: mavenNeeds(), names: mavenNames,
		},
		{marks: []mark{{"*.kt", "kotlin"}}},
		{
			word: dotnet, prefix: dotnet, marks: []mark{{"*.sln", dotnet}, {"*.slnx", dotnet}, {"*.csproj", dotnet}, {"*.fsproj", dotnet}},
			above: []above{{"*.sln", ""}, {"*.slnx", ""}},
			sets:  dotnetManagers(), needs: []need{needOf(dotnet, dotnet)}, names: dotnetNames,
		},
		{
			word: ruby, prefix: ruby, marks: []mark{{gemfile, ruby}, {gemfileLock, ruby}},
			sets: rubyManagers(), needs: rubyNeeds(), names: rubyNames,
		},
		{marks: []mark{{"Package.swift", "swift"}}},
		{word: "make", prefix: "make", marks: marksOf("make", makefiles()), needs: []need{needOf("make", "make")}, names: targetNames(makefiles(), makeTargets, needOf("make", "make")), declared: true},
		{word: "just", prefix: "just", marks: marksOf("just", justfiles()), needs: []need{needOf("just", "just")}, names: targetNames(justfiles(), justRecipes, needOf("just", "just")), declared: true},
		{word: "task", prefix: "task", marks: marksOf("task", taskfiles()), needs: []need{needOf("task", "task", "go-task")}, names: targetNames(taskfiles(), taskNames, needOf("task", "task", "go-task")), declared: true},
		{word: "scripts", prefix: "sh", marks: []mark{{"*.sh", ""}}, names: shellNames, declared: true, topOnly: true},
	}
}

func marksOf(tech string, files []string) []mark {
	out := make([]mark, len(files))
	for i, f := range files {
		out[i] = mark{f, tech}
	}
	return out
}

// file returns the file of the folder that fits the first of the patterns any file fits, "" for none.
func (v view) file(patterns ...string) string {
	for _, p := range patterns {
		if i := slices.IndexFunc(v.names, func(name string) bool { ok, _ := path.Match(p, name); return ok }); i >= 0 {
			return v.names[i]
		}
	}
	return ""
}

// here reports a folder with a file of the language.
func (l language) here(v view) bool {
	return slices.ContainsFunc(l.marks, func(m mark) bool { return v.file(m.file) != "" })
}

// answers reports a folder that stands for the ones below it.
func (l language) answers(v view) bool {
	return slices.ContainsFunc(l.above, func(a above) bool {
		name := v.file(a.file)
		if name == "" || a.text == "" {
			return name != ""
		}
		raw, err := v.read(name)
		return err == nil && strings.Contains(string(raw), a.text)
	})
}

// covered reports a folder one above it answers for.
func (l language) covered(folder, dir string) bool {
	for at := dir; len(l.above) > 0 && at != "."; {
		at = path.Dir(at)
		if v, err := viewOf(folder, at); err == nil && l.answers(v) {
			return true
		}
	}
	return false
}

// viewOf reads a folder of a copy. A link that leads out of the copy is as good as missing.
func viewOf(folder, dir string) (view, error) {
	root, err := os.OpenRoot(folder)
	if err != nil {
		return view{}, err
	}
	defer func() { _ = root.Close() }()
	entries, err := fs.ReadDir(root.FS(), dir)
	if err != nil {
		return view{}, err
	}
	v := view{folder: folder, dir: dir}
	for _, e := range entries {
		if e.Type().IsRegular() || e.Type()&os.ModeSymlink != 0 {
			v.names = append(v.names, e.Name())
		}
	}
	v.read = func(name string) ([]byte, error) { return readInside(folder, path.Join(dir, name), maxManifest) }
	v.has = func(pattern string) bool {
		root, err := os.OpenRoot(folder)
		if err != nil {
			return false
		}
		defer func() { _ = root.Close() }()
		sub, err := fs.Sub(root.FS(), dir) // the name of the folder itself may hold the signs of a pattern
		if err != nil {
			return false
		}
		found, _ := fs.Glob(sub, pattern)
		return len(found) > 0
	}
	return v, nil
}

// called lists the names a run takes in a folder, in the order they are looked up. A name an earlier source has goes with the prefix of
// its own one.
func (k *Kit) called(v view) []named {
	var out []named
	taken := map[string]bool{}
	for _, l := range languages() {
		if l.names == nil || !l.here(v) {
			continue
		}
		for _, n := range l.names(k, v) {
			if strings.HasPrefix(n.name, "-") || strings.ContainsFunc(n.name, func(r rune) bool { return r < ' ' || r == 0x7f }) {
				continue
			}
			if l.prefix != "" {
				n.full = l.prefix + ":" + n.name
			}
			if taken[n.name] {
				n.name = n.full
			}
			if n.name == "" || taken[n.name] {
				continue
			}
			taken[n.name] = true
			out = append(out, n)
		}
	}
	return out
}

// starts finds the programs of the needs: words start the last of them, missing are the ones this computer does not have.
func (k *Kit) starts(v view, needs []need) (words []string, missing []need) {
	for _, n := range needs {
		if n.wrapper != "" && v.file(n.wrapper) != "" {
			words = []string{"/bin/sh", n.wrapper} // it is a script of the shell, whether or not the project kept its right to run
			continue
		}
		found := false
		for _, program := range n.programs {
			if words, found = k.manager(program); found {
				break
			}
		}
		if !found {
			missing = append(missing, n)
		}
	}
	return words, missing
}

// packageNames are the scripts of package.json.
func packageNames(_ *Kit, v view) []named {
	pkg, err := readManifest(v.read(manifest))
	if err != nil {
		return nil
	}
	by, shell := npm, "" // a folder that is only looked at asks for its manager itself
	if v.folder != "" {
		by = managerOf(v.folder, v.dir)
	}
	if by == bun {
		shell = bunRun
	}
	var out []named
	for _, name := range slices.Sorted(maps.Keys(pkg.Scripts)) {
		if pkg.runs(name) {
			out = append(out, named{name: name, needs: managerNamed(by).needs, args: []string{"run", name}, env: managerEnv(by), shell: shell})
		}
	}
	return out
}

// bunRun starts a script of package.json for Bun. "bun run" reads every folder above the project first and stops at one that is closed, and
// behind the guard they all are. So a bun that runs the scripts itself goes before the real one, for the scripts that call it again; what
// is no script it leaves to the real one. A package that asks for Node gets Bun where there is no Node, as Bun does it.
const bunRun = `mkdir -p "$TMPDIR/bun" && cat > "$TMPDIR/bun/bun" <<'END' || exit 1
#!/bin/sh
at=$PWD
while [ ! -f "$at/package.json" ] && [ "$at" != / ]; do at=$(dirname "$at"); done
name= taken=0
case "$1" in
  run) for word; do
      taken=$((taken + 1))
      case "$word" in run) [ $taken -gt 1 ] && name=run && break ;; -*) ;; *) name=$word; break ;; esac
    done ;;
  x) if [ -n "$2" ] && [ -x "$at/node_modules/.bin/$2" ]; then tool=$2; shift 2; exec "$at/node_modules/.bin/$tool" "$@"; fi ;;
  test|repl|exec|install|i|ci|add|a|remove|rm|update|audit|outdated|link|unlink|publish|patch|pm|info|why|build|init|create|c|upgrade|feedback|-*) ;;
  *) name=$1 taken=1 ;;
esac
line=
if [ -n "$name" ]; then
  line=$(BREANS_AT=$at BREANS_NAME=$name "$BREANS_BUN" --no-install -e 'const n = process.env.BREANS_NAME, s = require(process.env.BREANS_AT + "/package.json").scripts ?? {};
if (typeof s[n] === "string") console.log([s["pre" + n], s[n] + " \"$@\"", s["post" + n]].filter(Boolean).join(" && "))')
fi
[ -n "$line" ] || exec "$BREANS_BUN" "$@"
shift $taken
cd "$at" && PATH="$at/node_modules/.bin:$PATH" exec /bin/sh -c "$line" "$name" "$@"
END
printf '#!/bin/sh\nexec bun x "$@"\n' > "$TMPDIR/bun/bunx"
command -v node > /dev/null || printf '#!/bin/sh\nexec "$BREANS_BUN" "$@"\n' > "$TMPDIR/bun/node"
chmod +x "$TMPDIR/bun/"*
export BREANS_BUN="$1"; shift
PATH="$TMPDIR/bun:$PATH" exec bun "$@"`

// goNames are the ones of the program go itself.
func goNames(_ *Kit, _ view) []named {
	scripts := goScripts()
	var out []named
	for _, name := range slices.Sorted(maps.Keys(scripts)) {
		out = append(out, named{name: name, needs: []need{needOf(golang, golang)}, args: scripts[name]})
	}
	return out
}

// phpNames are the scripts of composer.json, but for the events of an installation and the setup of a computer, and the usual names
// they leave out.
func phpNames(_ *Kit, v view) []named {
	var file struct {
		Scripts map[string]any `json:"scripts"`
	}
	raw, _ := v.read("composer.json")
	_ = json.Unmarshal(raw, &file)
	var out []named
	for _, name := range slices.Sorted(maps.Keys(file.Scripts)) {
		if name != "setup" && !strings.HasPrefix(name, "pre-") && !strings.HasPrefix(name, "post-") {
			out = append(out, named{name: name, needs: append(phpNeeds(), needOf(composer, composer)), args: []string{"run-script", "--no-interaction", "--timeout=0", name}})
		}
	}
	php := func(name string, args ...string) {
		if _, own := file.Scripts[name]; !own {
			out = append(out, named{name: name, needs: phpNeeds(), args: args})
		}
	}
	artisan := v.file("artisan") != ""
	switch {
	case artisan:
		php("test", "artisan", "test")
	case v.has("vendor/bin/pest"):
		php("test", "vendor/bin/pest")
	case v.has("vendor/bin/phpunit"):
		php("test", "vendor/bin/phpunit")
	}
	if artisan {
		php("serve", "artisan", "serve", "--host=127.0.0.1", "--port="+portMark, "--no-reload")
	}
	return out
}

// pythonNames are the usual ones of Python. They run in the environment of the project; a project without packages runs by the Python of
// the computer.
func pythonNames(_ *Kit, v view) []named {
	venv := venvOf(v)
	var out []named
	add := func(name string, args ...string) {
		n := named{name: name, needs: pythonNeeds(), args: append([]string{"-m"}, args...)}
		if args[0] == "manage.py" {
			n.args = args
		}
		if venv != "" {
			n.needs, n.start = nil, []string{filepath.Join(v.folder, filepath.FromSlash(venv), "bin", "python")}
		}
		out = append(out, n)
	}
	installed := func(name string) bool {
		if venv == "" {
			return false
		}
		at, err := viewOf(v.folder, venv)
		return err == nil && at.has("lib/python*/site-packages/"+name)
	}
	manage := v.file("manage.py") != ""
	switch {
	case installed("pytest") && (!manage || installed("pytest_django")):
		add("test", "pytest")
	case manage:
		add("test", "manage.py", "test", "--noinput")
	case v.file("test*.py") != "":
		add("test", "unittest", "discover")
	case v.has("tests/__init__.py"):
		add("test", "unittest", "discover", "-s", "tests", "-t", ".")
	case v.has("tests/test*.py"):
		add("test", "unittest", "discover", "-s", "tests")
	}
	if manage {
		add("check", "manage.py", "check")
		add("runserver", "manage.py", "runserver", "127.0.0.1:"+portMark, "--noreload")
		return out
	}
	for _, module := range []string{"main", "app", "api", "server", "asgi", "wsgi", "app/main", "app/__init__", "src/main"} {
		raw, err := v.read(module + ".py")
		if err != nil {
			continue
		}
		name := strings.TrimSuffix(strings.ReplaceAll(module, "/", "."), ".__init__")
		if app := fastAPI.FindSubmatch(raw); app != nil && installed("uvicorn") {
			add("serve", "uvicorn", name+":"+string(app[1]), "--host", "127.0.0.1", "--port", portMark)
			break
		}
		if app := flask.FindSubmatch(raw); app != nil {
			if len(app[1]) > 0 {
				name += ":" + string(app[1])
			}
			add("serve", "flask", "--app", name, "run", "--host", "127.0.0.1", "--port", portMark)
			break
		}
	}
	return out
}

var (
	fastAPI = regexp.MustCompile(`(?m)^([A-Za-z_]\w*)\s*(?::[^=\n]+)?=\s*(?:fastapi\.)?FastAPI\(`)
	flask   = regexp.MustCompile(`(?m)^(?:([A-Za-z_]\w*)\s*(?::[^=\n]+)?=\s*(?:flask\.)?Flask\(|def create_app\()`)
)

// venvOf is the environment of Python the folder works in, from the top of the copy: its own or the one of a workspace above it.
func venvOf(v view) string {
	for at := v.dir; v.folder != ""; at = path.Dir(at) {
		if dir := path.Join(at, projectdeps.VenvName); isDir(filepath.Join(v.folder, filepath.FromSlash(dir), "bin")) {
			return dir
		}
		if at == "." {
			break
		}
	}
	return ""
}

func rustNames(k *Kit, _ view) []named {
	var out []named
	for _, name := range []string{"build", "check", "clippy", "test"} {
		if _, ok := k.program("cargo-clippy"); name == "clippy" && !ok {
			continue
		}
		out = append(out, named{name: name, needs: []need{needOf(cargo, cargo)}, args: []string{name}})
	}
	return out
}

// gradleNames: assemble is the build without the tests.
func gradleNames(_ *Kit, _ view) []named {
	run := func(task string) []string { return []string{"--offline", "--no-daemon", "--console=plain", task} }
	return []named{{name: "build", needs: gradleNeeds(), args: run("assemble")}, {name: "test", needs: gradleNeeds(), args: run("test")}}
}

func mavenNames(_ *Kit, _ view) []named {
	return []named{
		{name: "build", needs: mavenNeeds(), args: []string{"-o", "-B", "package", "-DskipTests"}},
		{name: "test", needs: mavenNeeds(), args: []string{"-o", "-B", "test"}},
	}
}

func dotnetNames(_ *Kit, v view) []named {
	needs := []need{needOf(dotnet, dotnet)}
	return []named{
		{name: "build", needs: needs, args: []string{"build", dotnetProject(v), dotnetAlone}},
		{name: "test", needs: needs, args: []string{"test", dotnetProject(v), dotnetAlone}},
	}
}

// dotnetProject is the file of a folder the program is given: with several of them it asks for one.
func dotnetProject(v view) string { return v.file("*.slnx", "*.sln", "*.csproj", "*.fsproj") }

// dotnetAlone keeps the work in one process: the others are spoken to through sockets in /tmp, which a command does not write.
const dotnetAlone = "-maxcpucount:1"

func rubyNames(_ *Kit, v view) []named {
	lock, _ := v.read(gemfileLock)
	gem := func(name string) bool { return strings.Contains(string(lock), "\n    "+name+" (") }
	exec := func(name string, args ...string) named {
		return named{name: name, needs: rubyNeeds(), args: append([]string{"exec"}, args...)}
	}
	rails := v.has("bin/rails")
	var out []named
	rakefile, _ := v.read(v.file("Rakefile", "rakefile"))
	switch {
	case gem("rspec-core") && v.has("spec"):
		out = append(out, exec("test", "rspec"))
	case rails && v.has("test"):
		out = append(out, exec("test", "rails", "test"))
	case gem("rake") && strings.Contains(strings.ToLower(string(rakefile)), "test"):
		out = append(out, exec("test", "rake", "test"))
	}
	if rails {
		out = append(out, exec("serve", "rails", "server", "-b", "127.0.0.1", "-p", portMark))
	}
	return out
}

// targetNames reads the names out of the first of files the folder has and gives each to the program of needs.
func targetNames(files []string, read func(text string) []string, needs ...need) func(k *Kit, v view) []named {
	return func(_ *Kit, v view) []named {
		name := v.file(files...)
		raw, err := v.read(name)
		if err != nil {
			return nil
		}
		var out []named
		for _, target := range read(string(raw)) {
			out = append(out, named{name: target, needs: needs, args: []string{target}})
		}
		return out
	}
}

// shellNames are the scripts of the shell that lie in the folder, each called by the name of its file.
func shellNames(_ *Kit, v view) []named {
	var out []named
	for _, name := range v.names {
		if !shellName.MatchString(name) {
			continue
		}
		raw, err := v.read(name)
		if err != nil {
			continue
		}
		shell := "/bin/sh"
		if first, _, _ := strings.Cut(string(raw), "\n"); strings.HasPrefix(first, "#!") && strings.Contains(first, "bash") {
			shell = "/bin/bash"
		}
		out = append(out, named{name: name, start: []string{shell, name}})
	}
	return out
}

var shellName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*\.sh$`)
