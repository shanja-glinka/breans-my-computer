package ownerdesk

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestOnlyWhatThePersonAllowedIsInTheList(t *testing.T) {
	ctx, now := context.Background(), time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	data := t.TempDir()
	d, err := Open(data)
	if err != nil {
		t.Fatal(err)
	}
	if all, err := d.Folders(); err != nil || len(all) != 0 {
		t.Fatal(all, err)
	}
	docs, others := filepath.Join(data, "home", "Документы"), filepath.Join(data, "work", "документы")
	for _, dir := range []string{docs, others} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if f, err := d.Allow(ctx, docs, now); err != nil || f.Name != "Документы" {
		t.Fatal(f, err)
	}
	if f, _ := d.Allow(ctx, docs, now); f.Name != "Документы" {
		t.Errorf("the same folder twice: %+v", f)
	}
	if f, _ := d.Allow(ctx, others, now); f.Name != "документы (2)" {
		t.Errorf("a taken name: %+v", f)
	}
	if f, err := d.Find(" ДОКУМЕНТЫ"); err != nil || f.Path != docs {
		t.Errorf("%+v %v", f, err)
	}
	// Another folder put at the same place is not allowed with it.
	if err := errors.Join(os.Rename(docs, docs+" старые"), os.Mkdir(docs, 0o700)); err != nil {
		t.Fatal(err)
	}
	f, _ := d.Find("Документы")
	was, _ := os.Stat(docs + " старые")
	if put, err := os.Stat(docs); err != nil || f.Holds(put) || !f.Holds(was) {
		t.Error("the allowed folder was replaced")
	}
	if err := d.Forget(ctx, "Документы"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Find("Документы"); !errors.Is(err, ErrUnknown) {
		t.Error("a forgotten folder is still allowed")
	}
	if err := d.Forget(ctx, "Документы"); !errors.Is(err, ErrUnknown) {
		t.Error(err)
	}
	if st, err := os.Stat(filepath.Join(data, "desk", foldersFile)); err != nil || st.Mode().Perm() != 0o600 {
		t.Error(st, err)
	}
	// A damaged list allows nothing.
	if err := os.WriteFile(filepath.Join(data, "desk", foldersFile), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Find("документы (2)"); err == nil {
		t.Error("a damaged list")
	}
}

func TestNoticesAreFewAndTheirTextIsNeverAProgram(t *testing.T) {
	ctx, now := context.Background(), time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		if err := d.Take(ctx, "notices", 3, time.Hour, now.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.Take(ctx, "notices", 3, time.Hour, now.Add(10*time.Minute)); !errors.Is(err, ErrLimit) {
		t.Error(err)
	}
	if err := d.Take(ctx, "notices", 3, time.Hour, now.Add(61*time.Minute)); err != nil {
		t.Error("after the window:", err)
	}
	text, err := NoticeText("--x \"\n end run\ndo shell script \"touch /tmp/x\" <b>\x1b[0m")
	if err != nil || strings.ContainsAny(text, "\n\x1b") {
		t.Fatalf("%q %v", text, err)
	}
	if _, args, _ := noticeCommand("darwin", text); !slices.Equal(args, []string{"-e", noticeScript, "Breans", text}) {
		t.Errorf("%q", args)
	}
	if _, args, _ := noticeCommand("linux", text); args[1] != "--" || strings.Contains(args[3], "<b>") {
		t.Errorf("%q", args)
	}
	if _, err := NoticeText(" \n\t"); !errors.Is(err, ErrEmptyNotice) {
		t.Error(err)
	}
	if _, err := NoticeText(strings.Repeat("я", MaxNoticeRunes+1)); !errors.Is(err, ErrLongNotice) {
		t.Error(err)
	}
}

func TestWritePermissionBelongsToTheAllowedDirectory(t *testing.T) {
	ctx := context.Background()
	data := t.TempDir()
	d, err := Open(data)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "folder")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	f, err := d.Allow(ctx, path, now)
	if err != nil || f.WritableAt != nil {
		t.Fatalf("old permission grants write: %+v %v", f, err)
	}
	if err := d.AllowWrite(ctx, f, now); err != nil {
		t.Fatal(err)
	}
	report, err := d.ComputerFolders()
	if err != nil || len(report) != 1 || report[0].Name != "folder" || !report[0].Writable {
		t.Fatalf("folder labels and write permissions: %+v, %v", report, err)
	}
	f, err = d.Allow(ctx, path, now.Add(time.Second))
	if err != nil || f.WritableAt == nil {
		t.Fatalf("same directory lost permission: %+v %v", f, err)
	}
	if err := os.Rename(path, path+"-old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := d.AllowWrite(ctx, f, now); !errors.Is(err, ErrMoved) {
		t.Fatalf("old approval accepted after replacement: %v", err)
	}
	f, err = d.Allow(ctx, path, now.Add(2*time.Second))
	if err != nil || f.WritableAt != nil {
		t.Fatalf("new directory inherited permission: %+v %v", f, err)
	}
}

func TestLegacyReadHistoryIsPrivateAndOther(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d.dir, readsFile), []byte(`[{"request":"old","at":"2026-12-26T14:00:00Z"}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	old, err := d.ReadHistory("old")
	if err != nil || !old.Other || !old.Private || len(old.Files) != 0 {
		t.Fatalf("legacy=%+v %v", old, err)
	}
	if err := d.NotePage(context.Background(), "page", time.Now()); err != nil {
		t.Fatal(err)
	}
	page, err := d.ReadHistory("page")
	if err != nil || !page.Other || page.Private {
		t.Fatalf("page=%+v %v", page, err)
	}
}
