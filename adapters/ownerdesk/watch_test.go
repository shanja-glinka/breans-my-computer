package ownerdesk

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The owner is told how many files came to a folder they allowed and asked to watch, once, and no name of a file is kept or sent.
func TestWatchedFolderTellsOnlyHowManyFilesCame(t *testing.T) {
	t.Parallel()
	desk, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(dir, "Договоры")
	if err := os.Mkdir(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	put := func(name string) {
		path := filepath.Join(folder, name)
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, now.Add(-time.Hour), now.Add(-time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	put("старый.pdf")
	if _, err := desk.Watch(t.Context(), "Договоры", true, now); !errors.Is(err, ErrUnknown) {
		t.Fatalf("a folder that was not allowed is watched: %v", err)
	}
	allowed, err := desk.Allow(t.Context(), folder, now)
	if err != nil {
		t.Fatal(err)
	}
	if found, _, err := desk.NewFiles(t.Context(), now); err != nil || len(found) != 0 {
		t.Fatalf("an allowed folder nobody asked to watch was read: %+v %v", found, err)
	}
	if _, err := desk.Watch(t.Context(), allowed.Name, true, now); err != nil {
		t.Fatal(err)
	}
	put("аренда.pdf")
	put("поставка.docx")
	put("скачивается.pdf.crdownload")
	put(".скрытый")
	first, _, err := desk.NewFiles(t.Context(), now)
	if err != nil || len(first) != 1 || first[0].Count != 2 || first[0].Folder != "Договоры" {
		t.Fatalf("new files: %+v %v", first, err)
	}
	again, told, err := desk.NewFiles(t.Context(), now)
	if err != nil || len(again) != 1 || again[0].Number != first[0].Number {
		t.Fatalf("a batch that was not delivered changed its number: %+v %v", again, err)
	}
	if err := told(t.Context()); err != nil {
		t.Fatal(err)
	}
	if found, _, err := desk.NewFiles(t.Context(), now); err != nil || len(found) != 0 {
		t.Fatalf("the same files were told twice: %+v %v", found, err)
	}
	kept, err := os.ReadFile(filepath.Join(desk.dir, watchFile))
	if err != nil || strings.Contains(string(kept), "аренда") {
		t.Fatalf("names of files are kept: %s %v", kept, err)
	}
	put("новый.pdf")
	if next, _, err := desk.NewFiles(t.Context(), now); err != nil || len(next) != 1 || next[0].Number == first[0].Number {
		t.Fatalf("the next batch: %+v %v", next, err)
	}
	if err := desk.Forget(t.Context(), allowed.Name); err != nil {
		t.Fatal(err)
	}
	if found, _, err := desk.NewFiles(t.Context(), now); err != nil || len(found) != 0 {
		t.Fatalf("a folder that is no longer allowed is still watched: %+v %v", found, err)
	}
}
