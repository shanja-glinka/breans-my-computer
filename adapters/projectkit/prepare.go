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
	if err != nil {
		out.Unprepared = projectdeps.CauseFailed
		return
	}
	rec.Work = r.Work
	defer projectdeps.Shield(r.Folder)
	for _, set := range sets {
		old, found := rec.Find(set.Dir, set.Manager)
		ready := found && old.State == projectdeps.StateReady && old.Fingerprint == set.Fingerprint && present(r.Folder, old.Folders)
		if ready && (!r.Write || set.Manager == golang || !k.drifted(ctx, r.Folder, set, old)) {
			out.Prepared = append(out.Prepared, label(set))
			out.ScriptsFailed = out.ScriptsFailed || old.ScriptsFailed
			continue
		}
		set.Folders = slices.Clone(old.Folders) // what an earlier installation made stays ours
		top := path.Join(set.Dir, projectdeps.FolderName)
		var theirs []string // what lay there before any installation of ours; the record must not claim it, for it would go with the copy
		if set.Manager != golang {
			theirs = slices.DeleteFunc(k.made(ctx, r.Folder, set.Dir), func(f string) bool { return slices.Contains(old.Folders, f) })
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

// drifted reports a package.json changed after the installation: the manager says whether its lock file still fits.
func (k *Kit) drifted(ctx context.Context, folder string, set, old projectdeps.Set) bool {
	list, err := k.git(ctx, folder, "ls-files", "-z", "--cached", "--others", "--exclude-standard", "--", ":(glob)"+path.Join(set.Dir, "**", manifest))
	if err != nil {
		return false
	}
	return slices.ContainsFunc(strings.Split(list, "\x00"), func(name string) bool {
		st, err := os.Lstat(filepath.Join(folder, filepath.FromSlash(name)))
		return name != "" && err == nil && st.ModTime().After(old.At)
	})
}

// install brings one set and returns the cause of a failure, or "".
func (k *Kit) install(ctx context.Context, r projectjobs.Request, set *projectdeps.Set, log *os.File) string {
	words, ok := k.manager(set.Manager)
	if !ok {
		return map[string]string{npm: projectdeps.CauseNoNPM, pnpm: projectdeps.CauseNoPNPM, yarn: projectdeps.CauseNoYarn, golang: projectdeps.CauseNoGo}[set.Manager]
	}
	dir := filepath.Join(r.Folder, filepath.FromSlash(set.Dir))
	if set.Manager != golang && !r.Write && k.cloned(ctx, r, set, log) {
		return ""
	}
	if free, err := freeBytes(r.Folder); err == nil && free < minFreeBytes {
		_, _ = fmt.Fprintln(log, "Свободно меньше 2 ГБ: установка не начата.")
		return projectdeps.CauseNoSpace
	}
	berry := false
	if set.Manager == yarn {
		raw, err := readInside(r.Folder, path.Join(set.Dir, yarnLock), maxLockFile)
		berry = err == nil && strings.Contains(string(raw), berryLockMarker)
	}
	var store []string
	if set.Manager == pnpm {
		store = k.pnpmStore(ctx, words)
	}
	attempt := func(update bool) string {
		at := size(log)
		// No script runs here, neither of the project nor of a package.
		argv := slices.Concat(words, installWords(set.Manager, berry, update), store)
		code, err := k.exec(ctx, command{argv: argv, shown: printable(argv[:len(argv)-len(store)]), dir: dir, env: append(scriptEnv(), managerEnv(set.Manager)...)}, log)
		if err == nil && code == 0 {
			return ""
		}
		return causeOf(ctx, since(log.Name(), at, 64<<10))
	}
	cause := attempt(false)
	if cause == projectdeps.CauseLockMismatch && r.Write {
		if cause = attempt(true); cause == "" {
			if fp, err := fingerprint(r.Folder, set.Dir, set.Manager); err == nil {
				set.Fingerprint = fp
			}
		}
	}
	if set.Manager == golang {
		return cause
	}
	set.Folders = union(set.Folders, k.made(ctx, r.Folder, set.Dir))
	if cause == "" {
		// A project without packages gets no folder: the record names only what is there.
		set.Folders = slices.DeleteFunc(set.Folders, func(f string) bool {
			_, err := os.Lstat(filepath.Join(r.Folder, filepath.FromSlash(f)))
			return err != nil
		})
		set.ScriptsFailed = !k.packageScripts(ctx, r.Folder, *set, words, log)
	}
	return cause
}

// pnpmStore names the store pnpm has for the person: on another disk pnpm would make one of its own inside the project.
func (k *Kit) pnpmStore(ctx context.Context, words []string) []string {
	out, err := k.output(ctx, lookEnv(k.Env, "HOME"), append(slices.Clone(words), "store", "path")...)
	if at := strings.TrimSpace(out); err == nil && filepath.IsAbs(at) {
		return []string{"--store-dir=" + filepath.Dir(at)}
	}
	return nil
}

func installWords(manager string, berry, update bool) []string {
	switch {
	case manager == golang:
		return []string{"mod", "download"}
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
	case has("can only install packages when your package.json", "ERR_PNPM_OUTDATED_LOCKFILE", "Your lockfile needs to be updated", "YN0028"):
		return projectdeps.CauseLockMismatch
	case has("ENOSPC", "no space left on device"):
		return projectdeps.CauseNoSpace
	case has("ENOTFOUND", "EAI_AGAIN", "ECONNREFUSED", "ECONNRESET", "ETIMEDOUT", "ENETUNREACH", "no such host", "dial tcp", "network is unreachable"):
		return projectdeps.CauseNoNetwork
	}
	return projectdeps.CauseFailed
}

// made lists the folders of dependencies below the folder of a lock file: a workspace has one in some of its packages too. A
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
		case p != top && slices.ContainsFunc(own, func(s projectdeps.Set) bool { return s.Dir == rel && s.Manager != golang }):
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
// workspaces never run. git of these scripts is cut off from the copy, so none of them sets up the repository of the owner.
func (k *Kit) packageScripts(ctx context.Context, folder string, set projectdeps.Set, words []string, log *os.File) bool {
	names := map[string]bool{}
	for _, f := range set.Folders {
		collectScripts(filepath.Join(folder, filepath.FromSlash(f)), names)
	}
	if len(names) == 0 {
		return true
	}
	if set.Manager == yarn {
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
	env, clean, err := k.apartFromGit(ctx)
	if err != nil {
		return false
	}
	defer clean()
	code, err := k.exec(ctx, command{argv: behindGuard(folder, argv), dir: filepath.Join(folder, filepath.FromSlash(set.Dir)), env: append(scriptEnv(), env...), shown: printable(argv)}, log)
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

// apartFromGit gives the scripts of the packages an empty repository of their own: what they configure in git goes there.
func (k *Kit) apartFromGit(ctx context.Context) (env []string, clean func(), err error) {
	tmp, err := os.MkdirTemp("", "breans-git-")
	if err != nil {
		return nil, nil, err
	}
	clean = func() { _ = os.RemoveAll(tmp) }
	repo := filepath.Join(tmp, "repo")
	if _, err := k.git(ctx, tmp, "init", "--quiet", "--bare", repo); err != nil {
		clean()
		return nil, nil, err
	}
	return []string{"GIT_DIR=" + repo, "GIT_CONFIG_GLOBAL=" + filepath.Join(tmp, "config"), "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0"}, clean, nil
}

const macGuard = "/usr/bin/sandbox-exec"

// behindGuard lets the script of a package write only to the copy and to the caches of the managers in the home directory, where the
// system can hold it to that (macOS): the folder of the owner, its git and what lies beside the copy stay as they are.
func behindGuard(folder string, argv []string) []string {
	git, err := projectdeps.GitDir(folder)
	if _, statErr := os.Stat(macGuard); runtime.GOOS != "darwin" || statErr != nil || err != nil {
		return argv
	}
	paths := func(all ...string) string {
		var out strings.Builder
		for _, p := range all {
			if resolved, err := filepath.EvalSymlinks(p); err == nil {
				p = resolved
			}
			out.WriteString(` (subpath "` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(p) + `")`)
		}
		return out.String()
	}
	open := []string{os.TempDir(), "/private/tmp", "/private/var/folders", "/dev"}
	if home, err := os.UserHomeDir(); err == nil {
		for _, cache := range []string{"Library/Caches", "Library/pnpm", ".cache", ".npm", ".yarn", ".local/share/pnpm", ".node-gyp", ".electron-gyp"} {
			open = append(open, filepath.Join(home, cache))
		}
	}
	// The last rule that fits decides.
	profile := "(version 1)(allow default)(deny file-write*)(allow file-write*" + paths(open...) + ")(deny file-write*" + paths(filepath.Dir(git)) + ")(allow file-write*" +
		paths(folder) + ")(deny file-write*" + paths(git) + ")"
	return append([]string{macGuard, "-p", profile}, argv...)
}

func freeBytes(dir string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, err
	}
	return st.Bavail * uint64(st.Bsize), nil // the size of a block is positive; its type differs by system
}
