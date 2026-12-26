package projectkit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/projectdeps"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/projectjobs"
)

// minFreeBytes is the room an installation needs before it starts.
const minFreeBytes = 2 << 30

// boxesDir is the directory the copies of the works lie in side by side.
const boxesDir = ".breans-boxes"

// prepare brings the dependencies of every lock file of the copy that is not ready. A participant who may write and asked for it
// itself (r.Write) may have added a package without a lock file that fits; then the manager writes the lock file.
func (k *Kit) prepare(ctx context.Context, r projectjobs.Request, log *os.File, out *projectjobs.Outcome) {
	ctx, cancel := context.WithTimeout(ctx, k.installLimit)
	defer cancel()
	rec, err := projectdeps.Load(r.Folder)
	if errors.Is(err, projectdeps.ErrNotCopy) {
		return
	}
	var sets []projectdeps.Set
	if err == nil {
		sets, err = k.lockSets(ctx, r.Folder)
	}
	if err == nil && r.Write {
		sets = append(sets, k.unlocked(ctx, r.Folder, sets)...)
	}
	if err != nil {
		out.Unprepared = projectdeps.CauseFailed
		return
	}
	rec.Work = r.Work
	defer projectdeps.Shield(r.Folder)
	for _, set := range sets {
		old, found := rec.Find(set.Dir, set.Manager)
		ready := found && old.State == projectdeps.StateReady && old.Fingerprint == set.Fingerprint && present(r.Folder, old.Folders) && !k.cacheGone(r.Folder, old)
		by := managerNamed(set.Manager)
		if ready && (!r.Write || by.manifest == "" || !k.drifted(ctx, r.Folder, set, old)) {
			out.Prepared = append(out.Prepared, label(set))
			out.ScriptsFailed = out.ScriptsFailed || old.ScriptsFailed
			continue
		}
		set.Folders = slices.Clone(old.Folders) // what an earlier installation made stays ours
		top := path.Join(set.Dir, by.folder)
		var theirs []string // what lay there before any installation of ours; the record must not claim it, for it would go with the copy
		if by.folder != "" {
			theirs = slices.DeleteFunc(k.madeBy(ctx, r.Folder, set), func(f string) bool { return slices.Contains(old.Folders, f) })
			if !slices.Contains(set.Folders, top) && !slices.Contains(theirs, top) {
				set.Folders = append(set.Folders, top)
			}
		}
		set.State, set.At = projectdeps.StateInstalling, time.Now()
		rec.Put(set)
		if projectdeps.Save(r.Folder, rec) != nil {
			out.Unprepared = projectdeps.CauseFailed
			return
		}
		cause := k.install(ctx, r, &set, log)
		if ctx.Err() != nil && !errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return // stopped: the set stays unfinished and the next preparation does it again
		}
		// A manager that succeeded has replaced the top folder with its own.
		set.Folders = slices.DeleteFunc(set.Folders, func(f string) bool { return slices.Contains(theirs, f) && (cause != "" || f != top) })
		set.State, set.Cause, set.At = projectdeps.StateReady, cause, time.Now()
		if cause != "" {
			set.State = projectdeps.StateFailed
			if out.Unprepared == "" {
				out.Unprepared = cause
			}
		} else {
			out.Prepared = append(out.Prepared, label(set))
			out.ScriptsFailed = out.ScriptsFailed || set.ScriptsFailed
		}
		rec.Put(set)
		if projectdeps.Save(r.Folder, rec) != nil && out.Unprepared == "" {
			out.Unprepared = projectdeps.CauseFailed
		}
	}
}

func label(set projectdeps.Set) string {
	if set.Dir == "." {
		return set.Manager
	}
	return set.Manager + " (" + set.Dir + ")"
}

// drifted reports the file of the packages (package.json and the like) changed after the installation: the manager says whether its lock
// file still fits.
func (k *Kit) drifted(ctx context.Context, folder string, set, old projectdeps.Set) bool {
	list, err := k.git(ctx, folder, "ls-files", "-z", "--cached", "--others", "--exclude-standard", "--", ":(glob)"+path.Join(set.Dir, "**", managerNamed(set.Manager).manifest))
	if err != nil {
		return false
	}
	root, err := os.OpenRoot(folder)
	if err != nil {
		return false
	}
	defer func() { _ = root.Close() }()
	return slices.ContainsFunc(strings.Split(list, "\x00"), func(name string) bool {
		st, err := root.Lstat(filepath.FromSlash(name))
		return name != "" && err == nil && st.ModTime().After(old.At)
	})
}

// install brings one set behind the guard and returns the cause of a failure, or "".
func (k *Kit) install(ctx context.Context, r projectjobs.Request, set *projectdeps.Set, log *os.File) string {
	by := managerNamed(set.Manager)
	v, err := viewOf(r.Folder, set.Dir)
	if err != nil {
		return projectdeps.CauseFailed
	}
	words, missing := k.starts(v, by.needs)
	if len(missing) > 0 {
		return lackCause(missing[0])
	}
	python := by.folder == projectdeps.VenvName
	// An environment of Python holds the path of its copy, so it is never taken from another one.
	if by.folder != "" && !python && !r.Write && k.cloned(ctx, r, set, log) {
		return ""
	}
	if free, err := freeBytes(r.Folder); err == nil && free < minFreeBytes {
		_, _ = fmt.Fprintln(log, "Свободно меньше 2 ГБ: установка не начата.")
		return projectdeps.CauseNoSpace
	}
	if set.Manager == pip && !k.emptied(r.Folder, path.Join(set.Dir, projectdeps.VenvName)) {
		return projectdeps.CauseFailed // an environment is made anew
	}
	var before map[string]fileState
	if len(by.leaves) > 0 {
		before, _ = k.changes(ctx, r.Folder)
	}
	cache, err := k.cacheOf(r.Folder)
	if err != nil {
		return projectdeps.CauseFailed
	}
	outside := access{out: true, settings: k.registrySettings(r.Folder, *set), certificates: by.certificates}
	attempt := func(update bool) string {
		at := size(log)
		// No script of a package runs here by itself, nor one of the project; what a manager builds or asks the project for is behind the
		// same guard.
		for _, c := range by.steps(installing{folder: r.Folder, cache: cache, set: *set, words: words, update: update, view: v}) {
			c.dir = filepath.Join(r.Folder, filepath.FromSlash(set.Dir))
			code, err := k.behind(ctx, r.Folder, c, outside, log)
			switch {
			case errors.Is(err, errUnguarded):
				return projectdeps.CauseNoGuard
			case err != nil:
				_, _ = fmt.Fprintln(log, err)
			}
			if err != nil || code != 0 {
				return causeOf(ctx, since(log.Name(), at, 64<<10))
			}
		}
		return ""
	}
	fresh := set.Fingerprint == "" // it has no lock file yet
	cause := attempt(fresh)
	if cause == projectdeps.CauseLockMismatch && r.Write && !fresh {
		cause, fresh = attempt(true), true
	}
	if cause == "" && fresh {
		sets, _ := k.lockSets(ctx, r.Folder)
		if i := slices.IndexFunc(sets, func(s projectdeps.Set) bool { return s.Dir == set.Dir && s.Manager == set.Manager }); i >= 0 {
			set.Fingerprint = sets[i].Fingerprint
		}
	}
	if by.folder != "" {
		set.Folders = union(set.Folders, k.madeBy(ctx, r.Folder, *set))
		if cause == "" {
			// A project without packages gets no folder: the record names only what is there.
			root, err := os.OpenRoot(r.Folder)
			if err != nil {
				cause = projectdeps.CauseFailed
			} else {
				set.Folders = slices.DeleteFunc(set.Folders, func(f string) bool {
					_, err := root.Lstat(filepath.FromSlash(f))
					return err != nil
				})
				_ = root.Close()
			}
		}
	}
	if before != nil {
		projectdeps.Shield(r.Folder) // the environment is no change of the copy
		k.dropMade(ctx, r.Folder, by.leaves, before)
	}
	if cause == "" && by.folder == projectdeps.FolderName {
		set.ScriptsFailed = !k.packageScripts(ctx, r.Folder, *set, words, log)
	}
	return cause
}

// emptied removes a folder of the copy, without following a link.
func (k *Kit) emptied(folder, name string) bool {
	root, err := os.OpenRoot(folder)
	if err != nil {
		return false
	}
	defer func() { _ = root.Close() }()
	return root.RemoveAll(filepath.FromSlash(name)) == nil
}

// registrySettings are the settings of the person that name their registries and hold the passwords to them. Only the manager itself gets
// them, never a script of a package, and only when the project brings no code to the manager and does not lead its connections elsewhere.
func (k *Kit) registrySettings(folder string, set projectdeps.Set) map[string]string {
	places := map[string][]string{
		npm:  {".npmrc"},
		pnpm: {".npmrc", ".config/pnpm/rc", "Library/Preferences/pnpm/rc"},
		yarn: {".npmrc", ".yarnrc", ".yarnrc.yml"},
	}[set.Manager]
	home := lookEnv(k.Env, "HOME")
	if len(places) == 0 || !filepath.IsAbs(home) || bringsCode(folder, set.Dir) {
		return nil
	}
	out := map[string]string{}
	for _, place := range places {
		at, err := filepath.EvalSymlinks(filepath.Join(home, filepath.FromSlash(place)))
		if err != nil {
			continue
		}
		if st, err := os.Stat(at); err != nil || !st.Mode().IsRegular() {
			continue
		}
		if strings.HasSuffix(place, "pnpm/rc") {
			place = ".config/pnpm/rc" // where pnpm looks behind the guard on every system
		}
		out[place] = at
	}
	return out
}

// bringsCode reports a project whose own files give a manager code to run or a way of its own to the network, at the lock file or in a
// folder above it: with the settings of the person in its hands the manager would hand their passwords over. A file that cannot be read
// counts as such.
func bringsCode(folder, dir string) bool {
	words := map[string][]string{
		".npmrc":              {"pnpmfile", "git", "script-shell", "onload-script", "node-options", "proxy", "strict-ssl", "ca", "cafile", "config-dependencies", "globalconfig", "userconfig"},
		".yarnrc":             {"yarn-path", "proxy", "strict-ssl", "cafile"},
		".yarnrc.yml":         {"yarnPath", "plugins", "Proxy", "enableStrictSsl", "aFilePath", "unsafeHttpWhitelist", "\\"},
		"pnpm-workspace.yaml": {"pnpmfile", "configDependencies", "Proxy", "proxy", "strictSsl", "strict-ssl", "cafile", "\\"},
		manifest:              {"configDependencies"},
		".pnpmfile.cjs":       {""},
		".pnpmfile.mjs":       {""},
	}
	for at := path.Clean(dir); ; at = path.Dir(at) {
		for name, bad := range words {
			raw, err := readInside(folder, path.Join(at, name), maxManifest)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil || slices.ContainsFunc(bad, func(word string) bool { return names(name, string(raw), word) }) {
				return true
			}
		}
		if at == "." {
			return false
		}
	}
}

// names reports a word in the settings of a manager: a key of .npmrc or .yarnrc by its name, anything else wherever it stands.
func names(file, text, word string) bool {
	if file != ".npmrc" && file != ".yarnrc" {
		return strings.Contains(text, word)
	}
	for line := range strings.Lines(text) {
		key := strings.FieldsFunc(strings.TrimLeft(line, " \t\"'"), func(r rune) bool { return strings.ContainsRune("= \t\r\n\"'[]", r) })
		if len(key) == 0 {
			continue
		}
		name := key[0][strings.LastIndexByte(key[0], ':')+1:] // a setting may belong to one registry: //host/:cafile
		if name == word || strings.HasSuffix(name, "-"+word) {
			return true
		}
	}
	return false
}

func installWords(manager string, berry, update bool) []string {
	switch {
	case manager == bun && update:
		return []string{"install", "--ignore-scripts"}
	case manager == bun:
		return []string{"install", "--frozen-lockfile", "--ignore-scripts"}
	case manager == npm && update:
		return []string{"install", "--ignore-scripts", "--no-audit", "--no-fund"}
	case manager == npm:
		return []string{"ci", "--ignore-scripts", "--no-audit", "--no-fund"}
	case manager == pnpm && update:
		return []string{"install", "--no-frozen-lockfile", "--ignore-scripts"}
	case manager == pnpm:
		return []string{"install", "--frozen-lockfile", "--ignore-scripts"}
	case berry && update:
		return []string{"install", "--no-immutable", "--mode=skip-build"}
	case berry:
		return []string{"install", "--immutable", "--mode=skip-build"}
	case update:
		return []string{"install", "--ignore-scripts", "--non-interactive"}
	}
	return []string{"install", "--frozen-lockfile", "--ignore-scripts", "--non-interactive"}
}

// causeOf reads why a manager failed from what it printed.
func causeOf(ctx context.Context, printed string) string {
	has := func(words ...string) bool {
		return slices.ContainsFunc(words, func(w string) bool { return strings.Contains(printed, w) })
	}
	switch {
	case ctx.Err() != nil:
		return projectdeps.CauseTimeout
	case has("can only install packages when your package.json", "ERR_PNPM_OUTDATED_LOCKFILE", "Your lockfile needs to be updated", "YN0028",
		"needs to be updated, but `--locked`", "changed significantly since poetry.lock", "is not present in the lock file", "cannot update the lock file", "lockfile is frozen",
		"because frozen mode is set"):
		return projectdeps.CauseLockMismatch
	case has("ENOSPC", "no space left on device", "No space left on device"):
		return projectdeps.CauseNoSpace
	case has("ENOTFOUND", "EAI_AGAIN", "ECONNREFUSED", "ECONNRESET", "ETIMEDOUT", "ENETUNREACH", "no such host", "dial tcp", "network is unreachable",
		"dns error", "Could not connect", "Failed to establish a new connection", "Temporary failure in name resolution", "nodename nor servname", "Could not resolve host", "All attempts to connect", "UnknownHostException", "SocketTimeoutException", "Could not GET", "Could not HEAD", "Could not transfer", "NU1301", "Could not reach host"):
		return projectdeps.CauseNoNetwork
	}
	return projectdeps.CauseFailed
}

// madeBy lists the folders a manager has made for a set.
func (k *Kit) madeBy(ctx context.Context, folder string, set projectdeps.Set) []string {
	top := managerNamed(set.Manager).folder
	if top == projectdeps.FolderName {
		return k.made(ctx, folder, set.Dir)
	}
	at := path.Join(set.Dir, top)
	if st, err := os.Lstat(filepath.Join(folder, filepath.FromSlash(at))); top == "" || err != nil || !st.IsDir() {
		return nil
	}
	return []string{at}
}

// made lists the folders of dependencies of Node below the folder of a lock file: a workspace has one in some of its packages too. A
// project below with a lock file of its own keeps its own.
func (k *Kit) made(ctx context.Context, folder, dir string) []string {
	own, _ := k.lockSets(ctx, folder)
	var out []string
	top := filepath.Join(folder, filepath.FromSlash(dir))
	_ = filepath.WalkDir(top, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return nil //nolint:nilerr // what cannot be read holds nothing this installation made
		}
		rel, err := filepath.Rel(folder, p)
		if err != nil {
			return fs.SkipDir
		}
		rel = filepath.ToSlash(rel)
		switch {
		case d.Name() == ".git":
			return fs.SkipDir
		case d.Name() == projectdeps.FolderName:
			if kept, err := k.git(ctx, folder, "ls-files", "--", ":(literal)"+rel); err == nil && kept == "" {
				out = append(out, rel)
			}
			return fs.SkipDir
		case p != top && slices.ContainsFunc(own, func(s projectdeps.Set) bool {
			return s.Dir == rel && managerNamed(s.Manager).folder == projectdeps.FolderName
		}):
			return fs.SkipDir
		}
		return nil
	})
	return out
}

// cloned copies the ready dependencies of another copy of the same work by the file system: on APFS and the like it shares the
// blocks, so neither the network nor the disk pays again.
func (k *Kit) cloned(ctx context.Context, r projectjobs.Request, set *projectdeps.Set, log *os.File) bool {
	near := filepath.Dir(r.Folder)
	if r.Work == "" || filepath.Base(near) != boxesDir {
		return false
	}
	copies, _ := os.ReadDir(near)
	for _, c := range copies {
		from := filepath.Join(near, c.Name())
		if from == r.Folder || !c.IsDir() {
			continue
		}
		rec, err := projectdeps.Load(from)
		if err != nil || rec.Work != r.Work {
			continue
		}
		src, found := rec.Find(set.Dir, set.Manager)
		if !found || src.State != projectdeps.StateReady || src.Fingerprint != set.Fingerprint || len(src.Folders) == 0 || !present(from, src.Folders) {
			continue
		}
		if k.copyFolders(ctx, from, r.Folder, src.Folders, log) {
			set.Folders, set.ScriptsFailed = union(set.Folders, src.Folders), src.ScriptsFailed
			return true
		}
		return false // a half copy is replaced by an installation
	}
	return false
}

func (k *Kit) copyFolders(ctx context.Context, from, to string, folders []string, log *os.File) bool {
	root, err := os.OpenRoot(to)
	if err != nil {
		return false
	}
	defer func() { _ = root.Close() }()
	words := []string{"/bin/cp", "-a", "--reflink=auto"}
	if runtime.GOOS == "darwin" {
		words = []string{"/bin/cp", "-cRp"}
	}
	for _, f := range folders {
		parent, err := root.Stat(path.Dir(f))
		if err != nil || !parent.IsDir() || root.RemoveAll(f) != nil {
			return false
		}
		code, err := k.exec(ctx, command{argv: append(slices.Clone(words), filepath.Join(from, filepath.FromSlash(f)), filepath.Join(to, filepath.FromSlash(f))), dir: to, shown: "copy " + f + " from another copy of this work"}, log)
		if err != nil || code != 0 {
			return false
		}
	}
	return true
}

func union(a, b []string) []string {
	out := slices.Clone(a)
	for _, f := range b {
		if !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	return out
}

// packageScripts runs the installation scripts of the packages that have one, by their names: the scripts of the project and of its
// workspaces never run. git of these scripts is an empty repository of their own, so none of them sets up the one of the owner.
func (k *Kit) packageScripts(ctx context.Context, folder string, set projectdeps.Set, words []string, log *os.File) bool {
	names := map[string]bool{}
	for _, f := range set.Folders {
		collectScripts(filepath.Join(folder, filepath.FromSlash(f)), names)
	}
	if len(names) == 0 {
		return true
	}
	if set.Manager == yarn || set.Manager == bun {
		var ok bool
		if words, ok = k.manager(npm); !ok {
			return false
		}
	}
	argv := append(slices.Clone(words), "rebuild")
	for name := range names {
		argv = append(argv, name)
	}
	slices.Sort(argv[len(words)+1:])
	code, err := k.behind(ctx, folder, command{argv: argv, dir: filepath.Join(folder, filepath.FromSlash(set.Dir)), env: managerEnv(set.Manager)}, access{out: true, ownGit: true}, log)
	return err == nil && code == 0
}

// collectScripts adds the names of the packages of a node_modules folder that run something at their installation. A link is a
// package of the project itself or one met at its real place.
func collectScripts(folder string, names map[string]bool) {
	entries, _ := os.ReadDir(folder)
	for _, e := range entries {
		at := filepath.Join(folder, e.Name())
		switch {
		case !e.IsDir():
		case e.Name() == ".pnpm":
			stores, _ := os.ReadDir(at)
			for _, s := range stores {
				collectScripts(filepath.Join(at, s.Name(), projectdeps.FolderName), names)
			}
		case strings.HasPrefix(e.Name(), "@"):
			scoped, _ := os.ReadDir(at)
			for _, s := range scoped {
				if s.IsDir() {
					collectPackage(filepath.Join(at, s.Name()), e.Name()+"/"+s.Name(), names)
				}
			}
		case !strings.HasPrefix(e.Name(), "."):
			collectPackage(at, e.Name(), names)
		}
	}
}

func collectPackage(dir, name string, names map[string]bool) {
	if raw, err := os.ReadFile(filepath.Join(dir, manifest)); err == nil { //nolint:gosec // a package of the folder just installed
		var pkg struct {
			Scripts map[string]any `json:"scripts"`
		}
		_ = json.Unmarshal(raw, &pkg)
		_, gyp := os.Stat(filepath.Join(dir, "binding.gyp"))
		if (pkg.Scripts["preinstall"] != nil || pkg.Scripts["install"] != nil || pkg.Scripts["postinstall"] != nil || gyp == nil) && packageName.MatchString(name) {
			names[name] = true
		}
	}
	collectScripts(filepath.Join(dir, projectdeps.FolderName), names)
}

func freeBytes(dir string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, err
	}
	return st.Bavail * uint64(st.Bsize), nil // the size of a block is positive; its type differs by system
}
