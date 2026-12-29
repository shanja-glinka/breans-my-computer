package hostworker

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workfilesv1"
)

// helperOutEntries bounds how many entries of out are handled one by one; the ones past it are only counted and stay there.
const helperOutEntries = 1000

const protectedFileNote = "A file was withheld because it may contain a protected computer variable."

// helperCollector turns the entries of the out folder of one helper into the file records of its result.
type helperCollector struct {
	// ctx ends with the time all the work with these files shares ([helperFilesDeadline]).
	ctx     context.Context
	w       *Worker
	attempt string
	run     helperRun
	out     *os.Root
	// outPath is the out folder, keepDir the folder of the kept files of this run under the state directory.
	outPath, keepDir string
	skillFiles       map[string]bool
	// sentBefore are the digests of the files of the job that are in the chat already, unchanged the names of those found again.
	sentBefore map[string]bool
	unchanged  []string

	files []helperFile
	notes []string
	// keep is true when something had to stay in out.
	keep bool
	// sent counts the files that take a place in the chat, streamed the uploads that were tried.
	sent, streamed int
}

// collectHelperFiles reads the out folder of a helper through a root pinned at its folder: out must be a real folder of it, and each
// file is read as the regular file it was listed as, never through a link. A file named as a secret is not opened at all, and a file
// whose bytes are those of a copied skill file is not sent; notes say why. A subfolder goes as one archive with its name. run gives
// the limits of what is sent: a run without a record sends nothing and keeps every file. Once ctx ends nothing more is copied,
// packed or sent: what is left stays in out and is named there. keep is true when something had to stay in out.
func (w *Worker) collectHelperFiles(ctx context.Context, attemptID, folder string, run helperRun) (files []helperFile, notes []string, keep bool) {
	root, err := os.OpenRoot(folder)
	if err != nil {
		return nil, nil, false
	}
	defer root.Close() //nolint:errcheck // read-only
	st, err := root.Lstat(loopv1.HelperFilesFolder)
	if err != nil {
		return nil, nil, false
	}
	out, err := openListedRoot(root, loopv1.HelperFilesFolder, st)
	if err != nil {
		return nil, nil, false
	}
	defer out.Close() //nolint:errcheck // closed after the files it opened
	dir, err := out.Open(".")
	if err != nil {
		return nil, nil, false
	}
	defer dir.Close() //nolint:errcheck // read-only
	entries, err := dir.ReadDir(helperOutEntries)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, nil, false
	}
	slices.SortFunc(entries, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	c := &helperCollector{
		ctx: ctx, w: w, attempt: attemptID, run: run, out: out,
		outPath:    filepath.Join(folder, loopv1.HelperFilesFolder),
		keepDir:    filepath.Join(w.cfg.StateRoot, helperKeptDir, filepath.Base(attemptID)),
		skillFiles: make(map[string]bool, len(run.SkillFiles)),
	}
	for _, sum := range run.SkillFiles {
		c.skillFiles[sum] = true
	}
	folderStays := "the folder is removed after the run"
	if run.Job {
		folderStays = "the folder stays on the computer with the job"
		c.sentBefore = make(map[string]bool, len(run.Sent))
		for _, sum := range run.Sent {
			c.sentBefore[sum] = true
		}
	}
	taken := make(map[string]bool, len(entries))
	for _, e := range entries {
		taken[e.Name()] = true
	}
	var kept, left keptTotal
	for _, e := range entries {
		switch {
		case w.Protected != nil && w.Protected.Contains([]byte(e.Name())):
			c.notes = append(c.notes, protectedFileNote)
			continue
		case e.IsDir():
			if reason := skippedFolder(e.Name()); reason != "" {
				c.notes = append(c.notes, "The folder «"+e.Name()+"» was not sent or kept: "+reason+".")
				continue
			}
		case !e.Type().IsRegular():
			continue
		case secretFileName(e.Name()):
			// Decided by the name alone, before the file is opened (IMPL-085 review F01).
			c.notes = append(c.notes, "The file «"+e.Name()+"» was not sent or kept: its name marks a secret (a key, a token, a password), which never leaves the helper's folder; "+folderStays+".")
			continue
		}
		rest := len(c.files) >= helperFilesReported-2 && len(entries) > helperFilesReported
		if e.IsDir() {
			c.folder(e.Name(), archiveName(e.Name(), taken), rest, &kept, &left)
			continue
		}
		info, err := out.Lstat(e.Name())
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			continue
		}
		if len(c.sentBefore) > 0 {
			if sum, err := fileDigest(ctx, out, e.Name(), info); err == nil && c.sentBefore[sum] {
				c.unchanged = append(c.unchanged, e.Name())
				continue
			}
		}
		switch {
		case ctx.Err() != nil:
			c.leave(e.Name(), info.Size(), rest, &left)
		case !rest:
			c.file(e.Name(), info)
		default:
			if _, err := c.keepFile(e.Name(), info); err != nil {
				left.add(info.Size())
				c.keep = true
				continue
			}
			kept.add(info.Size())
		}
	}
	// What is past the bound of entries is counted a batch at a time and left where it is.
	for {
		more, err := dir.ReadDir(256)
		for _, e := range more {
			var size int64
			if info, err := out.Lstat(e.Name()); err == nil && info.Mode().IsRegular() {
				size = info.Size()
			}
			left.add(size)
			c.keep = true
		}
		if err != nil || ctx.Err() != nil {
			break
		}
	}
	if kept.count > 0 {
		c.files = append(c.files, helperFile{Name: "files", Size: kept.total(), KeptAt: c.keepDir, Count: kept.count})
	}
	if left.count > 0 {
		c.files = append(c.files, helperFile{Name: "files", Size: left.total(), KeptAt: c.outPath, Count: left.count})
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) && slices.ContainsFunc(c.files, func(f helperFile) bool { return f.KeptAt != "" }) {
		c.notes = append(c.notes, "The time of the turn ran out before every file could be handled: what was not sent stays on the computer.")
	}
	if len(c.files) == 0 && len(c.unchanged) > 0 {
		c.notes = append(c.notes, "Not sent again, because nothing changed in it since it came to this chat: "+boundedList(c.unchanged)+".")
	}
	return c.files, c.notes, c.keep
}

// keepFile puts the file under the kept folder of the run. A job goes on in its folder, so its file is copied; any other one is moved.
func (c *helperCollector) keepFile(name string, info fs.FileInfo) (string, error) {
	if c.run.Job {
		at, _, err := copyHelperToKept(c.ctx, c.out, name, info, c.keepDir)
		return at, err
	}
	return keepHelperFile(c.ctx, c.out, name, info, c.keepDir)
}

// leave records the entry name of out, of size bytes or 0 for a size that is not known, as staying where the helper left it.
func (c *helperCollector) leave(name string, size int64, rest bool, left *keptTotal) {
	c.keep = true
	if rest {
		left.add(size)
		return
	}
	c.files = append(c.files, helperFile{Name: name, Size: max(size, helperSizeUnknown), KeptAt: filepath.Join(c.outPath, name)})
}

// helperSizeUnknown is the size of what stays when it was not counted: the server takes no record of a kept file without a size and
// names no size for this one.
const helperSizeUnknown = 1

// keptTotal counts the files past [helperFilesReported] that are named by their folder alone.
type keptTotal struct {
	size  int64
	count int
	// partial is true when the size of one of them is not known, so the sum is not either.
	partial bool
}

func (k *keptTotal) add(size int64) {
	k.size, k.count, k.partial = k.size+size, k.count+1, k.partial || size == 0
}

// total is the size of all of them for the record of the result.
func (k *keptTotal) total() int64 {
	if k.partial {
		return helperSizeUnknown
	}
	return max(k.size, helperSizeUnknown)
}

// fits reports whether a file of size may go inside the result, or be streamed to Core.
func (c *helperCollector) fits(size int64) (inline, stream bool) {
	if c.sent >= c.run.Files {
		return false, false
	}
	inline = size <= int64(c.run.FileBytes)
	stream = !inline && c.run.send != nil && size <= c.run.StreamBytes && c.streamed < workfilesv1.MaxHelperUploads
	return inline, stream
}

// copyOrStay is the place of the copy of the bytes of a file that goes inside the result. When no copy could be written the file
// itself stays where the helper left it, so the folder stays too.
func (c *helperCollector) copyOrStay(name string, data []byte) string {
	if at := copyHelperFile(c.keepDir, name, data); at != "" {
		return at
	}
	c.keep = true
	return filepath.Join(c.outPath, name)
}

// file records one regular file of the out folder.
func (c *helperCollector) file(name string, info fs.FileInfo) {
	inline, stream := c.fits(info.Size())
	if inline {
		if data, err := readSame(c.out, name, info); err == nil {
			if c.w.Protected != nil && c.w.Protected.Contains(data) {
				c.notes = append(c.notes, protectedFileNote)
				return
			}
			if c.skillFiles[digestHex(data)] {
				c.notes = append(c.notes, skillCopyNote(name))
				return
			}
			c.files = append(c.files, helperFile{Name: name, Data: data, CopyAt: c.copyOrStay(name, data)})
			c.sent++
			return
		}
	}
	if stream {
		// The upload reads the verified copy, which also stays for the owner.
		at, sum, err := copyHelperToKept(c.ctx, c.out, name, info, c.keepDir)
		if err != nil {
			c.keep = true
			c.files = append(c.files, helperFile{Name: name, Size: info.Size(), KeptAt: filepath.Join(c.outPath, name)})
			return
		}
		if c.skillFiles[hex.EncodeToString(sum)] {
			_ = os.Remove(at)
			c.notes = append(c.notes, skillCopyNote(name))
			return
		}
		c.stream(name, at, info.Size(), hex.EncodeToString(sum))
		return
	}
	kept, err := c.keepFile(name, info)
	if err != nil {
		// Not kept: the file stays where the helper left it, and so does the folder.
		kept, c.keep = filepath.Join(c.outPath, name), true
	}
	c.files = append(c.files, helperFile{Name: name, Size: info.Size(), KeptAt: kept})
}

// stream sends the kept copy at of the file name to Core; a file Core did not take is named where its copy stays.
func (c *helperCollector) stream(name, at string, size int64, sha string) {
	ordinal := c.streamed
	c.streamed++
	f, err := os.Open(at) //nolint:gosec // the copy this run wrote under the state directory
	if err == nil {
		if c.w.Protected != nil && c.w.Protected.Unsafe(contextReader{c.ctx, f}) {
			_ = f.Close()
			c.notes = append(c.notes, protectedFileNote)
			return
		}
		if _, err = f.Seek(0, io.SeekStart); err == nil {
			err = c.run.send(ordinal, name, f, size, sha)
		}
		_ = f.Close()
	}
	if err != nil {
		c.w.log.Warn("helper file not streamed; it stays on this computer", slog.String("attempt", c.attempt), slog.Int("ordinal", ordinal), slog.Any("error", withoutPlace(err)))
		c.files = append(c.files, helperFile{Name: name, Size: size, KeptAt: at})
		return
	}
	c.files = append(c.files, helperFile{Name: name, Size: size, CopyAt: at, SHA256: sha, Attempt: c.attempt, Stream: ordinal + 1})
	c.sent++
}

// folder packs the subfolder name of the out folder into the archive zipName under the kept folder and records it as one file; rest
// counts it among the files named by their folder alone. A folder is left in out, and named there, when the time for the files is
// over, when the server takes no streamed files (an older one refuses an archive inside the result) and when an archive cannot
// hold its name safely.
func (c *helperCollector) folder(name, zipName string, rest bool, kept, left *keptTotal) {
	stay := c.ctx.Err() != nil || c.run.StreamBytes == 0
	if !safeArchiveName(name) {
		c.notes = append(c.notes, "The folder «"+name+"» was not sent: an archive cannot hold its name safely; it stays on the computer.")
		stay = true
	}
	if stay {
		if files, size := folderFacts(c.ctx, c.out, name); files > 0 {
			c.leave(name, size, rest, left)
		}
		return
	}
	packed, err := packHelperFolder(c.ctx, c.out, name, c.keepDir, zipName, c.skillFiles, c.w.Protected)
	if len(packed.skipped) > 0 {
		c.notes = append(c.notes, "From the folder «"+name+"» these were left out of the archive: "+boundedList(packed.skipped)+".")
	}
	if err != nil {
		c.w.log.Warn("helper folder not packed; it stays on this computer", slog.String("attempt", c.attempt), slog.Any("error", withoutPlace(err)))
		if c.ctx.Err() == nil {
			c.notes = append(c.notes, "The folder «"+name+"» could not be packed into an archive (too large, a name an archive cannot hold, or the computer could not write it); it stays on the computer.")
		}
		_, size := folderFacts(c.ctx, c.out, name)
		c.leave(name, size, rest, left)
		return
	}
	if packed.count == 0 {
		return
	}
	if c.sentBefore[packed.sha] {
		_ = os.Remove(packed.path)
		c.unchanged = append(c.unchanged, name)
		return
	}
	if rest {
		kept.add(packed.size)
		return
	}
	inline, stream := c.fits(packed.size)
	switch {
	case inline:
		if data, err := os.ReadFile(packed.path); err == nil {
			c.files = append(c.files, helperFile{Name: zipName, Data: data, CopyAt: packed.path})
			c.sent++
			return
		}
	case stream:
		c.stream(zipName, packed.path, packed.size, packed.sha)
		return
	}
	c.files = append(c.files, helperFile{Name: zipName, Size: packed.size, KeptAt: packed.path})
}

// withoutPlace is err for the log of the program: an error of the file system names its cause and not the place on the computer.
func withoutPlace(err error) error {
	if pe, ok := errors.AsType[*fs.PathError](err); ok {
		return fmt.Errorf("%s: %w", pe.Op, pe.Err)
	}
	return err
}

// skillCopyNote says why a copy of a file of a skill is not sent: the bytes of a skill of this computer never leave it (IMPL-085
// review F05).
func skillCopyNote(name string) string {
	return "The file «" + name + "» was not sent: it is a copy of a file of a skill of the owner's computer, and those files stay on the computer."
}

// skippedFolder says why a subfolder of out is not packed at all, "" when it is.
func skippedFolder(name string) string {
	switch {
	case secretFileName(name):
		return "its name marks a secret (a key, a token, a password), which never leaves the helper's folder"
	case strings.HasPrefix(name, "."):
		return "it is a hidden folder"
	}
	return ""
}

// archiveName is the name of the archive of the folder name that no entry of out has, within the bound of a file name in the chat.
func archiveName(name string, taken map[string]bool) string {
	if r := []rune(name); len(r) > 100 {
		name = string(r[:100])
	}
	zipName := name + ".zip"
	for i := 2; taken[zipName]; i++ {
		zipName = fmt.Sprintf("%s-%d.zip", name, i)
	}
	taken[zipName] = true
	return zipName
}

// boundedList joins at most twenty entries and says how many more there are.
func boundedList(entries []string) string {
	const shown = 20
	if len(entries) <= shown {
		return strings.Join(entries, ", ")
	}
	return strings.Join(entries[:shown], ", ") + fmt.Sprintf(" and %d more", len(entries)-shown)
}
