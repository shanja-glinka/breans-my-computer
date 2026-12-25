package hostworker

import (
	"archive/zip"
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
)

// D-221 item 5: all the work with the files shares one time budget. Once it is over, the large subfolders that are left are not
// packed or sent: each stays in out, is named with its place, and the result goes.
func TestTheTimeForFilesBoundsEverySubfolder(t *testing.T) {
	for name, endAfterFirst := range map[string]bool{"already over": false, "over while sending": true} {
		t.Run(name, func(t *testing.T) {
			w, folder, out, write := helperFilesFixture(t)
			big := bytes.Repeat([]byte{7}, 64<<10)
			for _, sub := range []string{"a", "b", "c"} {
				write(sub+"/data.bin", big)
			}
			ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
			defer cancel()
			sent := 0
			run := helperRun{Files: 4, FileBytes: 16, StreamBytes: loopv1.HelperStreamFileMaxBytes}
			left := []string{"a", "b", "c"}
			if endAfterFirst {
				var end context.CancelFunc
				ctx, end = context.WithCancel(t.Context())
				defer end()
				run.send = func(int, string, *os.File, int64, string) error { sent++; end(); return nil }
				left = left[1:]
			}
			files, notes, keep := w.collectHelperFiles(ctx, "attempt-1", folder, run)
			if !keep || len(files) != 3 || endAfterFirst && (sent != 1 || files[0].Stream != 1) {
				t.Fatalf("files %+v keep=%v sent=%d", files, keep, sent)
			}
			for i, sub := range left {
				f := files[len(files)-len(left)+i]
				// Nothing is walked once the time is over, so the size is not known.
				if f.KeptAt != filepath.Join(out, sub) || f.Size != 1 || len(f.Data) != 0 {
					t.Fatalf("the folder that was left: %+v", f)
				}
				if _, err := os.Stat(filepath.Join(out, sub, "data.bin")); err != nil {
					t.Fatal(err)
				}
				if _, err := os.Stat(filepath.Join(w.cfg.StateRoot, helperKeptDir, "attempt-1", sub+".zip")); !os.IsNotExist(err) {
					t.Fatalf("a folder was packed after the time was over: %v", err)
				}
			}
			if !endAfterFirst && !strings.Contains(strings.Join(notes, "\n"), "ran out") {
				t.Fatalf("the reason is not said: %v", notes)
			}
		})
	}
}

// The sum of what stays names no size once one of them was not counted.
func TestASumWithAnUncountedFolderIsNotKnown(t *testing.T) {
	var left keptTotal
	left.add(20 << 10)
	if left.total() != 20<<10 {
		t.Fatalf("a counted sum: %d", left.total())
	}
	left.add(0)
	if left.total() != helperSizeUnknown || left.count != 2 {
		t.Fatalf("a sum that is not whole: %+v", left)
	}
}

// The budget leaves the result its time, and never more than the cap.
func TestHelperFilesDeadlineLeavesTimeForTheResult(t *testing.T) {
	now := time.Now()
	for left, want := range map[time.Duration]time.Duration{
		time.Hour: helperFilesAtMost, 2 * time.Minute: 90 * time.Second, 30 * time.Second: 20 * time.Second, -time.Second: -time.Second,
	} {
		if got := helperFilesDeadline(now, now.Add(left)).Sub(now); got != want {
			t.Errorf("%v left: %v, want %v", left, got, want)
		}
	}
	if got := helperFilesDeadline(now, time.Time{}).Sub(now); got != helperFilesWithin {
		t.Errorf("a turn without a limit: %v", got)
	}
}

type beatLink struct {
	ports.HostLink
	beats atomic.Int32
}

func (l *beatLink) Heartbeat(context.Context, string, int64) (bool, error) {
	l.beats.Add(1)
	return false, nil
}

// D-221 item 5: the lease of the turn is renewed from the start of the work with the files, not from its first upload.
func TestTheLeaseIsRenewedWhileFilesAreOnlyPrepared(t *testing.T) {
	w, _, _, _ := helperFilesFixture(t)
	link := &beatLink{}
	w.link = link
	_, send, done := w.helperFileWork(t.Context(), ports.Envelope{AttemptID: "a", Fence: 1, LeaseTTL: 600 * time.Millisecond}, time.Time{}, true)
	defer done()
	for deadline := time.Now().Add(5 * time.Second); link.beats.Load() == 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the lease was not renewed")
		}
	}
	if send != nil {
		t.Fatal("a computer without a file client streams")
	}
}

// A file that grew after it was listed is not packed: two reads of its old length would agree on the same beginning of it.
func TestAFileThatGrewIsNotPacked(t *testing.T) {
	dir := t.TempDir()
	at := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(at, []byte("skill"), 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close() //nolint:errcheck // test
	listed, err := root.Lstat("a.txt")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(at, []byte("skill and the rest of it"), 0o600); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	p := &folderPacker{ctx: t.Context(), archive: zip.NewWriter(&buf), packed: &packedFolder{}}
	skipped, err := p.file(root, "a.txt", listed, "site/a.txt")
	if err != nil || skipped == "" || p.packed.count != 0 {
		t.Fatalf("packed: %q %v %d", skipped, err, p.packed.count)
	}
	if err := p.archive.Close(); err != nil {
		t.Fatal(err)
	}
	if z, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len())); err != nil || len(z.File) != 0 {
		t.Fatalf("the archive: %v %v", z, err)
	}
}

// D-221 item 5: a folder swapped after it was listed is not opened, and a folder an archive cannot hold safely, or one a server
// that takes no archives would refuse, stays on the computer and is named.
func TestAFolderThatCannotBePackedSafelyStays(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close() //nolint:errcheck // test
	if err := root.Mkdir("site", 0o700); err != nil {
		t.Fatal(err)
	}
	listed, err := root.Lstat("site")
	if err != nil {
		t.Fatal(err)
	}
	if err := root.Rename("site", "was"); err != nil {
		t.Fatal(err)
	}
	if err := root.Mkdir("site", 0o700); err != nil {
		t.Fatal(err)
	}
	if sub, err := openListedRoot(root, "site", listed); err == nil {
		_ = sub.Close()
		t.Fatal("another folder was opened as the listed one")
	}
	for name, c := range map[string]struct {
		folder string
		stream int64
	}{
		"a backslash":   {`si\te`, loopv1.HelperStreamFileMaxBytes},
		"an old server": {"site", 0},
	} {
		t.Run(name, func(t *testing.T) {
			w, folder, out, write := helperFilesFixture(t)
			write(c.folder+"/index.html", []byte("<p>x</p>"))
			files, _, keep := w.collectHelperFiles(t.Context(), "attempt-1", folder, helperRun{Files: 4, FileBytes: loopv1.HelperFileMaxBytes, StreamBytes: c.stream})
			if !keep || len(files) != 1 || files[0].Name != c.folder || files[0].KeptAt != filepath.Join(out, c.folder) || len(files[0].Data) != 0 || files[0].Size != 8 {
				t.Fatalf("files %+v keep=%v", files, keep)
			}
		})
	}
}

// D-221 item 5: out is looked at entry by entry only up to its bound; what is past it stays and is counted.
func TestEntriesPastTheBoundStayAndAreCounted(t *testing.T) {
	w, folder, out, write := helperFilesFixture(t)
	for i := range helperOutEntries + 3 {
		write("f"+strconv.Itoa(i), []byte("x"))
	}
	files, _, keep := w.collectHelperFiles(t.Context(), "attempt-1", folder, helperRun{Files: 4, FileBytes: loopv1.HelperFileMaxBytes})
	last := files[len(files)-1]
	if !keep || len(files) > helperFilesReported || last.KeptAt != out || last.Count != 3 {
		t.Fatalf("keep=%v files=%d last=%+v", keep, len(files), last)
	}
}

// D-221 item 5: a helper folder that stayed after its run lives as long as a kept copy, alone, and the same sweep removes it.
func TestAKeptHelperFolderGoesWithTheKeptCopies(t *testing.T) {
	w, _, _, _ := helperFilesFixture(t)
	root := filepath.Join(w.cfg.StateRoot, "sessions", "attempt-1")
	left := filepath.Join(root, helperFilesDir, loopv1.HelperFilesFolder, "a.txt")
	for _, p := range []string{left, filepath.Join(root, "home", "h"), filepath.Join(root, "work", "w")} {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	w.markHelperFolder(filepath.Join(root, helperFilesDir))
	trimToHelperFolder(root)
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 1 {
		t.Fatalf("the run keeps: %v %v", entries, err)
	}
	w.sweepKeptHelperFiles()
	if _, err := os.Stat(left); err != nil {
		t.Fatalf("a young folder was removed: %v", err)
	}
	w.cfg.Now = func() time.Time { return time.Now().Add(helperKeptFor + time.Hour) }
	w.sweepKeptHelperFiles()
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("the folder stays past its time: %v", err)
	}
}
