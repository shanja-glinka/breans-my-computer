package projectkit

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/projectdeps"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/projectjobs"
)

// The settings of the person, which hold the passwords to the registries, reach the manager of the packages alone: never a script of a
// package, and not the manager either when the project gives it code to run or a way of its own to the network.
func TestOnlyTheManagerReadsTheRegistrySettings(t *testing.T) {
	g := newGuarded(t, map[string]string{"package.json": `{"name":"x"}`, "package-lock.json": `{"lockfileVersion":3,"packages":{}}`, "web/package.json": "{}"})
	g.write(g.top, map[string]string{".local/bin/npm": `#!/bin/sh
echo "$1 reads $(cat "$HOME/.npmrc" 2>&1)"
if [ "$1" = ci ]; then mkdir -p node_modules/p && echo '{"scripts":{"install":"x"}}' > node_modules/p/package.json; fi
`})
	if err := os.Chmod(filepath.Join(g.top, ".local", "bin", "npm"), 0o755); err != nil {
		t.Fatal(err)
	}
	g.kit.Env = []string{"PATH=" + filepath.Join(g.top, ".local", "bin") + ":/usr/bin:/bin", "HOME=" + g.top}
	prepare := func() string {
		t.Helper()
		_ = os.RemoveAll(filepath.Join(g.a, projectdeps.FolderName))
		out, log := g.do(projectjobs.Request{Kind: projectjobs.KindPrepare, Folder: g.a})
		if out.Unprepared != "" || !strings.Contains(log, "rebuild reads ") {
			t.Fatalf("%+v\n%s", out, log)
		}
		return log
	}
	if log := prepare(); !strings.Contains(log, "ci reads canary-npmrc") || strings.Count(log, "canary-npmrc") != 1 {
		t.Fatalf("the settings go to the manager and to it alone:\n%s", log)
	}
	for name, text := range map[string]string{
		".npmrc": "//registry.example/:cafile=ca.pem", ".pnpmfile.cjs": "module.exports={}", ".yarnrc.yml": "yarnPath: .yarn/x.cjs", "pnpm-workspace.yaml": "configDependencies:\n  a: 1",
	} {
		g.write(g.a, map[string]string{name: text})
		if !bringsCode(g.a, ".") || !bringsCode(g.a, "web") {
			t.Errorf("%s: the project is trusted with the passwords", name)
		}
		if name == ".npmrc" {
			if log := prepare(); strings.Contains(log, "canary-npmrc") {
				t.Errorf("the passwords go out by the way of the project:\n%s", log)
			}
		}
		_ = os.Remove(filepath.Join(g.a, name))
	}
	g.write(g.a, map[string]string{".npmrc": "registry=https://registry.example/\nsave-exact=true\n"})
	if bringsCode(g.a, "web") {
		t.Error("an ordinary setting takes the registries away")
	}
}

// Every folder of a project gets the managers it asks for: Python one, whatever files lie there, and the pages of documentation none.
func TestTheManagersOfPythonAndPHPAreChosen(t *testing.T) {
	top := t.TempDir()
	p := &project{t: t, owner: filepath.Join(top, "own"), kit: newKit([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + top}, top, nil)}
	p.write(p.owner, map[string]string{
		"requirements.txt": "flask\n", "api/uv.lock": "x", "api/requirements.txt": "flask\n", "old/poetry.lock": "x", "shop/composer.lock": "{}",
		"docs/requirements.txt": "sphinx\n", ".github/requirements.txt": "x\n", "kept/composer.lock": "{}", "kept/vendor/a.php": "<?php",
	})
	p.run(p.owner, "git", "init", "-q", ".")
	p.run(p.owner, "git", "add", "-A", "-f")
	sets, err := p.kit.lockSets(context.Background(), p.owner)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, set := range sets {
		got = append(got, set.Dir+":"+set.Manager)
	}
	if text := strings.Join(got, " "); text != ".:pip api:uv old:poetry shop:composer" {
		t.Fatal(text)
	}
	// What the installed files lead to counts too.
	before := sets[0].Fingerprint
	p.write(p.owner, map[string]string{"requirements.txt": "-r more/base.txt\n"})
	now := func() (string, error) {
		return fingerprint(p.owner, ".", managerNamed(pip), []string{requirements})
	}
	named, _ := now()
	p.write(p.owner, map[string]string{"more/base.txt": "django\n"})
	if changed, err := now(); err != nil || named == before || changed == named {
		t.Fatalf("%q %q %q %v", before, named, changed, err)
	}
}
