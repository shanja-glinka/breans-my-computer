package projectkit

import (
	"cmp"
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

const (
	maxSets         = 32
	maxManifest     = 4 << 20
	maxLockFile     = 64 << 20
	berryLockMarker = "__metadata:"
)

// listed returns the files of the project with one of the names, which may be patterns, at the top and below: the ones nearer to the top
// first. Test data is not a project of its own.
func (k *Kit) listed(ctx context.Context, folder string, patterns ...string) ([]string, error) {
	args := []string{"ls-files", "-z", "--cached", "--others", "--exclude-standard", "--"}
	for _, p := range patterns {
		args = append(args, ":(glob)**/"+p)
	}
	list, err := k.git(ctx, folder, args...)
	if err != nil {
		return nil, err
	}
	names := slices.DeleteFunc(strings.Split(list, "\x00"), func(name string) bool {
		return name == "" || slices.ContainsFunc(strings.Split(path.Dir(name), "/"), notAProject)
	})
	slices.SortStableFunc(names, func(a, b string) int {
		return cmp.Or(cmp.Compare(strings.Count(a, "/"), strings.Count(b, "/")), strings.Compare(a, b))
	})
	return slices.Compact(names), nil // a file in conflict is listed once for every side
}

// lockSets finds the files of the project that ask for an installation, at the top and below. A project that keeps its dependencies in
// git needs none.
func (k *Kit) lockSets(ctx context.Context, folder string) ([]projectdeps.Set, error) {
	table := languages()
	var locks []string
	for _, l := range table {
		for _, m := range l.sets {
			locks = append(locks, m.locks...)
		}
	}
	names, err := k.listed(ctx, folder, locks...)
	if err != nil {
		return nil, err
	}
	asks := map[string]map[string][]string{} // folder → manager → its files
	for _, name := range names {
		dir := path.Dir(name)
		for _, l := range table {
			for _, m := range l.sets {
				if slices.ContainsFunc(m.locks, func(lock string) bool { ok, _ := path.Match(lock, path.Base(name)); return ok }) {
					if asks[dir] == nil {
						asks[dir] = map[string][]string{}
					}
					asks[dir][m.name] = append(asks[dir][m.name], name)
				}
			}
		}
	}
	var sets []projectdeps.Set
	for _, dir := range slices.Sorted(maps.Keys(asks)) {
		for _, l := range table {
			for _, m := range l.asked(folder, dir, asks[dir]) {
				if m.tree && l.covered(folder, dir) {
					continue
				}
				files := asks[dir][m.name]
				if m.tree {
					for _, below := range slices.Sorted(maps.Keys(asks)) {
						if below != dir && (dir == "." || strings.HasPrefix(below, dir+"/")) {
							files = append(files, asks[below][m.name]...)
						}
					}
				}
				fp, err := fingerprint(folder, dir, m, files)
				if errors.Is(err, projectdeps.ErrNotRegular) {
					return nil, err // a manager would wait for such a lock file, so the preparation fails with its cause
				}
				if err != nil {
					continue // a lock file that is deleted or cannot be read asks for nothing
				}
				if m.folder != "" {
					if kept, err := k.git(ctx, folder, "ls-files", "--", ":(literal)"+path.Join(dir, m.folder)); err != nil || kept != "" {
						continue
					}
				}
				sets = append(sets, projectdeps.Set{Dir: dir, Manager: m.name, Fingerprint: fp})
			}
		}
	}
	return sets[:min(len(sets), maxSets)], nil
}

// asked returns the managers of the language that install a folder with these files.
func (l language) asked(folder, dir string, files map[string][]string) []manager {
	var have []string
	for _, m := range l.sets {
		if len(files[m.name]) > 0 {
			have = append(have, m.name)
		}
	}
	if l.pick != nil && len(have) > 0 {
		have = l.pick(folder, dir, have)
	}
	return slices.DeleteFunc(slices.Clone(l.sets), func(m manager) bool { return !slices.Contains(have, m.name) })
}

func notAProject(part string) bool {
	switch part {
	case "testdata", "fixtures", "__fixtures__", "vendor", projectdeps.FolderName:
		return true
	}
	return false
}

// chosen leaves one manager of JavaScript for a folder: the one its package.json names, else pnpm, yarn, npm, bun in this order.
func chosen(folder, dir string, have []string) []string {
	var js []string
	for _, m := range nodeManagers() {
		if slices.Contains(have, m.name) {
			js = append(js, m.name)
		}
	}
	pkg, err := readProjectManifest(folder, dir)
	if err != nil || len(js) == 0 {
		return nil
	}
	return []string{preferredManager(pkg, js)}
}

// preferredManager chooses among the available JavaScript managers in their fallback order.
func preferredManager(pkg packageJSON, managers []string) string {
	if named, _, _ := strings.Cut(pkg.PackageManager, "@"); slices.Contains(managers, named) {
		return named
	}
	return managers[0]
}

type packageJSON struct {
	Name           string            `json:"name"`
	PackageManager string            `json:"packageManager"`
	Scripts        map[string]string `json:"scripts"`
}

func readProjectManifest(folder, dir string) (packageJSON, error) {
	return readManifest(readInside(folder, path.Join(dir, manifest), maxManifest))
}

func readManifest(raw []byte, err error) (packageJSON, error) {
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

// fingerprint names what a manager installs in a folder: files are its lock files, the ones of the folder itself first.
func fingerprint(folder, dir string, m manager, files []string) (string, error) {
	sum := sha256.New()
	_, _ = sum.Write([]byte(guardVersion + "\x00")) // another guard or cache asks for a new installation
	for _, name := range files {
		raw, err := readInside(folder, name, maxLockFile)
		if err != nil && path.Dir(name) == dir {
			return "", err
		}
		_, _ = sum.Write(raw)
	}
	beside := make([]string, len(m.beside))
	for i, name := range m.beside {
		beside[i] = path.Join(dir, name)
	}
	if m.more != nil {
		beside = append(m.more(folder, dir), beside...)
	}
	for _, name := range beside {
		if raw, err := readInside(folder, name, maxLockFile); err == nil {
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
	if len(sets) > 0 {
		// Without the guard nothing is installed: no turn waits for it.
		if cause := k.guardCause(ctx); cause != "" {
			return projectjobs.Standing{Cause: cause}, nil
		}
	}
	var st projectjobs.Standing
	for _, set := range sets {
		old, found := rec.Find(set.Dir, set.Manager)
		switch {
		case found && old.State == projectdeps.StateReady && k.cacheGone(folder, old):
			st.Need = true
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

// script finds what the project calls by the name in the folder.
func (k *Kit) script(ctx context.Context, r projectjobs.Request) (command, error) {
	dir := path.Clean(strings.TrimSpace(r.Dir))
	if !filepath.IsLocal(filepath.FromSlash(dir)) {
		return command{}, refuse(projectjobs.ReasonUnknown, "папка проекта называется от его корня, например web")
	}
	full, err := filepath.EvalSymlinks(filepath.Join(r.Folder, filepath.FromSlash(dir)))
	if rel, relErr := filepath.Rel(r.Folder, full); err != nil || relErr != nil || !filepath.IsLocal(rel) {
		return command{}, refuse(projectjobs.ReasonUnknown, "папки %s в проекте нет", dir)
	}
	v, err := viewOf(r.Folder, dir)
	if err != nil {
		return command{}, refuse(projectjobs.ReasonUnknown, "папки %s в проекте нет", dir)
	}
	names := k.called(v)
	i := slices.IndexFunc(names, func(n named) bool { return n.name == r.Script || n.full != "" && n.full == r.Script })
	if i < 0 {
		where := "папке " + dir
		if dir == "." {
			where = "корне"
		}
		return command{}, refuse(projectjobs.ReasonUnknown, "в %s проекта нет команды «%s». Есть: %s", where, r.Script, k.declared(ctx, r.Folder))
	}
	n := names[i]
	words, missing := k.starts(v, n.needs)
	if len(missing) > 0 {
		return command{}, refuse(projectjobs.ReasonNoProgram, "на компьютере нет программы %s", missing[0].programs[0])
	}
	if n.start != nil {
		words = n.start
	}
	c := command{argv: slices.Concat(words, n.args), dir: full, env: n.env}
	if n.shell != "" {
		c.shown = printable(c.argv)
		c.argv = slices.Concat([]string{"/bin/sh", "-c", n.shell, "sh"}, c.argv)
	}
	return c, nil
}

// runs reports whether a named package script can be invoked explicitly.
func (pkg packageJSON) runs(name string) bool {
	_, declared := pkg.Scripts[name]
	return declared && !strings.HasPrefix(name, "-") && !ofInstallation(name)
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

// declared lists the names a run takes, by folder; the folders that hold scripts of the shell alone come last.
func (k *Kit) declared(ctx context.Context, folder string) string {
	var marks, shell []string
	for _, l := range languages() {
		for _, m := range l.marks {
			if l.names != nil && m.tech != "" {
				marks = append(marks, m.file)
			} else if l.names != nil {
				shell = append(shell, m.file)
			}
		}
	}
	first, _ := k.listed(ctx, folder, marks...)
	last, _ := k.listed(ctx, folder, shell...)
	var out, seen []string
	for _, name := range slices.Concat(first, last) {
		dir := path.Dir(name)
		if len(out) >= maxSets {
			break
		}
		if slices.Contains(seen, dir) {
			continue
		}
		seen = append(seen, dir)
		v, err := viewOf(folder, dir)
		if err != nil {
			continue
		}
		var names []string
		for _, n := range k.called(v) {
			names = append(names, n.name)
		}
		if len(names) > 0 && !k.within(v) {
			out = append(out, dir+" — "+strings.Join(names[:min(len(names), 40)], ", "))
		}
	}
	if len(out) == 0 {
		return "ничего"
	}
	return strings.Join(out, "; ")
}

// within reports a folder all of whose names are the ones of a folder above it: a module of a build. They run, but are not worth a line.
func (k *Kit) within(v view) bool {
	return !slices.ContainsFunc(languages(), func(l language) bool { return l.names != nil && l.here(v) && !l.covered(v.folder, v.dir) })
}

// managerOf is the manager of the nearest lock file from the folder up to the top of the project; npm without any.
func managerOf(folder, dir string) string {
	root, err := os.OpenRoot(folder)
	if err != nil {
		return npm
	}
	defer func() { _ = root.Close() }()
	for at := dir; ; at = path.Dir(at) {
		var have []string
		for _, m := range nodeManagers() {
			if slices.ContainsFunc(m.locks, func(lock string) bool {
				_, err := root.Lstat(filepath.Join(filepath.FromSlash(at), lock))
				return err == nil
			}) {
				have = append(have, m.name)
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

// manager returns the words that start a program; corepack, which comes with Node, starts the managers of it that are not installed.
func (k *Kit) manager(name string) ([]string, bool) {
	if name == java && k.javaHome() != "" {
		return []string{filepath.Join(k.javaHome(), "bin", java)}, true
	}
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

// managerEnv keeps yarn of the new versions to a node_modules folder, the one form a copy shares and cleans, and pnpm to its own version:
// the one a project names it would download at every start.
func managerEnv(manager string) []string {
	if manager == pnpm {
		return []string{"npm_config_manage_package_manager_versions=false"}
	}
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
