// Package ownerdesk is what the personal assistant may use on the owner's computer (D-223 item 6): the folders the owner allowed it
// to read, and short notices on the screen. Everything here stays on the computer: the assistant learns the name of a folder and
// never its path.
package ownerdesk

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/skillcatalogv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostfiles"
)

// Folder is a folder the owner allowed the assistant to read.
type Folder struct {
	// Name is how the assistant and the owner call it: the last part of the path, with a number when the name is taken.
	Name string `json:"name"`
	// Path is the real path, with every link resolved. It never leaves the computer.
	Path string `json:"path"`
	// Inode is the directory the owner chose: another one put at the same path is not allowed with it.
	Inode uint64 `json:"inode"`
	// Born is when that directory was made, where the system says it.
	Born int64 `json:"born,omitempty"`
	// AllowedAt is when the owner chose it.
	AllowedAt time.Time `json:"allowedAt"`
	// WritableAt is set separately by the owner for this directory.
	WritableAt *time.Time `json:"writableAt,omitempty"`
	// Device distinguishes directories on different volumes with the same inode.
	Device uint64 `json:"device,omitempty"`
	// WatchedAt is when the owner asked to be told about new files in it (watch.go); nil when they did not.
	WatchedAt *time.Time `json:"watchedAt,omitempty"`
}

// MaxFolders bounds the list.
const MaxFolders = 50

var (
	// ErrTooMany reports a full list.
	ErrTooMany = errors.New("ownerdesk: too many allowed folders")
	// ErrUnknown reports a name that is not in the list.
	ErrUnknown = errors.New("ownerdesk: no allowed folder of this name")
	// ErrLimit reports that too many windows or notices were shown lately.
	ErrLimit = errors.New("ownerdesk: the limit is reached")
)

// Desk keeps its files in one private directory of the data of the work core, which every sandbox of a turn denies.
type Desk struct{ dir string }

// Open returns the desk of the data directory of the work core.
func Open(dataDir string) (Desk, error) {
	d := Desk{dir: filepath.Join(dataDir, "desk")}
	return d, os.MkdirAll(d.dir, 0o700)
}

const (
	foldersFile = "folders.json"
	readsFile   = "reads.json"
)

// Folders lists the allowed folders in the order they were allowed.
func (d Desk) Folders() ([]Folder, error) {
	var out []Folder
	err := d.read(foldersFile, &out)
	return out, err
}

// ComputerFolders projects only safe display names and the separate write grants into a catalogue report.
func (d Desk) ComputerFolders() ([]skillcatalogv1.ComputerFolder, error) {
	folders, err := d.Folders()
	if err != nil {
		return nil, err
	}
	var out []skillcatalogv1.ComputerFolder
	for _, folder := range folders {
		name := strings.TrimSpace(folder.Name)
		if name == "" || name == "." || name == ".." || !utf8.ValidString(name) || strings.ContainsAny(name, `/\`) || strings.IndexFunc(name, unicode.IsControl) >= 0 {
			continue
		}
		if utf8.RuneCountInString(name) > 120 {
			name = string([]rune(name)[:119]) + "…"
		}
		out = append(out, skillcatalogv1.ComputerFolder{Name: name, Writable: folder.WritableAt != nil})
		if len(out) == MaxFolders {
			break
		}
	}
	return out, nil
}

// Find returns the allowed folder of a name; the case and the form of the letters do not matter.
func (d Desk) Find(name string) (Folder, error) {
	all, err := d.Folders()
	if err != nil {
		return Folder{}, err
	}
	i := slices.IndexFunc(all, func(f Folder) bool { return sameName(f.Name, name) })
	if i < 0 {
		return Folder{}, ErrUnknown
	}
	return all[i], nil
}

// Holds reports whether info is of the directory the owner allowed.
func (f Folder) Holds(info os.FileInfo) bool {
	inode, born := identity(info)
	return f.Inode != 0 && f.Inode == inode && f.Born == born && (f.Device == 0 || f.Device == device(info))
}

// Allow adds the folder at path, the real path a person chose and the caller checked. A folder already in the list keeps its name.
func (d Desk) Allow(ctx context.Context, path string, now time.Time) (Folder, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return Folder{}, err
	}
	added := Folder{Path: path, AllowedAt: now.UTC()}
	added.Inode, added.Born = identity(info)
	added.Device = device(info)
	err = d.change(ctx, func(all []Folder) ([]Folder, error) {
		if i := slices.IndexFunc(all, func(f Folder) bool { return f.Path == path }); i >= 0 {
			added.Name = all[i].Name
			if all[i].Holds(info) {
				added.WritableAt = all[i].WritableAt
				added.WatchedAt = all[i].WatchedAt
			}
			all[i] = added
			return all, nil
		}
		if len(all) >= MaxFolders {
			return nil, ErrTooMany
		}
		base := norm.NFC.String(filepath.Base(path))
		added.Name = base
		for n := 2; slices.ContainsFunc(all, func(f Folder) bool { return sameName(f.Name, added.Name) }); n++ {
			added.Name = base + " (" + strconv.Itoa(n) + ")"
		}
		return append(all, added), nil
	})
	return added, err
}

// Forget removes the folder of a name from the list; the folder itself is not touched.
func (d Desk) Forget(ctx context.Context, name string) error {
	return d.change(ctx, func(all []Folder) ([]Folder, error) {
		left := slices.DeleteFunc(slices.Clone(all), func(f Folder) bool { return sameName(f.Name, name) })
		if len(left) == len(all) {
			return nil, ErrUnknown
		}
		return left, nil
	})
}

// AllowWrite records the owner's choice for the directory they saw when asked.
func (d Desk) AllowWrite(ctx context.Context, chosen Folder, now time.Time) error {
	return d.setWrite(ctx, chosen, &now)
}

// TakeWrite removes write permission for the chosen directory.
func (d Desk) TakeWrite(ctx context.Context, chosen Folder) error {
	return d.setWrite(ctx, chosen, nil)
}

func (d Desk) setWrite(ctx context.Context, chosen Folder, at *time.Time) error {
	return d.change(ctx, func(all []Folder) ([]Folder, error) {
		i := slices.IndexFunc(all, func(f Folder) bool { return sameName(f.Name, chosen.Name) })
		if i < 0 {
			return nil, ErrUnknown
		}
		f := &all[i]
		if f.Path != chosen.Path || f.Inode != chosen.Inode || f.Born != chosen.Born || f.Device != chosen.Device || !f.AllowedAt.Equal(chosen.AllowedAt) {
			return nil, ErrMoved
		}
		if at != nil {
			info, err := os.Lstat(f.Path)
			if err != nil || !info.IsDir() || !f.Holds(info) {
				return nil, ErrMoved
			}
			f.Device = device(info)
			utc := at.UTC()
			at = &utc
		}
		f.WritableAt = at
		return all, nil
	})
}

func device(info os.FileInfo) uint64 {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Dev) //nolint:gosec // Darwin dev_t is signed. Keep the opaque identifier intact for comparisons with the recorded folder.
	}
	return 0
}

// ChangesDir is the private directory of the file change journal.
func (d Desk) ChangesDir() string { return filepath.Join(d.dir, "changes") }

func sameName(a, b string) bool {
	return strings.EqualFold(norm.NFC.String(strings.TrimSpace(a)), norm.NFC.String(strings.TrimSpace(b)))
}

func (d Desk) change(ctx context.Context, f func([]Folder) ([]Folder, error)) error {
	unlock, err := d.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	all, err := d.Folders()
	if err != nil {
		return err
	}
	if all, err = f(all); err != nil {
		return err
	}
	return d.write(foldersFile, all)
}

// Take counts one more use of kind and refuses it with [ErrLimit] when there were already most in the last window.
func (d Desk) Take(ctx context.Context, kind string, most int, window time.Duration, now time.Time) error {
	unlock, err := d.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	var uses []time.Time
	if err := d.read(kind+".json", &uses); err != nil {
		return err
	}
	// A time ahead of now is of a clock set back since; it must not hold the limit for ever.
	uses = slices.DeleteFunc(uses, func(t time.Time) bool { return now.Sub(t) >= window || t.After(now) })
	if len(uses) >= most {
		return ErrLimit
	}
	return d.write(kind+".json", append(uses, now.UTC()))
}

// TakeWriteWindow reserves one of the shared invitations to grant write access.
func (d Desk) TakeWriteWindow(ctx context.Context, now time.Time) error {
	return d.Take(ctx, "write-windows", 3, 10*time.Minute, now)
}

// readsKept is how long it is remembered which request read the owner's files; a request of the assistant ends long before.
const readsKept = 24 * time.Hour

// ReadFile identifies the exact version the assistant read through the desk.
type ReadFile struct {
	Path   string            `json:"path"`
	Device uint64            `json:"device"`
	Inode  uint64            `json:"inode"`
	SHA    [sha256.Size]byte `json:"sha256"`
}

// Reads records the observed files and anything that rules out direct application.
type Reads struct {
	Files   []ReadFile `json:"files,omitempty"`
	Other   bool       `json:"other,omitempty"`
	Private bool       `json:"private,omitempty"`
	Changed bool       `json:"changed,omitempty"`
}

type readMark struct {
	Request string    `json:"request"`
	At      time.Time `json:"at"`
	Reads   *Reads    `json:"reads,omitempty"`
}

func (m readMark) observed() Reads {
	if m.Reads == nil {
		return Reads{Other: true, Private: true}
	}
	return *m.Reads
}

// NoteRead remembers a note or an unclassified private read.
func (d Desk) NoteRead(ctx context.Context, request string, now time.Time) error {
	return d.updateReads(ctx, request, now, func(r *Reads) { r.Other, r.Private = true, true })
}

// NotePage remembers a public page without restricting later page reads.
func (d Desk) NotePage(ctx context.Context, request string, now time.Time) error {
	return d.updateReads(ctx, request, now, func(r *Reads) { r.Other = true })
}

// NoteFile remembers the bytes and identity of a file before they reach the assistant.
func (d Desk) NoteFile(ctx context.Context, request, path string, info os.FileInfo, data []byte, now time.Time) error {
	inode, _ := identity(info)
	mark := ReadFile{Path: path, Device: device(info), Inode: inode, SHA: sha256.Sum256(data)}
	return d.updateReads(ctx, request, now, func(r *Reads) {
		if i := slices.IndexFunc(r.Files, func(f ReadFile) bool { return f.Path == path }); i >= 0 {
			r.Files[i] = mark
		} else {
			r.Files = append(r.Files, mark)
		}
		r.Private = true
	})
}

// NoteChanged keeps subsequent changes for this request waiting for confirmation.
func (d Desk) NoteChanged(ctx context.Context, request string, now time.Time) error {
	return d.updateReads(ctx, request, now, func(r *Reads) { r.Changed = true })
}

func (d Desk) updateReads(ctx context.Context, request string, now time.Time, update func(*Reads)) error {
	unlock, err := d.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	var marks []readMark
	if err := d.read(readsFile, &marks); err != nil {
		return err
	}
	marks = slices.DeleteFunc(marks, func(m readMark) bool { return now.Sub(m.At) >= readsKept })
	var r Reads
	if i := slices.IndexFunc(marks, func(m readMark) bool { return m.Request == request }); i >= 0 {
		r = marks[i].observed()
		marks = slices.Delete(marks, i, i+1)
	}
	update(&r)
	return d.write(readsFile, append(marks, readMark{Request: request, At: now.UTC(), Reads: &r}))
}

// ReadHistory returns what the assistant read within this request.
func (d Desk) ReadHistory(request string) (Reads, error) {
	var marks []readMark
	if err := d.read(readsFile, &marks); err != nil {
		return Reads{}, err
	}
	for _, m := range marks {
		if m.Request == request {
			return m.observed(), nil
		}
	}
	return Reads{}, nil
}

// HasRead reports whether request read a private file or note.
func (d Desk) HasRead(request string) (bool, error) {
	r, err := d.ReadHistory(request)
	return r.Private, err
}

func (d Desk) lock(ctx context.Context) (func(), error) {
	f, err := os.OpenFile(filepath.Join(d.dir, ".lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() { _ = f.Close() }, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			_ = f.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			_ = f.Close()
			return nil, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func (d Desk) read(name string, out any) error {
	data, err := os.ReadFile(filepath.Join(d.dir, name)) //nolint:gosec // a file of the desk's own directory
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("ownerdesk: %s cannot be read: %w", name, err)
	}
	return nil
}

func (d Desk) write(name string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	next := filepath.Join(d.dir, "."+name+".next") // written under the lock
	if err := os.WriteFile(next, data, 0o600); err != nil {
		return err
	}
	return os.Rename(next, filepath.Join(d.dir, name))
}

// SecretPath reports a path with a part that holds keys, passwords or the data of a browser; such a file is not given even from an
// allowed folder. It adds to the names [hostfiles.Filter] refuses everywhere.
func SecretPath(parts []string) bool {
	filter := hostfiles.Filter{Names: []string{
		".ssh", ".aws", ".azure", ".gnupg", ".kube", ".docker", ".password-store", ".codex", ".claude", ".breans", ".pypirc", ".pgpass", ".htpasswd",
		".git-credentials", ".bash_history", ".zsh_history", ".mozilla", ".config", "Keychains", "wallet.dat",
		"Cookies", "Cookies.binarycookies", "Login Data", "Login Data For Account", "Web Data", "Local State", "key3.db", "key4.db", "cert9.db",
		"logins.json", "cookies.sqlite", "places.sqlite",
	}}
	for _, part := range parts {
		if part == "" || part == "." {
			continue
		}
		lower := strings.ToLower(part)
		if filter.Check([]string{part}) != nil {
			return true
		}
		for _, key := range []string{"id_dsa", "id_ecdsa", "id_ed25519"} { // id_rsa is among the names of the filter
			if strings.HasPrefix(lower, key) {
				return true
			}
		}
		switch filepath.Ext(lower) {
		case ".pfx", ".kdbx", ".keystore", ".jks", ".ppk", ".gpg", ".keychain", ".keychain-db", ".ovpn", ".mobileprovision":
			return true
		}
	}
	return false
}

// FileNameIssue says which path policy a name failed.
type FileNameIssue string

// File name issues distinguish a path error from a protected component.
const (
	FileNamePath      FileNameIssue = "path"
	FileNameDirectory FileNameIssue = "directory"
	FileNameSecret    FileNameIssue = "secret"
	FileNameNotes     FileNameIssue = "notes"
	FileNameSettings  FileNameIssue = "settings"
	FileNameProtected FileNameIssue = "protected"
)

// CheckFileName checks the shared document path policy and returns the component that caused a refusal.
func CheckFileName(root, path string, write bool) (issue FileNameIssue, blockedName string) {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return FileNamePath, ""
	}
	var parts []string
	for c := range strings.SplitSeq(filepath.ToSlash(rel), "/") {
		if c != "" && c != "." {
			parts = append(parts, c)
		}
	}
	if len(parts) == 0 {
		return FileNameDirectory, ""
	}
	if err := (hostfiles.Filter{}).Check(parts); err != nil {
		return FileNameSecret, ""
	}
	for _, name := range orch.WorkspaceNoteDirNames() {
		if holdsComponents(parts, name, false) {
			return FileNameNotes, name
		}
	}
	if write {
		for _, name := range noWriteNames() {
			if holdsComponents(parts, name, false) {
				return FileNameSettings, name
			}
		}
		for _, name := range orch.WorkspaceProtectedNames() {
			if holdsComponents(parts, name, true) {
				return FileNameProtected, name
			}
		}
	}
	return "", ""
}

// CheckDeskFileName checks both the document rules and the additional desk exclusions.
func CheckDeskFileName(root, path string) error {
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == "." || !filepath.IsLocal(rel) || SecretPath(strings.Split(filepath.ToSlash(rel), "/")) {
		return ErrPathProtected
	}
	if issue, _ := CheckFileName(root, path, true); issue != "" {
		return ErrPathProtected
	}
	return nil
}

// ErrPathProtected means the name is outside its root or may hold protected data.
var ErrPathProtected = errors.New("ownerdesk: protected file name")

// ChangeFolder checks the named folder against the caller's current policy.
func (d Desk) ChangeFolder(name string, check func(path string) (string, error)) (Folder, error) {
	folder, err := d.Find(name)
	if err != nil {
		return Folder{}, err
	}
	canonical, err := check(folder.Path)
	if err != nil || canonical != folder.Path || SecretPath(strings.Split(filepath.ToSlash(canonical), "/")) {
		return Folder{}, ErrMoved
	}
	return folder, nil
}

// noWriteNames are the names of [orch.WorkspaceNoWriteGlobs] without their "**/" and "/**": a path that holds one of them at any
// depth is not written.
func noWriteNames() []string {
	var names []string
	for _, glob := range orch.WorkspaceNoWriteGlobs() {
		name := strings.TrimSuffix(strings.TrimPrefix(glob, "**/"), "/**")
		if name != "" && !strings.Contains(name, "*") && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return names
}

// holdsComponents reports whether the components of parts hold the components of name in a row, ignoring case as the file
// systems of macOS do: at the start only when anchored, at any depth otherwise.
func holdsComponents(parts []string, name string, anchored bool) bool {
	want := strings.Split(name, "/")
	for at := 0; at+len(want) <= len(parts); at++ {
		match := true
		for i, w := range want {
			if !strings.EqualFold(parts[at+i], w) {
				match = false
				break
			}
		}
		if match {
			return true
		}
		if anchored {
			return false
		}
	}
	return false
}
