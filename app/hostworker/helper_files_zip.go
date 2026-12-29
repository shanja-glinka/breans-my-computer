package hostworker

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// helperArchiveBytes and helperArchiveEntries bound what one subfolder of out may hold for it to be packed.
const (
	helperArchiveBytes   = 512 << 20
	helperArchiveEntries = helperSkillCopyEntries
)

// packedFolder is the archive of one subfolder of out.
type packedFolder struct {
	path, sha string
	// size is the size of the archive, total the bytes of the files read into it, count how many files it holds.
	size, total int64
	count       int
	// skipped are the entries left out, each with its path inside the folder and the reason.
	skipped []string
}

// packHelperFolder writes the archive zipName of the subfolder name of out under keepDir. Every file passes the checks of a file of
// its own: a regular file read as the one listed, in full and no longer than it, never through a link, never under a name that marks
// a secret, never a copy of a skill file; what is left out is named. Each folder is opened as the one that was listed, and every
// path in the archive starts with the folder's name and cannot leave it. It stops when ctx ends.
func packHelperFolder(ctx context.Context, out *os.Root, name, keepDir, zipName string, skillFiles map[string]bool, protected VariableProtection) (packed packedFolder, err error) {
	listed, err := out.Lstat(name)
	if err != nil || !safeArchiveName(name) {
		return packed, errFolderChanged
	}
	sub, err := openListedRoot(out, name, listed)
	if err != nil {
		return packed, err
	}
	defer sub.Close() //nolint:errcheck // read-only
	if err := os.MkdirAll(keepDir, 0o700); err != nil {
		return packed, err
	}
	keep, err := os.OpenRoot(keepDir)
	if err != nil {
		return packed, err
	}
	defer keep.Close() //nolint:errcheck // closed after the archive it holds was closed
	dst, err := keep.OpenFile(zipName, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return packed, err
	}
	defer func() {
		if err != nil {
			_ = keep.Remove(zipName)
		}
	}()
	p := &folderPacker{protected: protected, ctx: ctx, archive: zip.NewWriter(dst), prefix: name, skillFiles: skillFiles, packed: &packed}
	err = p.tree(sub, "")
	if cerr := p.archive.Close(); err == nil {
		err = cerr
	}
	if cerr := dst.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return packed, err
	}
	f, err := keep.Open(zipName)
	if err != nil {
		return packed, err
	}
	defer f.Close() //nolint:errcheck // read-only
	sum := sha256.New()
	if packed.size, err = io.Copy(sum, contextReader{ctx, f}); err != nil {
		return packed, err
	}
	packed.path, packed.sha = filepath.Join(keepDir, zipName), hex.EncodeToString(sum.Sum(nil))
	return packed, nil
}

// errFolderChanged reports a folder that is no longer the one that was listed.
var errFolderChanged = errors.New("the folder is not the one that was listed")

// openListedRoot opens the folder name of parent as a root of its own only while it is still the folder listed as info, so that a
// folder swapped for a link or for another one after the listing is not read.
func openListedRoot(parent *os.Root, name string, info fs.FileInfo) (*os.Root, error) {
	if !info.IsDir() {
		return nil, errFolderChanged
	}
	sub, err := parent.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	if st, err := sub.Stat("."); err != nil || !os.SameFile(st, info) {
		_ = sub.Close()
		return nil, errFolderChanged
	}
	return sub, nil
}

// readEntries lists at most limit entries of the folder pinned as dir, sorted by name, without reading the rest of it; more
// reports that there are others.
func readEntries(dir *os.Root, limit int) (entries []fs.DirEntry, more bool, err error) {
	f, err := dir.Open(".")
	if err != nil {
		return nil, false, err
	}
	defer f.Close() //nolint:errcheck // read-only
	entries, err = f.ReadDir(limit + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, false, err
	}
	if len(entries) > limit {
		entries, more = entries[:limit], true
	}
	slices.SortFunc(entries, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	return entries, more, nil
}

// folderFacts counts the files of the folder name of out and their bytes by the listing alone, within the bound of entries of an
// archive: nothing is opened and no link is followed. The count ends with ctx. What was not looked at to the end counts as holding
// a file, and the size is then 0: not known.
func folderFacts(ctx context.Context, out *os.Root, name string) (files int, size int64) {
	left, whole := helperArchiveEntries, true
	var walk func(parent *os.Root, name string)
	walk = func(parent *os.Root, name string) {
		var dir *os.Root
		info, err := parent.Lstat(name)
		if err == nil && ctx.Err() == nil {
			dir, err = openListedRoot(parent, name, info)
		}
		if err != nil || dir == nil {
			whole = false
			return
		}
		defer dir.Close() //nolint:errcheck // read-only
		entries, more, err := readEntries(dir, left)
		if err != nil || more {
			whole = false
		}
		left -= len(entries)
		for _, e := range entries {
			if ctx.Err() != nil {
				whole = false
				return
			}
			switch {
			case e.IsDir():
				walk(dir, e.Name())
			case e.Type().IsRegular():
				files++
				if info, err := dir.Lstat(e.Name()); err == nil {
					size += info.Size()
				}
			}
		}
	}
	walk(out, name)
	if !whole {
		return max(files, 1), 0
	}
	return files, size
}

// folderPacker writes the files of one subfolder of out into its archive.
type folderPacker struct {
	protected VariableProtection
	ctx       context.Context
	archive   *zip.Writer
	// prefix is the name of the packed folder, which starts every path of the archive.
	prefix     string
	skillFiles map[string]bool
	packed     *packedFolder
	entries    int
}

// tree adds the files of the folder pinned as dir, which lies at inside of the packed folder.
func (p *folderPacker) tree(dir *os.Root, inside string) error {
	entries, more, err := readEntries(dir, helperArchiveEntries-p.entries)
	if err != nil {
		return err
	}
	if more {
		return errors.New("the folder has too many entries")
	}
	p.entries += len(entries)
	for _, e := range entries {
		if err := p.ctx.Err(); err != nil {
			return err
		}
		at := path.Join(inside, e.Name())
		full := path.Join(p.prefix, at)
		skip := func(reason string) { p.packed.skipped = append(p.packed.skipped, at+" ("+reason+")") }
		switch {
		case p.protected != nil && p.protected.Contains([]byte(full)):
			p.packed.skipped = append(p.packed.skipped, protectedFileNote)
			continue
		case secretFileName(e.Name()):
			skip("a name that marks a secret")
			continue
		case e.IsDir() && e.Name() == ".git":
			skip("a version control folder")
			continue
		case e.Type()&fs.ModeSymlink != 0:
			skip("a link")
			continue
		case !e.IsDir() && !e.Type().IsRegular():
			skip("not a plain file")
			continue
		case !fs.ValidPath(full) || !safeArchiveName(full):
			// The owner's own file: the whole folder stays on the computer rather than losing it from the archive.
			return errors.New("an archive cannot hold a name of the folder safely")
		}
		info, err := dir.Lstat(e.Name())
		if err != nil {
			skip(changedEntry)
			continue
		}
		if e.IsDir() {
			sub, err := openListedRoot(dir, e.Name(), info)
			if err != nil {
				skip(changedEntry)
				continue
			}
			err = p.tree(sub, at)
			_ = sub.Close()
			if err != nil {
				return err
			}
			continue
		}
		if !info.Mode().IsRegular() {
			skip(changedEntry)
			continue
		}
		if p.packed.total += info.Size(); p.packed.total > helperArchiveBytes {
			return errors.New("the folder is too large")
		}
		reason, err := p.file(dir, e.Name(), info, full)
		if err != nil {
			return err
		}
		if reason != "" {
			skip(reason)
		}
	}
	return nil
}

// changedEntry is why an entry that is no longer the listed one is left out.
const changedEntry = "it changed while the folder was read"

// file adds the file name of dir, listed as info, to the archive at full. It is first read in full and checked: its size is exactly
// the listed one and it is no copy of a skill file; what then goes into the archive has to be those same bytes. skipped says why a
// file was left out.
func (p *folderPacker) file(dir *os.Root, name string, info fs.FileInfo, full string) (skipped string, err error) {
	f, err := openSame(dir, name, info)
	if err != nil {
		return changedEntry, nil //nolint:nilerr // a file that is not the listed one is left out and named
	}
	defer f.Close() //nolint:errcheck // read-only
	sum := sha256.New()
	reader := contextReader{p.ctx, io.LimitReader(f, info.Size()+1)}
	// The second pass is checked against the digest of the bytes we scanned.
	var n int64
	if p.protected != nil && p.protected.Active() {
		if p.protected.Unsafe(io.TeeReader(reader, sum)) {
			return protectedFileNote, nil
		}
		n, err = f.Seek(0, io.SeekCurrent)
	} else {
		n, err = io.Copy(sum, reader)
	}
	if err != nil {
		return "", err
	}
	if n != info.Size() {
		return changedEntry, nil
	}
	if p.skillFiles[hex.EncodeToString(sum.Sum(nil))] {
		return "a copy of a skill file of this computer", nil
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	w, err := p.archive.CreateHeader(&zip.FileHeader{Name: full, Method: zip.Deflate, Modified: info.ModTime()})
	if err != nil {
		return "", err
	}
	again := sha256.New()
	n, err = io.Copy(w, io.TeeReader(contextReader{p.ctx, io.LimitReader(f, info.Size()+1)}, again))
	if err != nil {
		return "", err
	}
	if n != info.Size() || !bytes.Equal(again.Sum(nil), sum.Sum(nil)) {
		return "", errors.New("a file changed while it was packed")
	}
	p.packed.count++
	return "", nil
}

// contextReader ends a copy when ctx ends.
type contextReader struct {
	ctx context.Context
	r   io.Reader
}

// Read reads from the wrapped reader unless ctx ended.
func (c contextReader) Read(b []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(b)
}

// safeArchiveName reports whether one path element can go into an archive: no backslash, which another system reads as a
// separator, no control or format character, valid text.
func safeArchiveName(name string) bool {
	return utf8.ValidString(name) && !strings.Contains(name, `\`) &&
		strings.IndexFunc(name, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) < 0
}
