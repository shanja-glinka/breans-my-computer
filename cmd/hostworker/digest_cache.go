package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// digestCache keeps the content digests of the CLI files of a system host (IMPL-118). Every launch compares the digest of the executable
// with the one that was approved, and reading 300 MB for it took five to six seconds of the first answer of a conversation on a server. A
// digest is kept only for a file nobody but root can change, neither the worker nor the agent user, and only while the kernel reports the
// very same file: the change time it keeps cannot be set back without root. A file changed within digestSettles is not kept, since a clock
// with coarse ticks can give two changes one time. Any other file is read at every call, as before.
type digestCache struct {
	now func() time.Time // nil is the system clock

	mu      sync.Mutex
	digests map[string]keptDigest
}

// digestSettles is how long a file must have stood unchanged before its digest is kept.
const digestSettles = time.Minute

type keptDigest struct{ identity, digest string }

func (c *digestCache) of(path string) (string, error) {
	if c == nil {
		return fileDigest(path)
	}
	file, err := os.Open(path) //nolint:gosec // the CLI file the runner resolved
	if err != nil {
		return "", err
	}
	defer file.Close() //nolint:errcheck // read-only file
	now := time.Now
	if c.now != nil {
		now = c.now
	}
	before, changed, fixed := fixedFile(path, file)
	if !fixed || now().Sub(changed) < digestSettles {
		return digestOf(file)
	}
	c.mu.Lock()
	kept := c.digests[path]
	c.mu.Unlock()
	if kept.identity == before {
		return kept.digest, nil
	}
	digest, err := digestOf(file)
	if err != nil {
		return "", err
	}
	// The digest belongs to one state of the file: a file replaced or written while it was read is not kept.
	if after, _, still := fixedFile(path, file); !still || after != before {
		return "", errors.New("the CLI file changed while it was read")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.digests == nil {
		c.digests = map[string]keptDigest{}
	}
	c.digests[path] = keptDigest{identity: before, digest: digest}
	return digest, nil
}

func digestOf(r io.Reader) (string, error) {
	h := sha256.New()
	if _, err := io.Copy(h, r); err != nil {
		return "", err
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

// fixedFile returns the identity of the open file and the time of its last change when only root can change it and what its path names: a regular file and every
// directory above it belong to root and give nobody else the right to write, no part of the path is a link, and this process is not root.
func fixedFile(path string, file *os.File) (identity string, changed time.Time, fixed bool) {
	info, err := file.Stat()
	if err != nil || os.Geteuid() == 0 || !filepath.IsAbs(path) || !info.Mode().IsRegular() {
		return "", time.Time{}, false
	}
	named, err := os.Lstat(path)
	if err != nil || !os.SameFile(info, named) {
		return "", time.Time{}, false
	}
	identity, changed, ok := rootOnly(info)
	if !ok {
		return "", time.Time{}, false
	}
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		above, err := os.Lstat(dir)
		if err != nil || !above.IsDir() {
			return "", time.Time{}, false
		}
		if _, _, ok := rootOnly(above); !ok {
			return "", time.Time{}, false
		}
		if dir == filepath.Dir(dir) {
			return identity, changed, true
		}
	}
}
