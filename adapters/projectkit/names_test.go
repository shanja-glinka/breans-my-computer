package projectkit

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/projectdeps"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/projectjobs"
)

func TestTargetNamesAreReadFromTheFiles(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		what string
		read func(string) []string
		text string
		want string
	}{
		{"make", makeTargets, `# a comment: no
VERSION := 1:2
URL = http://x
export PATH ::= a
.PHONY: test release.tag \\
	lint
all: build test ## everything
build test: main.o | dirs
	echo inner: no
main.o: main.c
%.o: %.c
$(OUT): x
debug: CFLAGS += -g
release.tag: ; echo
double:: a
define text
fake: x
endef
ifeq (a,b:c)
  lint:
endif
-f: x
../x: y
`, "all build test release.tag double lint"},
		{"just", justRecipes, `set shell := ["bash", "-c"]
port := "80:80"
alias b := build
text := '''
fake:
'''
# builds: no
build:
    echo inner:
@test filter="a:b" *rest: build
one name:
many +names:
some +names="x":
expr value=(port + ":1"):
_hidden:
[private]
secret:
[group('private'), no-cd]
lint:
[windows]
win:
[unix]
nix:
`, "build test some expr lint nix"},
		{"task", taskNames, `version: '3'
vars:
  fake: x
includes:
  docs: ./docs
tasks:
  # comment:
  default: echo hi
  docker:build:
    desc: "internal: true"
    cmds:
      - echo fake:x
  "quoted":
    cmds: [x]
  helper:
    internal: true
    cmds: [x]
  flow: {internal: true, cmds: [x]}
  start:*:
    cmds: [x]
  last:
    vars:
      internal: true
after:
  none: x
`, "default docker:build quoted last"},
	} {
		if got := strings.Join(c.read(c.text), " "); got != c.want {
			t.Errorf("%s: %q, want %q", c.what, got, c.want)
		}
	}
}

// A name goes to the first source of a folder that has it, and to any other with the prefix of that one; nothing the project does not
// name runs.
func TestScriptNamesAreLookedUpInTheirOrder(t *testing.T) {
	t.Parallel()
	bin, top := t.TempDir(), t.TempDir()
	for _, name := range []string{npm, composer, "php", golang, "make", "just", "task", cargo, "dotnet", "bundle", "python3"} {
		putStackFile(t, bin, name, "")
	}
	root, err := filepath.EvalSymlinks(top)
	if err != nil {
		t.Fatal(err)
	}
	k := standing(bin)
	k.Env = []string{"PATH=" + bin, "HOME=" + top}
	for name, body := range map[string]string{
		"package.json":          `{"scripts":{"test":"x","install":"x"}}`,
		"composer.json":         `{"scripts":{"test":"x","lint":["x"],"setup":"x","post-install-cmd":"x"}}`,
		"artisan":               "",
		"go.mod":                "module x\n",
		"Makefile":              "test install:\n\ttrue\n-f:\n",
		"justfile":              "lint:\n  x\n",
		"Taskfile.yml":          "tasks:\n  up: x\n",
		"check.sh":              "#!/usr/bin/env bash\n",
		"up.sh":                 "",
		"rust/Cargo.toml":       "[package]\n",
		"net/App.sln":           "",
		"net/App.csproj":        "",
		"rails/Gemfile.lock":    "GEM\n  specs:\n    rake (13.0)\n",
		"rails/Gemfile":         "",
		"rails/bin/rails":       "",
		"rails/test/a.rb":       "",
		"site/manage.py":        "",
		"flask/app.py":          "from flask import Flask\nweb = Flask(__name__)\n",
		"flask/setup.py":        "",
		"flask/tests/test_a.py": "",
		"[slug]/x.sh":           "",
	} {
		putStackFile(t, root, name, body)
	}
	for _, c := range []struct{ dir, name, want string }{
		{".", "test", "npm run test"},
		{".", "composer:test", "composer run-script --no-interaction --timeout=0 test"},
		{".", "go:test", "go test ./..."},
		{".", "make:test", "make test"},
		{".", "vet", "go vet ./..."},
		{".", "install", "make install"},
		{".", "lint", "composer run-script --no-interaction --timeout=0 lint"},
		{".", "just:lint", "just lint"},
		{".", "up", "task up"},
		{".", "check.sh", "bash check.sh"},
		{".", "sh:up.sh", "sh up.sh"},
		{".", "serve", "php artisan serve --host=127.0.0.1 --port=" + portMark + " --no-reload"},
		{"rust", "test", "cargo test"},
		{"net", "test", "dotnet test App.sln " + dotnetAlone},
		{"rails", "test", "bundle exec rails test"},
		{"rails", "serve", "bundle exec rails server -b 127.0.0.1 -p " + portMark},
		{"site", "runserver", "python3 manage.py runserver 127.0.0.1:" + portMark + " --noreload"},
		{"flask", "test", "python3 -m unittest discover -s tests"},
		{"flask", "serve", "python3 -m flask --app app:web run --host 127.0.0.1 --port " + portMark},
		{"[slug]", "x.sh", "sh x.sh"},
		{".", "setup", ""},
		{".", "post-install-cmd", ""},
		{".", "-f", ""},
		{".", "make:-f", ""},
		{".", "../x.sh", ""},
		{".", "test\nx", ""},
		{".", "", ""},
	} {
		cmd, err := k.script(t.Context(), projectjobs.Request{Folder: root, Dir: c.dir, Script: c.name})
		if c.want == "" {
			if err == nil {
				t.Errorf("%q in %s runs %q", c.name, c.dir, cmd.argv)
			}
			continue
		}
		if err != nil || printable(cmd.argv) != c.want {
			t.Errorf("%q in %s: %q %v, want %q", c.name, c.dir, cmd.argv, err, c.want)
		}
		if cmd.serves() != strings.Contains(c.want, portMark) {
			t.Errorf("%q: a server is not told from a check", c.name)
		}
	}
}

// The person is told what runs here and which programs are not there; without the guard nothing runs, whatever is there.
func TestStackNamesTheProgramsThatAreMissing(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		what, file, body     string
		names, runs, missing string
		programs             []string
	}{
		{"bun", "bun.lock", "", "node", "bun", "", []string{bun}},
		{"cargo", "Cargo.toml", "", "rust", "", "cargo", nil},
		{"maven", "pom.xml", "", "java", "maven", "", []string{java, "mvn"}},
		{"gradle wrapper", "gradlew", "", "java", "gradle", "", []string{java}},
		{"maven wrapper", "mvnw", "", "java", "maven", "", []string{java}},
		{"gradle without gradle", "build.gradle.kts", "", "kotlin", "", "gradle", []string{java}},
		{"ruby", "Gemfile.lock", "", "ruby", "", "ruby", nil},
		{"php", "composer.lock", "", "php", "", "composer", []string{"php"}},
		{"poetry", "pyproject.toml", "[tool.poetry]\n", "python", "", "poetry", []string{uv}},
		{"requirements", "requirements.txt", "", "python", "python", "", []string{uv}},
		{"make", "Makefile", "test:\n", "make", "", "make", nil},
		{"an empty Makefile", "Makefile", "A = 1\n", "make", "", "", nil},
		{"just scripts", "deploy.sh", "", "", "scripts", "", nil},
		{"swift", "Package.swift", "", "swift", "", "", nil},
	} {
		bin, root := t.TempDir(), t.TempDir()
		for _, name := range c.programs {
			putStackFile(t, bin, name, "")
		}
		putStackFile(t, root, c.file, c.body)
		if c.file == "bun.lock" {
			putStackFile(t, root, manifest, `{"scripts":{"test":"x"}}`)
		}
		s := &stackOf{kit: standing(bin)}
		root2, entries := openedStack(t, root)
		s.manager = s.look(root2, entries, true, true)
		slices.Sort(s.stack.Missing)
		if got := [3]string{strings.Join(s.stack.Names, " "), strings.Join(s.stack.Runs, " "), strings.Join(s.stack.Missing, " ")}; got != [3]string{c.names, c.runs, c.missing} {
			t.Errorf("%s: %q", c.what, got)
		}
		// Every word passes the closed lists of the contract.
		if n := workbridgev1.NormalizeFolderStack(&s.stack); len(n.Names) != len(s.stack.Names) || len(n.Runs) != len(s.stack.Runs) || len(n.Missing) != len(s.stack.Missing) {
			t.Errorf("%s: the contract drops a word of %+v", c.what, s.stack)
		}
	}
	root, k := t.TempDir(), standing(t.TempDir())
	putStackFile(t, root, "deploy.sh", "")
	k.probeCause = projectdeps.CauseNoBubblewrap
	if got := k.InspectStack(root); len(got.Runs) != 0 || !slices.Equal(got.Missing, []string{"bubblewrap"}) {
		t.Fatalf("%+v", got)
	}
	k.probeCause = projectdeps.CauseNoGuard
	if got := k.InspectStack(root); len(got.Runs) != 0 || !slices.Equal(got.Missing, []string{"guard"}) {
		t.Fatalf("%+v", got)
	}
}

// A build of several modules is installed once, at its top, and a change of any module asks for it again.
func TestSetsOfABuildAreTakenAtItsTop(t *testing.T) {
	t.Parallel()
	top := t.TempDir()
	p := &project{t: t, owner: filepath.Join(top, "own"), kit: newKit([]string{"PATH=/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin", "HOME=" + top}, top, nil)}
	p.write(p.owner, map[string]string{
		"jvm/settings.gradle": "", "jvm/app/build.gradle": "a", "mvn/pom.xml": "<modules><module>a</module></modules>", "mvn/a/pom.xml": "", "one/pom.xml": "", "one/two/pom.xml": "",
		"net/App.sln": "", "net/src/App.csproj": "", "rust/Cargo.lock": "", "rust/Cargo.toml": "[workspace]", "rust/fuzz/Cargo.lock": "", "gem/Gemfile.lock": "",
		"js/bun.lockb": "", "js/package.json": "{}", "new/Cargo.toml": "", "new/a/Cargo.toml": "",
	})
	p.run(p.owner, "git", "init", "-q", ".")
	sets := func() (string, []projectdeps.Set) {
		t.Helper()
		all, err := p.kit.lockSets(t.Context(), p.owner)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, s := range all {
			out = append(out, s.Dir+":"+s.Manager)
		}
		return strings.Join(out, " "), all
	}
	text, before := sets()
	if text != "gem:bundler js:bun jvm:gradle mvn:maven net:dotnet one:maven one/two:maven rust:cargo rust/fuzz:cargo" {
		t.Fatal(text)
	}
	if fresh := p.kit.unlocked(t.Context(), p.owner, before); len(fresh) != 1 || fresh[0].Dir != "new" || fresh[0].Manager != cargo {
		t.Fatalf("%+v", fresh)
	}
	p.write(p.owner, map[string]string{"jvm/app/build.gradle": "b"})
	_, after := sets()
	for i := range before {
		if changed := before[i].Fingerprint != after[i].Fingerprint; changed != (before[i].Manager == gradle) {
			t.Errorf("%s: changed %v", before[i].Manager, changed)
		}
	}
}
