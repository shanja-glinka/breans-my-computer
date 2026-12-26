// Package projectdeps is the record of the dependencies this computer installed into its copy of a project (D-223 items 1 and
// 5): which folders it made, from which lock file, and why an installation failed. The record lies in the administrative
// directory of the worktree, outside the folder an agent may write, and goes away with the copy. The preparation writes it; the
// delivery, the release and the scan of a copy read it.
package projectdeps

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

// File is the name of the record in the administrative directory of a worktree.
const File = "breans-deps.json"

// FolderName is the name of the folder of dependencies of a Node project.
const FolderName = "node_modules"

// VenvName is the name of the folder of dependencies of a Python project.
const VenvName = ".venv"

// VendorName is the name of the folder of dependencies of a PHP project.
const VendorName = "vendor"

const maxRecordBytes = 1 << 20

// RetryAfter is how long a failed installation of the same lock file is not tried again by itself.
const RetryAfter = 30 * time.Minute

// The states of a set.
const (
	StateInstalling = "installing"
	StateReady      = "ready"
	StateFailed     = "failed"
)

// The causes of a failed preparation: a closed list, shown to the person as project_unprepared:<cause>. CauseNoGuard and
// CauseNoBubblewrap speak of the whole project, the others of one set of dependencies.
const (
	CauseNoNPM        = "no_npm"
	CauseNoPNPM       = "no_pnpm"
	CauseNoYarn       = "no_yarn"
	CauseNoGo         = "no_go"
	CauseNoUV         = "no_uv"
	CauseNoPython     = "no_python"
	CauseNoPoetry     = "no_poetry"
	CauseNoPHP        = "no_php"
	CauseNoComposer   = "no_composer"
	CauseNoBun        = "no_bun"
	CauseNoCargo      = "no_cargo"
	CauseNoJava       = "no_java"
	CauseNoGradle     = "no_gradle"
	CauseNoMaven      = "no_maven"
	CauseNoDotnet     = "no_dotnet"
	CauseNoRuby       = "no_ruby"
	CauseNoGuard      = "no_guard"
	CauseNoBubblewrap = "no_bubblewrap"
	CauseNoNetwork    = "no_network"
	CauseNoSpace      = "no_space"
	CauseLockMismatch = "lock_mismatch"
	CauseTimeout      = "timeout"
	CauseFailed       = "install_failed"
)

// ErrNotCopy reports a folder that is not a worktree: the computer installs nothing into it.
var ErrNotCopy = errors.New("projectdeps: the folder is not a copy made by git worktree")

// Set is what one lock file asks for.
type Set struct {
	// Dir is the folder of the lock file from the top of the copy, "." for the top.
	Dir string `json:"dir"`
	// Manager is npm, pnpm, yarn, bun, go, uv, poetry, pip, composer, cargo, gradle, maven, dotnet or bundler.
	Manager string `json:"manager"`
	// Fingerprint names the content of the lock file the set was installed from.
	Fingerprint string `json:"fingerprint"`
	State       string `json:"state"`
	Cause       string `json:"cause,omitempty"`
	// ScriptsFailed reports packages that are installed while an installation script of one of them failed.
	ScriptsFailed bool `json:"scripts_failed,omitempty"`
	// Folders are the folders the computer made, from the top of the copy, each with one of the names FolderName, VenvName and
	// VendorName; none for a manager that keeps the packages in the cache of the project (go, cargo and the like).
	Folders []string  `json:"folders,omitempty"`
	At      time.Time `json:"at"`
}

// Record is the dependencies of one copy. Work is the work the copy belongs to: only its copies share an installation.
type Record struct {
	Work string `json:"work"`
	Sets []Set  `json:"sets"`
}

// Find returns the set of a lock file.
func (r Record) Find(dir, manager string) (Set, bool) {
	i := slices.IndexFunc(r.Sets, func(s Set) bool { return s.Dir == dir && s.Manager == manager })
	if i < 0 {
		return Set{}, false
	}
	return r.Sets[i], true
}

// Put adds the set or replaces the one of the same lock file.
func (r *Record) Put(set Set) {
	r.Sets = slices.DeleteFunc(slices.Clone(r.Sets), func(s Set) bool { return s.Dir == set.Dir && s.Manager == set.Manager })
	r.Sets = append(r.Sets, set)
}

// Load reads the record of a copy; a copy without one has an empty record.
func Load(folder string) (Record, error) {
	admin, err := adminDir(folder)
	if err != nil {
		return Record{}, err
	}
	raw, err := readFile(filepath.Join(admin, File))
	if errors.Is(err, os.ErrNotExist) {
		return Record{}, nil
	}
	if err != nil {
		return Record{}, err
	}
	var r Record
	if err := json.Unmarshal(raw, &r); err != nil {
		return Record{}, err
	}
	return r, nil
}

// Save replaces the record of a copy in one step.
func Save(folder string, r Record) error {
	admin, err := adminDir(folder)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	// The temporary file is beside the administrative directory and not in it: a release counts the files it finds there.
	tmp, err := os.CreateTemp(filepath.Dir(filepath.Dir(admin)), ".breans-deps-")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, err = tmp.Write(raw)
	if err := errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(admin, File))
}

// Folders returns the folders of dependencies the computer made in the copy and that are there now, from the top of the copy
// with slashes. A folder reached through a link is not one of them.
func Folders(folder string) []string {
	r, err := Load(folder)
	if err != nil {
		return nil
	}
	var out []string
	for _, set := range r.Sets {
		for _, f := range set.Folders {
			if ValidFolder(f) && !slices.Contains(out, f) && realDir(folder, f) {
				out = append(out, f)
			}
		}
	}
	return out
}

// Holds reports whether the path, from the top of the copy with slashes, is one of the folders or lies in one.
func Holds(folders []string, p string) bool {
	p = strings.TrimSuffix(p, "/")
	return slices.ContainsFunc(folders, func(f string) bool { return p == f || strings.HasPrefix(p, f+"/") })
}

// Shield puts a .gitignore of its own into every folder of dependencies of the copy, so git never lists what is inside, whatever
// the project says of it. The excludes of the owner's repository are not touched.
func Shield(folder string) {
	root, err := os.OpenRoot(folder)
	if err != nil {
		return
	}
	defer func() { _ = root.Close() }()
	for _, f := range Folders(folder) {
		name := f + "/.gitignore"
		if raw, err := ReadRegular(root, name, maxRecordBytes); err == nil && string(raw) == ignoreAll {
			continue
		}
		_ = root.Remove(name) // a link in its place is not followed
		if f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644); err == nil {
			_, _ = f.WriteString(ignoreAll)
			_ = f.Close()
		}
	}
}

const ignoreAll = "*\n"

// Remove deletes the folders of dependencies of the copy; nothing outside the copy is reached through a link.
func Remove(folder string) error {
	folders := Folders(folder)
	if len(folders) == 0 {
		return nil
	}
	root, err := os.OpenRoot(folder)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	var failed error
	for _, f := range folders {
		failed = errors.Join(failed, root.RemoveAll(f))
	}
	return failed
}

// ValidFolder reports a clean relative path to a folder of dependencies inside a copy.
func ValidFolder(f string) bool {
	return f != "" && path.Clean(f) == f && filepath.IsLocal(filepath.FromSlash(f)) &&
		slices.Contains([]string{FolderName, VenvName, VendorName}, path.Base(f))
}

// realDir reports a directory whose path from the top of the copy holds no link.
func realDir(folder, rel string) bool {
	at := folder
	for part := range strings.SplitSeq(rel, "/") {
		at = filepath.Join(at, part)
		if info, err := os.Lstat(at); err != nil || !info.IsDir() {
			return false
		}
	}
	return true
}

// GitDir is the directory of git the copy shares with the folder of the owner: its configuration and hooks lie there.
func GitDir(folder string) (string, error) {
	admin, err := adminDir(folder)
	if err != nil {
		return "", err
	}
	return filepath.Dir(filepath.Dir(admin)), nil
}

// adminDir is the administrative directory of the worktree at folder, which names that folder back.
func adminDir(folder string) (string, error) {
	dotGit := filepath.Join(folder, ".git")
	info, err := os.Lstat(dotGit)
	if err != nil || !info.Mode().IsRegular() {
		return "", ErrNotCopy
	}
	raw, err := readFile(dotGit)
	if err != nil {
		return "", err
	}
	admin, ok := strings.CutPrefix(strings.TrimSpace(string(raw)), "gitdir: ")
	if admin = from(folder, admin); !ok || filepath.Base(filepath.Dir(admin)) != "worktrees" {
		return "", ErrNotCopy
	}
	back, err := readFile(filepath.Join(admin, "gitdir"))
	if err != nil || from(admin, strings.TrimSpace(string(back))) != dotGit {
		return "", ErrNotCopy
	}
	return admin, nil
}

// from is p, which git may write relative to dir, as a clean absolute path.
func from(dir, p string) string {
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Join(dir, p)
}

func readFile(name string) ([]byte, error) {
	root, err := os.OpenRoot(filepath.Dir(name))
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	return ReadRegular(root, filepath.Base(name), maxRecordBytes)
}

// ErrNotRegular reports a name that is there and is no regular file of a sane size.
var ErrNotRegular = errors.New("projectdeps: not a regular file")

// ReadRegular reads a regular file of at most limit bytes under root. It never waits: a named pipe in the place of a file would hold
// the delivery of the turns until somebody writes into it.
func ReadRegular(root *os.Root, name string, limit int64) ([]byte, error) {
	f, err := root.OpenFile(filepath.FromSlash(name), os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() || st.Size() > limit {
		return nil, ErrNotRegular
	}
	return io.ReadAll(io.LimitReader(f, limit))
}
