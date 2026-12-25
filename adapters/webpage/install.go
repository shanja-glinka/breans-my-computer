package webpage

import (
	"archive/tar"
	"archive/zip"
	"compress/bzip2"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/videoengine"
)

// The installer follows videoengine (D-196): pinned archives, checked size and SHA-256, a private staging directory and one
// rename. It differs in what it takes: whole trees of a zip, very large model files and one plain file.

// ErrNotInstalled reports that a set of programs is not (yet) on the computer.
var ErrNotInstalled = errors.New("webpage: the program is not installed")

// ErrTampered reports that an installed program differs from its pin: it is never run.
var ErrTampered = errors.New("webpage: an installed program differs from its pin")

// InstalledFile marks a finished installation inside the directory of its version.
const InstalledFile = "installed.json"

// maxTreeBytes bounds what the browser tree may unpack to.
const maxTreeBytes = 700 << 20

// Target is the platform of this build in the form of [Targets].
func Target() string { return runtime.GOOS + "-" + runtime.GOARCH }

// Installing reports that an installation holds the lock of root now.
func Installing(root string) bool {
	f, err := os.OpenFile(filepath.Join(root, ".install.lock"), os.O_RDWR, 0) //nolint:gosec // root is the tools directory of the program
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return errors.Is(err, syscall.EWOULDBLOCK)
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false
}

// CheckPrograms checks every pinned file of an installed set in dir that lies under one of dirs, and the program itself, against
// their pins and returns the path of the program.
func CheckPrograms(dir string, archives []videoengine.Archive, program string, dirs ...string) (string, error) {
	if dir == "" {
		return "", fmt.Errorf("%w: no toolset was given", ErrNotInstalled)
	}
	at := func(rel string) string { return filepath.Join(dir, filepath.FromSlash(rel)) }
	found := false
	for _, a := range archives {
		for _, m := range a.Members {
			if m.To != program && !slices.ContainsFunc(dirs, func(d string) bool { return strings.HasPrefix(m.To, d) }) {
				continue
			}
			if err := checkFile(at(m.To), m); err != nil {
				return "", err
			}
			found = found || m.To == program
		}
	}
	if !found {
		return "", fmt.Errorf("webpage: %s is not a pinned program", program)
	}
	return at(program), nil
}

// checkFile hashes an installed file and compares it with its pin; a file that is a link, writable by others or different is
// never handed out.
func checkFile(p string, m videoengine.Member) error {
	st, err := os.Lstat(p)
	if err != nil {
		return fmt.Errorf("%w: %s: %w", ErrNotInstalled, m.To, err)
	}
	if !st.Mode().IsRegular() || st.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%w: %s is not a regular file closed to others", ErrTampered, m.To)
	}
	sum, err := fileSHA256(p)
	if err != nil {
		return err
	}
	if sum != m.SHA256 {
		return fmt.Errorf("%w: %s", ErrTampered, m.To)
	}
	return nil
}

// Progress receives one line about the installation.
type Progress func(line string)

func allowedDownload(u *url.URL) error {
	switch u.Hostname() {
	case "storage.googleapis.com", "github.com", "objects.githubusercontent.com", "release-assets.githubusercontent.com":
		if u.Scheme == "https" && u.User == nil && (u.Port() == "" || u.Port() == "443") {
			return nil
		}
	}
	return fmt.Errorf("webpage: download from %s is not allowed", u.Redacted())
}

// Client returns the HTTP client of the installation: redirects only to the allowed hosts, at most five.
func Client() *http.Client {
	return &http.Client{
		Timeout: time.Hour,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("webpage: too many redirects")
			}
			return allowedDownload(req.URL)
		},
	}
}

// Set is one pinned set of programs to install under Root.
type Set struct {
	Root, Version, Title, Target string
	Archives                     []videoengine.Archive
}

// NoSpaceError reports that the disk has no room for a set.
type NoSpaceError struct{ Need, Free int64 }

func (e *NoSpaceError) Error() string {
	return fmt.Sprintf("webpage: the installation needs %d MB of free disk space, there are %d MB", e.Need>>20, e.Free>>20)
}

// checkSpace refuses a set the disk has no room for: the archives with what they unpack to take up to three times their size.
func checkSpace(root string, total int64) error {
	var st syscall.Statfs_t
	if err := syscall.Statfs(root, &st); err != nil {
		return nil //nolint:nilerr // a disk that does not tell is not a reason to refuse: a full one fails on its own
	}
	free := int64(st.Bavail) * int64(st.Bsize) //nolint:gosec,unconvert // the types differ between the systems; the product fits
	if need := 3*total + 100<<20; free < need {
		return &NoSpaceError{Need: need, Free: free}
	}
	return nil
}

// Install assembles the archives of a set in a staging directory of its root and gives it the version name in one rename.
// One installation runs at a time; a second caller waits for it. What an ended installation has downloaded of an archive stays, and
// the next one goes on from there.
func Install(ctx context.Context, set Set, client *http.Client, progress Progress) (string, error) {
	root, final := set.Root, filepath.Join(set.Root, set.Version)
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", err
	}
	unlock, err := LockFile(ctx, filepath.Join(root, ".install.lock"))
	if err != nil {
		return "", err
	}
	defer unlock()
	if _, err := os.Stat(filepath.Join(final, InstalledFile)); err == nil {
		return final, nil
	}
	// A crashed installation leaves its staging directory behind: nobody else is installing while the lock is held.
	old, _ := filepath.Glob(filepath.Join(root, ".staging-*"))
	for _, dir := range old {
		_ = os.RemoveAll(dir)
	}
	staging, err := os.MkdirTemp(root, ".staging-")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(staging) }()
	var total int64
	for _, a := range set.Archives {
		total += a.Size
	}
	say := func(format string, args ...any) {
		if progress != nil {
			progress(fmt.Sprintf(format, args...))
		}
	}
	if err := checkSpace(root, total); err != nil {
		return "", err
	}
	say("%s %s: скачиваю %d арх., %.0f МБ", set.Title, set.Version, len(set.Archives), float64(total)/(1<<20))
	for i, a := range set.Archives {
		say("[%d/%d] %s", i+1, len(set.Archives), path.Base(a.URL))
		if err := installArchive(ctx, client, root, staging, a); err != nil {
			return "", fmt.Errorf("%s: %w", path.Base(a.URL), err)
		}
	}
	mark, _ := json.Marshal(map[string]string{"version": set.Version, "target": set.Target, "installed": time.Now().UTC().Format(time.RFC3339)})
	if err := os.WriteFile(filepath.Join(staging, InstalledFile), mark, 0o600); err != nil {
		return "", err
	}
	if err := os.Rename(staging, final); err != nil {
		return "", err
	}
	say("%s %s: установлено", set.Title, set.Version)
	return final, nil
}

// LockFile takes an exclusive file lock, waiting for its holder while ctx allows. The lock is shared by all processes of the
// computer and is released when the holder dies.
func LockFile(ctx context.Context, p string) (func(), error) {
	f, err := os.OpenFile(p, os.O_CREATE|os.O_RDWR, 0o600) //nolint:gosec // p is a lock file in a directory of the program
	if err != nil {
		return nil, err
	}
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); _ = f.Close() }, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			_ = f.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			_ = f.Close()
			return nil, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// partPrefix begins the name of a download kept between installations; the rest is the digest of its pin.
const partPrefix = ".part-"

// installArchive downloads one pinned archive and takes its pinned files and trees into staging. An unfinished
// download stays in root, so an installation that ran out of time is continued and not begun again.
func installArchive(ctx context.Context, client *http.Client, root, staging string, a videoengine.Archive) error {
	part := filepath.Join(root, partPrefix+a.SHA256)
	tmp, err := os.OpenFile(part, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600) //nolint:gosec // a file of the tools directory named by a pin
	if err != nil {
		return err
	}
	defer func() { _ = tmp.Close() }()
	h := sha256.New()
	have, err := io.Copy(h, io.LimitReader(tmp, a.Size+1))
	if err != nil {
		return err
	}
	if have > a.Size { // not a part of this archive
		_ = os.Remove(part)
		return fmt.Errorf("webpage: the kept download is larger than its pin; it is removed, install again")
	}
	err = resume(ctx, client, a.Pin, tmp, h, have)
	for again := 1; errors.Is(err, errNoRange) && again <= downloadRestarts; again++ {
		if _, err := tmp.Seek(0, io.SeekStart); err != nil {
			return err
		}
		if err := tmp.Truncate(0); err != nil {
			return err
		}
		h.Reset()
		err = resume(ctx, client, a.Pin, tmp, h, 0)
	}
	if err != nil {
		if errors.Is(err, errDigest) {
			_ = os.Remove(part) // never continued: every byte of it is in doubt
		}
		return err
	}
	defer func() { _ = os.Remove(part) }() // whole: taken now or refused for its content
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		return err
	}
	switch a.Kind {
	case KindZip, KindApp:
		return extractZip(tmp, a, staging)
	case KindTar:
		return extractTar(bzip2.NewReader(tmp), a, staging)
	case KindFile:
		if len(a.Members) != 1 {
			return errors.New("webpage: a plain download has one member")
		}
		return writeMember(tmp, a.Members[0], staging, a.Size)
	default:
		return fmt.Errorf("webpage: archive kind %q", a.Kind)
	}
}

// downloadAttempts bounds how often an interrupted download is taken up again: the models are hundreds of megabytes.
const downloadAttempts = 8

// downloadIdle is how long a connection may bring nothing; an attempt that brought downloadProgress is not counted as failed.
const (
	downloadIdle     = 30 * time.Second
	downloadProgress = 1 << 20
)

// downloadRestarts bounds how often a download begins again at a server that gives no ranges.
const downloadRestarts = 3

// download writes the body of the pinned URL into w and checks its size and digest. An interrupted transfer goes on from
// where it stopped; the digest covers the whole of what was written.
func download(ctx context.Context, client *http.Client, pin videoengine.Pin, w io.Writer) error {
	return resume(ctx, client, pin, w, sha256.New(), 0)
}

// errDigest reports a finished download that is not the pinned one.
var errDigest = errors.New("webpage: the download differs from its pin")

// errNoRange reports a server that answers a request for the rest of a file with the whole of it.
var errNoRange = errors.New("webpage: the server gives no ranges")

// resume is [download] from byte n on; h has the bytes before it.
func resume(ctx context.Context, client *http.Client, pin videoengine.Pin, w io.Writer, h hash.Hash, n int64) error {
	for attempt := 1; n < pin.Size; attempt++ {
		got, again, err := downloadFrom(ctx, client, pin, n, io.MultiWriter(w, h))
		n += got
		if got >= downloadProgress {
			attempt = 1 // a poor network cuts a large file many times; only attempts that bring nothing count
		}
		if err == nil || n == pin.Size && ctx.Err() == nil { // a connection that hangs after the last byte has brought the whole file
			break
		}
		if !again || attempt >= downloadAttempts || ctx.Err() != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(attempt) * time.Second):
		}
	}
	if n != pin.Size {
		return fmt.Errorf("%w: %d bytes, pinned %d", errDigest, n, pin.Size)
	}
	if sum := hex.EncodeToString(h.Sum(nil)); sum != pin.SHA256 {
		return fmt.Errorf("%w: SHA-256 %s, pinned %s", errDigest, sum, pin.SHA256)
	}
	return nil
}

// wakingReader puts the idle limit off with every read that brings something.
type wakingReader struct {
	from io.Reader
	idle *time.Timer
}

func (r wakingReader) Read(p []byte) (int, error) {
	n, err := r.from.Read(p)
	if n > 0 {
		r.idle.Reset(downloadIdle)
	}
	return n, err
}

// downloadFrom writes the body from offset on, never more than one byte past the pinned size; again reports a failure that
// another request may get past.
func downloadFrom(ctx context.Context, client *http.Client, pin videoengine.Pin, offset int64, w io.Writer) (n int64, again bool, err error) {
	// A connection that stays open and brings nothing is cut, and the next request goes on from the same byte.
	ctx, cut := context.WithCancel(ctx)
	defer cut()
	idle := time.AfterFunc(downloadIdle, cut)
	defer idle.Stop()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pin.URL, http.NoBody)
	if err != nil {
		return 0, false, err
	}
	if err := allowedDownload(req.URL); err != nil {
		return 0, false, err
	}
	want := http.StatusOK
	if offset > 0 {
		req.Header.Set("Range", "bytes="+strconv.FormatInt(offset, 10)+"-")
		want = http.StatusPartialContent
	}
	res, err := client.Do(req)
	if err != nil {
		return 0, true, err
	}
	defer func() { _ = res.Body.Close() }()
	if offset > 0 && res.StatusCode == http.StatusOK {
		return 0, false, errNoRange
	}
	if res.StatusCode != want {
		return 0, res.StatusCode >= http.StatusInternalServerError, fmt.Errorf("webpage: download answered %s", res.Status)
	}
	if offset > 0 && !strings.HasPrefix(res.Header.Get("Content-Range"), fmt.Sprintf("bytes %d-", offset)) {
		return 0, false, errors.New("webpage: the server answered another range")
	}
	n, err = io.Copy(w, io.LimitReader(wakingReader{res.Body, idle}, pin.Size+1-offset))
	if err == nil && offset+n < pin.Size {
		err = io.ErrUnexpectedEOF
	}
	return n, err != nil, err
}

// treeTarget maps a name of an archive into a tree of a, refusing names that leave it.
func treeTarget(a videoengine.Archive, name string) (to string, ok bool, err error) {
	for _, t := range a.Trees {
		rel, inside := strings.CutPrefix(name, t.From+"/")
		if !inside {
			continue
		}
		if !fs.ValidPath(rel) || strings.Contains(rel, "\\") {
			return "", false, fmt.Errorf("webpage: unsafe name %q in the archive", name)
		}
		return path.Join(t.To, rel), true, nil
	}
	return "", false, nil
}

func member(a videoengine.Archive, name string) (videoengine.Member, bool) {
	for _, m := range a.Members {
		if m.From == name {
			return m, true
		}
	}
	return videoengine.Member{}, false
}

func extractZip(f *os.File, a videoengine.Archive, staging string) error {
	st, err := f.Stat()
	if err != nil {
		return err
	}
	zr, err := zip.NewReader(f, st.Size())
	if err != nil {
		return err
	}
	found := map[string]bool{}
	var tree int64
	var links [][2]string
	for _, e := range zr.File {
		name := e.Name
		if strings.HasSuffix(name, "/") {
			continue
		}
		link := e.Mode()&fs.ModeType == fs.ModeSymlink && a.Kind == KindApp
		if !link && !e.Mode().IsRegular() {
			return fmt.Errorf("webpage: %q in the archive is not a regular file", name)
		}
		m, pinned := member(a, name)
		to, inTree, err := treeTarget(a, name)
		if err != nil {
			return err
		}
		if !pinned && !inTree {
			continue
		}
		size := int64(e.UncompressedSize64) //nolint:gosec // bounded by maxTreeBytes below before anything is written
		tree += size
		if size < 0 || tree > maxTreeBytes {
			return fmt.Errorf("webpage: the archive unpacks to more than %d bytes", maxTreeBytes)
		}
		r, err := e.Open()
		if err != nil {
			return err
		}
		switch {
		case link:
			var target []byte
			target, err = io.ReadAll(io.LimitReader(r, 4096))
			links = append(links, [2]string{to, string(target)})
		case pinned:
			err = writeMember(r, m, staging, size)
			found[m.From] = true
		default:
			// An application bundle runs programs that are not pinned one by one; the digest of the archive covers them.
			mode := os.FileMode(0o644)
			if e.Mode()&0o111 != 0 {
				mode = 0o755
			}
			err = writeFile(r, filepath.Join(staging, filepath.FromSlash(to)), size, mode, nil)
		}
		_ = r.Close()
		if err != nil {
			return err
		}
	}
	for _, t := range a.Trees {
		if err := makeLinks(staging, t.To, links); err != nil {
			return err
		}
	}
	return allFound(a, found)
}

// makeLinks creates the links of one tree after all of its files: each stays inside the tree, none leads through another
// while being created, and every one of them must end at something of the tree.
func makeLinks(staging, tree string, links [][2]string) error {
	if len(links) == 0 {
		return nil
	}
	names := map[string]bool{}
	for _, l := range links {
		names[l[0]] = true
	}
	inside := func(p string) bool { return strings.HasPrefix(p, tree+"/") }
	for _, l := range links {
		name, target := l[0], l[1]
		if !inside(name) {
			continue
		}
		if target == "" || path.IsAbs(target) || strings.Contains(target, "\\") || !inside(path.Join(path.Dir(name), target)) {
			return fmt.Errorf("webpage: the link %q of the archive leads outside", name)
		}
		for dir := path.Dir(name); dir != "."; dir = path.Dir(dir) {
			if names[dir] {
				return fmt.Errorf("webpage: the link %q of the archive lies under another link", name)
			}
		}
		p := filepath.Join(staging, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			return err
		}
		if err := os.Symlink(target, p); err != nil {
			return err
		}
	}
	root, err := filepath.EvalSymlinks(filepath.Join(staging, filepath.FromSlash(tree)))
	if err != nil {
		return err
	}
	for _, l := range links {
		end, err := filepath.EvalSymlinks(filepath.Join(staging, filepath.FromSlash(l[0])))
		if err != nil || !strings.HasPrefix(end, root+string(filepath.Separator)) {
			return fmt.Errorf("webpage: the link %q of the archive leads nowhere or outside", l[0])
		}
	}
	return nil
}

func extractTar(r io.Reader, a videoengine.Archive, staging string) error {
	tr := tar.NewReader(r)
	found := map[string]bool{}
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		m, ok := member(a, path.Clean(strings.TrimPrefix(hdr.Name, "./")))
		if !ok || hdr.Typeflag != tar.TypeReg {
			continue
		}
		if err := writeMember(tr, m, staging, hdr.Size); err != nil {
			return err
		}
		found[m.From] = true
	}
	return allFound(a, found)
}

func allFound(a videoengine.Archive, found map[string]bool) error {
	for _, m := range a.Members {
		if !found[m.From] {
			return fmt.Errorf("webpage: the archive has no %s", m.From)
		}
	}
	return nil
}

// writeMember writes one pinned file and checks its digest. The destination is a name of the pin, never of the archive.
func writeMember(r io.Reader, m videoengine.Member, staging string, size int64) error {
	mode := os.FileMode(0o644)
	if m.Exec {
		mode = 0o755
	}
	h := sha256.New()
	if err := writeFile(r, filepath.Join(staging, filepath.FromSlash(m.To)), size, mode, h); err != nil {
		return err
	}
	if sum := hex.EncodeToString(h.Sum(nil)); sum != m.SHA256 {
		return fmt.Errorf("webpage: %s has SHA-256 %s, pinned %s", m.To, sum, m.SHA256)
	}
	return nil
}

func writeFile(r io.Reader, dst string, size int64, mode os.FileMode, also io.Writer) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
		return err
	}
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode) //nolint:gosec // dst is a checked path inside the private staging directory
	if err != nil {
		return err
	}
	var w io.Writer = f
	if also != nil {
		w = io.MultiWriter(f, also)
	}
	n, err := io.Copy(w, io.LimitReader(r, size+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if n != size {
		return fmt.Errorf("webpage: %s: %d bytes, the archive said %d", filepath.Base(dst), n, size)
	}
	return os.Chmod(dst, mode)
}

func fileSHA256(p string) (string, error) {
	f, err := os.Open(p) //nolint:gosec // p is a file of the toolset or of the staging directory
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
