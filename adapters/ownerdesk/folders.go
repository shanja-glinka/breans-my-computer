// Package ownerdesk is what the personal assistant may use on the owner's computer (D-223 item 6): the folders the owner allowed it
// to read, and short notices on the screen. Everything here stays on the computer: the assistant learns the name of a folder and
// never its path.
package ownerdesk

import (
	"context"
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

	"golang.org/x/text/unicode/norm"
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
	return f.Inode != 0 && f.Inode == inode && f.Born == born
}

// Allow adds the folder at path, the real path a person chose and the caller checked. A folder already in the list keeps its name.
func (d Desk) Allow(ctx context.Context, path string, now time.Time) (Folder, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return Folder{}, err
	}
	added := Folder{Path: path, AllowedAt: now.UTC()}
	added.Inode, added.Born = identity(info)
	err = d.change(ctx, func(all []Folder) ([]Folder, error) {
		if i := slices.IndexFunc(all, func(f Folder) bool { return f.Path == path }); i >= 0 {
			added.Name = all[i].Name
			if all[i].Inode == added.Inode && all[i].Born == added.Born {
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

// readsKept is how long it is remembered which request read the owner's files; a request of the assistant ends long before.
const readsKept = 24 * time.Hour

type readMark struct {
	Request string    `json:"request"`
	At      time.Time `json:"at"`
}

// NoteRead remembers that request read a file of the owner.
func (d Desk) NoteRead(ctx context.Context, request string, now time.Time) error {
	unlock, err := d.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	var marks []readMark
	if err := d.read(readsFile, &marks); err != nil {
		return err
	}
	marks = slices.DeleteFunc(marks, func(m readMark) bool { return m.Request == request || now.Sub(m.At) >= readsKept })
	return d.write(readsFile, append(marks, readMark{Request: request, At: now.UTC()}))
}

// HasRead reports whether request read a file of the owner.
func (d Desk) HasRead(request string) (bool, error) {
	var marks []readMark
	if err := d.read(readsFile, &marks); err != nil {
		return false, err
	}
	return slices.ContainsFunc(marks, func(m readMark) bool { return m.Request == request }), nil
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
