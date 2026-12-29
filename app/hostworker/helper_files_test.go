package hostworker

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
)

func helperFilesFixture(t *testing.T) (w *Worker, folder, out string, write func(string, []byte)) {
	t.Helper()
	root := t.TempDir()
	folder = filepath.Join(root, "files")
	out = filepath.Join(folder, loopv1.HelperFilesFolder)
	if err := os.MkdirAll(out, 0o700); err != nil {
		t.Fatal(err)
	}
	w = &Worker{cfg: Config{StateRoot: filepath.Join(root, "state"), Now: time.Now}, log: slog.New(slog.DiscardHandler)}
	return w, folder, out, func(name string, data []byte) {
		p := filepath.Join(out, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// D-221 item 5: a subfolder of out goes as one archive; a secret, a link and a copy of a skill file never go into it, and each is
// named.
func TestASubfolderGoesAsAnArchiveWithoutWhatNeverLeaves(t *testing.T) {
	w, folder, out, write := helperFilesFixture(t)
	skill := []byte("the owner's private recipe")
	write("site/index.html", []byte("<p>hello</p>"))
	write("site/css/a.css", []byte("p{}"))
	write("site/.env", []byte("KEY=1"))
	write("site/keys/id_rsa", []byte("private"))
	write("site/.ssh/config", []byte("Host x"))
	write("site/copy.md", skill)
	outside := filepath.Join(filepath.Dir(folder), "outside.txt")
	if err := os.WriteFile(outside, []byte("not the helper's"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(out, "site", "link.txt")); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(skill)
	files, notes, keep := w.collectHelperFiles(t.Context(), "attempt-1", folder, helperRun{
		SkillFiles: []string{hex.EncodeToString(sum[:])}, Files: 4, FileBytes: loopv1.HelperFileMaxBytes,
		StreamBytes: loopv1.HelperStreamFileMaxBytes,
	})
	if keep || len(files) != 1 || files[0].Name != "site.zip" || len(files[0].Data) == 0 {
		t.Fatalf("files %+v keep=%v", files, keep)
	}
	archive, err := zip.OpenReader(files[0].CopyAt)
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close() //nolint:errcheck // read-only
	var names []string
	for _, f := range archive.File {
		names = append(names, f.Name)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"site/css/a.css", "site/index.html"}) {
		t.Fatalf("archive holds %v", names)
	}
	note := strings.Join(notes, "\n")
	for _, skipped := range []string{".env", "keys/id_rsa", ".ssh", "link.txt", "copy.md"} {
		if !strings.Contains(note, skipped) {
			t.Errorf("%s is not named: %s", skipped, note)
		}
	}
	if strings.Contains(note, folder) || strings.Contains(note, w.cfg.StateRoot) {
		t.Fatalf("a note names a place on the computer: %s", note)
	}
}

// D-221 item 5: a file past the inline bound is streamed with its facts; one Core did not take stays in the kept folder.
func TestALargeFileIsStreamedOrKept(t *testing.T) {
	big := make([]byte, loopv1.HelperFileMaxBytes+1)
	sum := sha256.Sum256(big)
	for name, refuse := range map[string]error{"taken": nil, "refused": errors.New("core is away")} {
		t.Run(name, func(t *testing.T) {
			w, folder, _, write := helperFilesFixture(t)
			write("big.bin", big)
			var sent []byte
			run := helperRun{
				Files: 4, FileBytes: loopv1.HelperFileMaxBytes, StreamBytes: loopv1.HelperStreamFileMaxBytes,
				send: func(_ int, _ string, body *os.File, _ int64, _ string) error {
					sent, _ = io.ReadAll(body)
					return refuse
				},
			}
			files, _, keep := w.collectHelperFiles(t.Context(), "attempt-1", folder, run)
			if keep || len(files) != 1 || len(files[0].Data) != 0 || len(sent) != len(big) {
				t.Fatalf("files %+v keep=%v sent=%d", files, keep, len(sent))
			}
			f := files[0]
			at := f.CopyAt
			if refuse != nil {
				at = f.KeptAt
				if f.Stream != 0 || f.SHA256 != "" || f.Attempt != "" {
					t.Fatalf("a refused upload is named as stored: %+v", f)
				}
			} else if f.Stream != 1 || f.Attempt != "attempt-1" || f.SHA256 != hex.EncodeToString(sum[:]) || f.KeptAt != "" {
				t.Fatalf("streamed record %+v", f)
			}
			if got, err := os.ReadFile(at); err != nil || len(got) != len(big) {
				t.Fatalf("the copy: %v %d", err, len(got))
			}
		})
	}
}

// D-221 item 5: a file whose copy could not be written stays where the helper left it, and so does the folder.
func TestAFileWithoutACopyStaysInTheFolder(t *testing.T) {
	w, folder, out, write := helperFilesFixture(t)
	write("a.txt", []byte("result"))
	kept := filepath.Join(w.cfg.StateRoot, helperKeptDir)
	if err := os.MkdirAll(kept, 0o700); err != nil {
		t.Fatal(err)
	}
	// The place of the copies of the run is taken by a file, so no copy can be written.
	if err := os.WriteFile(filepath.Join(kept, "attempt-1"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	files, _, keep := w.collectHelperFiles(t.Context(), "attempt-1", folder, helperRun{Files: 4, FileBytes: loopv1.HelperFileMaxBytes})
	if !keep || len(files) != 1 || files[0].CopyAt != filepath.Join(out, "a.txt") {
		t.Fatalf("files %+v keep=%v", files, keep)
	}
}

// D-221 item 5: past the bound of the copies the oldest go first, and none younger than a day.
func TestKeptCopiesAreTrimmedOldestFirst(t *testing.T) {
	root := t.TempDir()
	now := time.Now()
	for name, age := range map[string]time.Duration{"a/old": 72 * time.Hour, "b/older-than-a-day": 30 * time.Hour, "c/new": time.Hour} {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, make([]byte, 10), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, now.Add(-age), now.Add(-age)); err != nil {
			t.Fatal(err)
		}
	}
	trimKeptFiles(root, now, 25)
	if _, err := os.Stat(filepath.Join(root, "a")); !os.IsNotExist(err) {
		t.Fatalf("the oldest stays: %v", err)
	}
	trimKeptFiles(root, now, 0)
	if _, err := os.Stat(filepath.Join(root, "b", "older-than-a-day")); !os.IsNotExist(err) {
		t.Fatalf("a copy older than a day stays over the bound: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "c", "new")); err != nil {
		t.Fatalf("a young copy was removed: %v", err)
	}
}

// ProtectedPatterns supplies exact byte patterns for delivery tests.
type ProtectedPatterns []string

func (p ProtectedPatterns) Active() bool { return len(p) > 0 }

func (p ProtectedPatterns) Contains(data []byte) bool {
	return slices.ContainsFunc(p, func(pattern string) bool { return strings.Contains(string(data), pattern) })
}

func (p ProtectedPatterns) Unsafe(r io.Reader) bool {
	data, err := io.ReadAll(r)
	return err != nil || p.Contains(data)
}

func TestComputerVariableStaysOutOfHelperFiles(t *testing.T) {
	w, folder, _, write := helperFilesFixture(t)
	w.Protected = ProtectedPatterns{"fixture-sample", "Zml4dHVyZS1zYW1wbGU="}
	write("one.txt", []byte("fixture-sample"))
	write("report/two.txt", []byte("Zml4dHVyZS1zYW1wbGU="))
	write("ok.txt", []byte("public"))
	files, notes, _ := w.collectHelperFiles(t.Context(), "attempt-1", folder, helperRun{Files: 4, FileBytes: loopv1.HelperFileMaxBytes, StreamBytes: loopv1.HelperStreamFileMaxBytes})
	if len(files) != 1 || files[0].Name != "ok.txt" || !strings.Contains(strings.Join(notes, " "), "protected computer variable") {
		t.Fatal("unexpected data reached helper results")
	}
}
