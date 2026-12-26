package projectkit

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/projectdeps"
)

// The packages, the compiled parts and the interpreters of a project lie in a cache of its own (D-242): the code of one project writes
// there, so another project never reads it. The copies of one repository share the cache.
//
//	<user cache>/Breans/projects/<key>/lock   held by every job of the project; its date is the birth of the cache
//	<user cache>/Breans/projects/<key>/used   its date is the last job
//	<user cache>/Breans/projects/<key>/files  what the project may write

// maxCacheBytes bounds the caches of all projects together.
const maxCacheBytes = 5 << 30

const goneCache = ".gone-"

var errNoCache = errors.New("кэш проекта на этом компьютере не создался")

// userCaches is the folder of the caches of all projects; "" when the person has no home.
func userCaches() string {
	base, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	return filepath.Join(base, "Breans", "projects")
}

// cacheAt is the place of the cache of the project of a copy: the repository names it, by its real path and its own number, so a
// repository made anew at the same path starts with an empty one.
func (k *Kit) cacheAt(folder string) (string, error) {
	of := folder
	if git, err := projectdeps.GitDir(folder); err == nil {
		of = git
	} else if st, err := os.Lstat(filepath.Join(folder, ".git")); err == nil && st.IsDir() { //nolint:gosec // the folder of the project
		of = filepath.Join(folder, ".git")
	}
	at, err := filepath.EvalSymlinks(of)
	if err != nil {
		return "", errNoCache
	}
	st, err := os.Stat(at) //nolint:gosec // the repository of the project
	if err != nil || !filepath.IsAbs(k.caches) {
		return "", errNoCache
	}
	sum := sha256.Sum256(fmt.Appendf(nil, "%s\x00%s\x00%d", guardVersion, at, inode(st)))
	return filepath.Join(k.caches, hex.EncodeToString(sum[:16])), nil
}

// cacheOf is the folder of the cache a command may write.
func (k *Kit) cacheOf(folder string) (string, error) {
	at, err := k.cacheAt(folder)
	if err != nil {
		return "", err
	}
	files := filepath.Join(at, "files")
	if os.MkdirAll(files, 0o700) != nil { //nolint:gosec // the cache of this program, named by a digest
		return "", errNoCache
	}
	return filepath.EvalSymlinks(files)
}

// holdCache keeps the cache of the project where it is until release: nobody takes away what a job works with.
func (k *Kit) holdCache(folder string) (release func(), err error) {
	at, err := k.cacheAt(folder)
	if err != nil {
		return nil, err
	}
	for range 5 {
		if os.MkdirAll(at, 0o700) != nil { //nolint:gosec // the cache of this program, named by a digest
			return nil, errNoCache
		}
		lock, err := os.OpenFile(filepath.Join(at, "lock"), os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600) //nolint:gosec // the same
		if err != nil {
			continue // it is being taken away
		}
		if flock(lock, syscall.LOCK_SH) == nil && sameFile(lock) {
			used := filepath.Join(at, "used")
			if f, err := os.OpenFile(used, os.O_WRONLY|os.O_CREATE|syscall.O_NOFOLLOW, 0o600); err == nil { //nolint:gosec // the same
				_ = f.Close()
			}
			_ = os.Chtimes(used, time.Time{}, time.Now())
			return func() { _ = lock.Close() }, nil
		}
		_ = lock.Close()
	}
	return nil, errNoCache
}

// cacheBorn is when the cache of the project was made; false when there is none.
func (k *Kit) cacheBorn(folder string) (time.Time, bool) {
	at, err := k.cacheAt(folder)
	if err != nil {
		return time.Time{}, false
	}
	st, err := os.Lstat(filepath.Join(at, "lock")) //nolint:gosec // the cache of this program, named by a digest
	if err != nil {
		return time.Time{}, false
	}
	return st.ModTime(), true
}

// trimCaches takes the caches of the projects nobody has worked with for the longest time away until all of them fit the bound.
func (k *Kit) trimCaches() {
	if !filepath.IsAbs(k.caches) {
		return
	}
	entries, _ := os.ReadDir(k.caches)
	type cache struct {
		at    string
		used  time.Time
		bytes int64
	}
	var all []cache
	total := int64(0)
	for _, e := range entries {
		at := filepath.Join(k.caches, e.Name())
		if !e.IsDir() {
			continue
		}
		if strings.HasPrefix(e.Name(), goneCache) {
			_ = removeAll(at) // an earlier removal did not finish
			continue
		}
		c := cache{at: at, bytes: bytesOf(at)}
		if st, err := os.Lstat(filepath.Join(at, "used")); err == nil { //nolint:gosec // a cache of this program
			c.used = st.ModTime()
		}
		all, total = append(all, c), total+c.bytes
	}
	slices.SortFunc(all, func(a, b cache) int { return a.used.Compare(b.used) })
	for _, c := range all {
		if total <= k.cacheLimit {
			return
		}
		if takeAway(c.at) {
			total -= c.bytes
		}
	}
}

// takeAway removes a cache no job holds: it goes under another name first, so a job that comes now makes a new one.
func takeAway(at string) bool {
	lock, err := os.OpenFile(filepath.Join(at, "lock"), os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600) //nolint:gosec // a cache of this program
	if err != nil {
		return false
	}
	defer func() { _ = lock.Close() }()
	gone := filepath.Join(filepath.Dir(at), goneCache+filepath.Base(at))
	if flock(lock, syscall.LOCK_EX|syscall.LOCK_NB) != nil || !sameFile(lock) || os.Rename(at, gone) != nil { //nolint:gosec // a cache of this program
		return false
	}
	return removeAll(gone) == nil
}

func flock(f *os.File, how int) error {
	for {
		if err := syscall.Flock(int(f.Fd()), how); !errors.Is(err, syscall.EINTR) {
			return err
		}
	}
}

// sameFile reports whether the open file is still the one at its path.
func sameFile(f *os.File) bool {
	open, err := f.Stat()
	at, statErr := os.Lstat(f.Name()) //nolint:gosec // the lock of a cache of this program
	return err == nil && statErr == nil && os.SameFile(open, at)
}

// bytesOf is the room a tree takes on the disk.
func bytesOf(top string) int64 {
	total := int64(0)
	_ = filepath.WalkDir(top, func(_ string, d fs.DirEntry, err error) error { //nolint:gosec // a cache of this program
		if err != nil {
			return nil //nolint:nilerr // what cannot be read is not counted
		}
		if info, err := d.Info(); err == nil {
			if st, ok := info.Sys().(*syscall.Stat_t); ok {
				total += st.Blocks * 512
			}
		}
		return nil
	})
	return total
}

func inode(info fs.FileInfo) uint64 {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return st.Ino
	}
	return 0
}

func ofThisPerson(info fs.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Getuid()
}
