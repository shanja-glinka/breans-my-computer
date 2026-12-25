package projectkit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/projectdeps"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/projectjobs"
)

// The managers whose lock files are known; any other project is not prepared.
const (
	npm    = "npm"
	pnpm   = "pnpm"
	yarn   = "yarn"
	golang = "go"
)

const (
	npmLock  = "package-lock.json"
	pnpmLock = "pnpm-lock.yaml"
	yarnLock = "yarn.lock"
	goMod    = "go.mod"
	manifest = "package.json"

	maxSets         = 32
	maxManifest     = 4 << 20
	maxLockFile     = 64 << 20
	berryLockMarker = "__metadata:"
)

func lockOf(manager string) string {
	return map[string]string{npm: npmLock, pnpm: pnpmLock, yarn: yarnLock, golang: goMod}[manager]
}

// lockSets finds the lock files of the project, at the top and below. Test data is not a project of its own, and a project that
// keeps its dependencies in git needs none.
func (k *Kit) lockSets(ctx context.Context, folder string) ([]projectdeps.Set, error) {
	list, err := k.git(ctx, folder, "ls-files", "-z", "--cached", "--others", "--exclude-standard", "--",
		":(glob)**/"+npmLock, ":(glob)**/"+pnpmLock, ":(glob)**/"+yarnLock, ":(glob)**/"+goMod)
	if err != nil {
		return nil, err
	}
	managers := map[string][]string{}
	for name := range strings.SplitSeq(list, "\x00") {
		dir := path.Dir(name)
		if name == "" || slices.ContainsFunc(strings.Split(dir, "/"), notAProject) {
			continue
		}
		for _, m := range []string{pnpm, yarn, npm, golang} {
			if path.Base(name) == lockOf(m) && !slices.Contains(managers[dir], m) {
				managers[dir] = append(managers[dir], m)
			}
		}
	}
	var sets []projectdeps.Set
	for _, dir := range slices.Sorted(maps.Keys(managers)) {
		for _, m := range chosen(folder, dir, managers[dir]) {
			fp, err := fingerprint(folder, dir, m)
			if errors.Is(err, projectdeps.ErrNotRegular) {
				return nil, err // a manager would wait for such a lock file, so the preparation fails with its cause
			}
			if err != nil {
				continue // a lock file that is deleted or cannot be read asks for nothing
			}
			if m != golang {
				if kept, err := k.git(ctx, folder, "ls-files", "--", ":(literal)"+path.Join(dir, projectdeps.FolderName)); err != nil || kept != "" {
					continue
				}
			}
			sets = append(sets, projectdeps.Set{Dir: dir, Manager: m, Fingerprint: fp})
		}
	}
	return sets[:min(len(sets), maxSets)], nil
}

func notAProject(part string) bool {
	switch part {
	case "testdata", "fixtures", "__fixtures__", "vendor", projectdeps.FolderName:
		return true
	}
	return false
}

// chosen leaves one manager of JavaScript for a folder: the one its package.json names, else pnpm, yarn, npm in this order.
func chosen(folder, dir string, managers []string) []string {
	var out, js []string
	for _, m := range []string{pnpm, yarn, npm, golang} {
		switch {
		case !slices.Contains(managers, m):
		case m == golang:
			out = append(out, m)
		default:
			js = append(js, m)
		}
	}
	pkg, err := readManifest(folder, dir)
	if err != nil || len(js) == 0 {
		return out
	}
	if named, _, _ := strings.Cut(pkg.PackageManager, "@"); slices.Contains(js, named) {
		return append(out, named)
	}
	return append(out, js[0])
}

type packageJSON struct {
	Name           string            `json:"name"`
	PackageManager string            `json:"packageManager"`
	Scripts        map[string]string `json:"scripts"`
}

func readManifest(folder, dir string) (packageJSON, error) {
	raw, err := readInside(folder, path.Join(dir, manifest), maxManifest)
	if err != nil {
		return packageJSON{}, err
	}
	// Scripts that are not text do not make the whole file unreadable.
	var loose struct {
		Name           any            `json:"name"`
		PackageManager any            `json:"packageManager"`
		Scripts        map[string]any `json:"scripts"`
	}
	if err := json.Unmarshal(raw, &loose); err != nil {
		return packageJSON{}, err
	}
	pkg := packageJSON{Scripts: map[string]string{}}
	pkg.Name, _ = loose.Name.(string)
	pkg.PackageManager, _ = loose.PackageManager.(string)
	for name, v := range loose.Scripts {
		if line, ok := v.(string); ok {
			pkg.Scripts[name] = line
		}
	}
	return pkg, nil
}

// readInside reads a file of the project; a link out of the copy is refused.
func readInside(folder, name string, limit int64) ([]byte, error) {
	root, err := os.OpenRoot(folder)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	return projectdeps.ReadRegular(root, name, limit)
}

func fingerprint(folder, dir, manager string) (string, error) {
	sum := sha256.New()
	raw, err := readInside(folder, path.Join(dir, lockOf(manager)), maxLockFile)
	if err != nil {
		return "", err
	}
	_, _ = sum.Write(raw)
	if manager == golang {
		if raw, err := readInside(folder, path.Join(dir, "go.sum"), maxLockFile); err == nil {
			_, _ = sum.Write(raw)
		}
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

// Check says what the dependencies of the copy need now. A folder that is no copy is left as its owner keeps it. A copy that cannot
// be read has a cause beside the error, so a run in it says why the dependencies are not there.
func (k *Kit) Check(ctx context.Context, folder string) (projectjobs.Standing, error) {
	rec, err := projectdeps.Load(folder)
	if errors.Is(err, projectdeps.ErrNotCopy) {
		return projectjobs.Standing{}, nil
	}
	if err != nil {
		return projectjobs.Standing{Cause: projectdeps.CauseFailed}, err
	}
	sets, err := k.lockSets(ctx, folder)
	if err != nil {
		return projectjobs.Standing{Cause: projectdeps.CauseFailed}, err
	}
	var st projectjobs.Standing
	for _, set := range sets {
		old, found := rec.Find(set.Dir, set.Manager)
		switch {
		case !found || old.Fingerprint != set.Fingerprint || old.State == projectdeps.StateInstalling:
			st.Need = true
		case old.State == projectdeps.StateFailed:
			if time.Since(old.At) > projectdeps.RetryAfter {
				st.Need = true
			} else if st.Cause == "" {
				st.Cause = old.Cause
			}
		case !present(folder, old.Folders):
			st.Need = true
		}
	}
	return st, nil
}

func present(folder string, want []string) bool {
	have := projectdeps.Folders(folder)
	return !slices.ContainsFunc(want, func(f string) bool { return !slices.Contains(have, f) })
}

// script finds what the project calls by the name in the folder: a script of its package.json, or test, build and vet of Go.
func (k *Kit) script(ctx context.Context, r projectjobs.Request) (command, error) {
	dir := path.Clean(strings.TrimSpace(r.Dir))
	if !filepath.IsLocal(filepath.FromSlash(dir)) {
		return command{}, refuse(projectjobs.ReasonUnknown, "папка проекта называется от его корня, например web")
	}
	full, err := filepath.EvalSymlinks(filepath.Join(r.Folder, filepath.FromSlash(dir)))
	if rel, relErr := filepath.Rel(r.Folder, full); err != nil || relErr != nil || !filepath.IsLocal(rel) {
		return command{}, refuse(projectjobs.ReasonUnknown, "папки %s в проекте нет", dir)
	}
	if pkg, err := readManifest(r.Folder, dir); err == nil && !strings.HasPrefix(r.Script, "-") {
		if _, ok := pkg.Scripts[r.Script]; ok && !ofInstallation(r.Script) {
			manager := managerOf(r.Folder, dir)
			words, ok := k.manager(manager)
			if !ok {
				return command{}, refuse(projectjobs.ReasonNoProgram, "на компьютере нет программы %s", manager)
			}
			return command{argv: append(words, "run", r.Script), dir: full, env: append(scriptEnv(), managerEnv(manager)...)}, nil
		}
	}
	if _, err := readInside(r.Folder, path.Join(dir, goMod), maxManifest); err == nil {
		if words, ok := goScripts()[r.Script]; ok {
			program, ok := k.program(golang)
			if !ok {
				return command{}, refuse(projectjobs.ReasonNoProgram, "на компьютере нет программы go")
			}
			return command{argv: append([]string{program}, words...), dir: full, env: scriptEnv()}, nil
		}
	}
	where := "папке " + dir
	if dir == "." {
		where = "корне"
	}
	return command{}, refuse(projectjobs.ReasonUnknown, "в %s проекта нет команды «%s». Есть: %s", where, r.Script, k.declared(ctx, r.Folder))
}

// ofInstallation reports the scripts a manager runs by itself when a person installs the project: they set up the repository of the
// person (husky and the like), so they never run in a copy (D-223 item 1).
func ofInstallation(name string) bool {
	switch name {
	case "preinstall", "install", "postinstall", "preprepare", "prepare", "postprepare", "prepublish":
		return true
	}
	return false
}

func goScripts() map[string][]string {
	return map[string][]string{
		"test":  {"test", "./..."},
		"build": {"build", "-o", os.DevNull, "./..."}, // the check leaves no program in the project
		"vet":   {"vet", "./..."},
	}
}

// declared lists the names a run takes, by folder.
func (k *Kit) declared(ctx context.Context, folder string) string {
	list, _ := k.git(ctx, folder, "ls-files", "-z", "--cached", "--others", "--exclude-standard", "--", ":(glob)**/"+manifest, ":(glob)**/"+goMod)
	var out []string
	for name := range strings.SplitSeq(list, "\x00") {
		dir := path.Dir(name)
		if name == "" || len(out) >= maxSets || slices.ContainsFunc(strings.Split(dir, "/"), notAProject) {
			continue
		}
		names := slices.Sorted(maps.Keys(goScripts()))
		if path.Base(name) == manifest {
			pkg, err := readManifest(folder, dir)
			if err != nil || len(pkg.Scripts) == 0 {
				continue
			}
			names = slices.DeleteFunc(slices.Sorted(maps.Keys(pkg.Scripts)), ofInstallation)
		}
		out = append(out, dir+" — "+strings.Join(names[:min(len(names), 40)], ", "))
	}
	if len(out) == 0 {
		return "ничего"
	}
	return strings.Join(out, "; ")
}

// managerOf is the manager of the nearest lock file from the folder up to the top of the project; npm without any.
func managerOf(folder, dir string) string {
	for at := dir; ; at = path.Dir(at) {
		var have []string
		for _, m := range []string{pnpm, yarn, npm} {
			if _, err := os.Lstat(filepath.Join(folder, filepath.FromSlash(at), lockOf(m))); err == nil {
				have = append(have, m)
			}
		}
		if got := chosen(folder, at, have); len(got) > 0 {
			return got[0]
		}
		if at == "." {
			return npm
		}
	}
}

// manager returns the words that start a manager; corepack, which comes with Node, starts the ones that are not installed.
func (k *Kit) manager(name string) ([]string, bool) {
	if p, ok := k.program(name); ok {
		return []string{p}, true
	}
	if p, ok := k.program("corepack"); ok && (name == pnpm || name == yarn) {
		return []string{p, name}, true
	}
	return nil, false
}

// scriptEnv is what a script of the project finds: no person at a terminal, no window of the owner's browser, no hooks of git.
func scriptEnv() []string {
	return []string{"CI=1", "NO_COLOR=1", "FORCE_COLOR=0", "BROWSER=none", "HUSKY=0", "HUSKY_SKIP_INSTALL=1", "COREPACK_ENABLE_DOWNLOAD_PROMPT=0", "npm_config_update_notifier=false"}
}

// managerEnv keeps yarn of the new versions to a node_modules folder, the one form a copy shares and cleans.
func managerEnv(manager string) []string {
	if manager != yarn {
		return nil
	}
	return []string{"YARN_NODE_LINKER=node-modules", "YARN_ENABLE_GLOBAL_CACHE=true", "YARN_ENABLE_TELEMETRY=0", "YARN_INSTALL_STATE_PATH=./node_modules/.yarn-state.gz"}
}

var packageName = regexp.MustCompile(`^(?:@[A-Za-z0-9_.-]+/)?[A-Za-z0-9_][A-Za-z0-9_.-]*$`)

func printable(argv []string) string {
	words := slices.Clone(argv)
	words[0] = filepath.Base(words[0])
	return strings.Join(words, " ")
}
