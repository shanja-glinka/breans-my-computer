package filechange

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/google/uuid"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/officedoc"
)

type changeRig struct {
	t             *testing.T
	root, journal string
	info          os.FileInfo
	opt           Options
}

func newRig(t *testing.T) *changeRig {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(root)
	if err != nil {
		t.Fatal(err)
	}
	r := &changeRig{t: t, root: root, journal: filepath.Join(t.TempDir(), "changes"), info: info}
	r.opt = Options{
		Folder: func(string) (Folder, error) {
			return Folder{Name: "Прайсы", Path: r.root, Writable: true, Holds: func(info fs.FileInfo) bool {
				return os.SameFile(info, r.info)
			}}, nil
		},
		CheckName: func(_, path string) error {
			if slices.Contains(strings.Split(path, string(filepath.Separator)), ".env") {
				return &Fault{Problem: FileProtected}
			}
			return nil
		},
	}
	return r
}

func (r *changeRig) open() *Store {
	r.t.Helper()
	s, err := Open(r.journal, r.opt)
	if err != nil {
		r.t.Fatal(err)
	}
	return s
}

func TestJournalRefusesARecordLinkedOutsideItsRoot(t *testing.T) {
	r := newRig(t)
	store := r.open()
	id := uuid.NewString()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "change.json"), []byte(`{"id":"`+id+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(r.journal, id)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.read(id); err == nil {
		t.Fatal("read an external change record through a symlink")
	}
}

func (r *changeRig) put(path, text string) {
	r.t.Helper()
	if err := os.WriteFile(filepath.Join(r.root, path), []byte(text), 0o640); err != nil {
		r.t.Fatal(err)
	}
}

func (r *changeRig) got(path string) string {
	r.t.Helper()
	data, err := os.ReadFile(filepath.Join(r.root, path))
	if err != nil {
		r.t.Fatal(err)
	}
	return string(data)
}

const (
	prices    = "Прайс.csv"
	oldPrices = "Название;Цена\r\nНасос 1;1200,50\r\nНасос 2;350,00\r\n"
	newPrices = "Название;Цена\r\nНасос 1;1320,55\r\nНасос 2;385,00\r\n"
)

func (r *changeRig) priceInput(owner string) Input {
	r.t.Helper()
	info, err := os.Stat(filepath.Join(r.root, prices))
	if err != nil {
		r.t.Fatal(err)
	}
	id := identityOf(info)
	return Input{
		RequestID: "req", OwnerWords: owner,
		Seen:    []Seen{{Path: filepath.Join(r.root, prices), Device: id.Device, Inode: id.Inode, SHA: digest([]byte(r.got(prices)))}},
		Entries: []Entry{{Folder: "Прайсы", Path: prices, Scale: &Scale{Range: "B2:B3", By: "1.10", To: "0.01"}}},
	}
}

func (r *changeRig) prepare(s *Store, in Input) Prepared {
	r.t.Helper()
	p, err := s.Prepare(context.Background(), in)
	if err != nil {
		r.t.Fatal(err)
	}
	return p
}

func TestChangeAndReturnSelectedThenAll(t *testing.T) {
	r := newRig(t)
	r.put(prices, oldPrices)
	s := r.open()
	p := r.prepare(s, r.priceInput("Подними цены в прайсе на 10%"))
	if p.Change.State != Applied || len(p.Change.Items) != 2 || p.Change.Items[0].Label != "Насос 1" ||
		p.Change.Items[0].Before != "1200,50" || p.Change.Items[0].After != "1320,55" || r.got(prices) != newPrices {
		t.Fatalf("change=%+v file=%q", p, r.got(prices))
	}
	ctx := context.Background()
	order := uuid.NewString()
	result, err := s.Undo(ctx, p.Change.ID, order, []int{1}, UndoMode)
	part := "Название;Цена\r\nНасос 1;1200,50\r\nНасос 2;385,00\r\n"
	if err != nil || result.State != Applied || !slices.Equal(result.Returned, []int{1}) || r.got(prices) != part {
		t.Fatalf("partial=%+v err=%v file=%q", result, err, r.got(prices))
	}
	again, err := s.Undo(ctx, p.Change.ID, order, nil, UndoMode)
	if err != nil || !reflect.DeepEqual(result, again) || r.got(prices) != part {
		t.Fatalf("replayed=%+v err=%v file=%q", again, err, r.got(prices))
	}
	all, err := s.Undo(ctx, p.Change.ID, uuid.NewString(), nil, UndoMode)
	if err != nil || all.State != Applied || !slices.Equal(all.Returned, []int{1, 2}) || r.got(prices) != oldPrices {
		t.Fatalf("all=%+v err=%v file=%q", all, err, r.got(prices))
	}
	if info, err := os.Stat(filepath.Join(r.root, prices)); err != nil || info.Mode().Perm() != 0o640 {
		t.Fatalf("mode lost: %v %v", info, err)
	}
}

// A later run for the same request has no memory of what the earlier one did: the same file waits for the owner instead of a second raise.
func TestALaterRunDoesNotRepeatAChangeByItself(t *testing.T) {
	r := newRig(t)
	r.put(prices, oldPrices)
	s := r.open()
	first := r.priceInput("Подними цены в прайсе на 10%")
	first.Run = "leg-1"
	done := r.prepare(s, first)
	if done.Change.State != Applied || r.got(prices) != newPrices {
		t.Fatalf("change=%+v file=%q", done, r.got(prices))
	}
	again := r.priceInput("Подними цены в прайсе на 10%")
	again.Run = "leg-2"
	if p := r.prepare(s, again); p.Change.State != Waiting || p.Change.Why != Repeated || r.got(prices) != newPrices {
		t.Fatalf("the later run: state=%s why=%s file=%q", p.Change.State, p.Change.Why, r.got(prices))
	}
	same := r.priceInput("Подними цены в прайсе на 10%")
	same.Run = "leg-1"
	if p := r.prepare(s, same); p.Change.State != Applied {
		t.Fatalf("the same run corrects itself: state=%s why=%s", p.Change.State, p.Change.Why)
	}
	other := r.priceInput("Подними цены в прайсе на 10%")
	other.RequestID, other.Run = "another request", "leg-3"
	if p := r.prepare(s, other); p.Change.State != Applied {
		t.Fatalf("another request: state=%s why=%s", p.Change.State, p.Change.Why)
	}
}

func TestUndoAfterOwnerSaved(t *testing.T) {
	for _, tc := range []struct {
		name, content string
		want          Problem
	}{
		{"unrelated cell", strings.Replace(newPrices, "Название", "Товар", 1), FileChangedSameCells},
		{"same cell", strings.Replace(newPrices, "1320,55", "999", 1), FileChanged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			r.put(prices, oldPrices)
			s := r.open()
			p := r.prepare(s, r.priceInput("прайс"))
			r.put(prices, tc.content)
			ctx := context.Background()
			got, err := s.Undo(ctx, p.Change.ID, uuid.NewString(), []int{1}, UndoMode)
			if err != nil || got.Problem != tc.want || r.got(prices) != tc.content {
				t.Fatalf("undo=%+v err=%v file=%q", got, err, r.got(prices))
			}
			if tc.want == FileChangedSameCells {
				got, err = s.Undo(ctx, p.Change.ID, uuid.NewString(), []int{1}, UndoHere)
				if err != nil || got.State != Applied || r.got(prices) != strings.Replace(tc.content, "1320,55", "1200,50", 1) {
					t.Fatalf("undo_here=%+v err=%v file=%q", got, err, r.got(prices))
				}
			} else {
				got, err = s.Undo(ctx, p.Change.ID, uuid.NewString(), nil, UndoCopy)
				if err != nil || got.State != Applied || r.got(got.NewFile) != oldPrices || r.got(prices) != tc.content {
					t.Fatalf("undo_copy=%+v err=%v file=%q", got, err, r.got(prices))
				}
			}
		})
	}
}

func TestRecoveredApplyAtEveryDurableBoundary(t *testing.T) {
	for _, point := range []string{
		"prepared", "order_recorded", "step_recorded", "temp_opened", "staged",
		"before_exchange", "exchanged", "exchange_recorded", "cleaned", "file_recorded", "result_recorded",
	} {
		t.Run(point, func(t *testing.T) {
			r := newRig(t)
			r.put(prices, oldPrices)
			crash := errors.New("stop")
			r.opt.Stop = func(at string) error {
				if at == point {
					return crash
				}
				return nil
			}
			_, err := r.open().Prepare(context.Background(), r.priceInput("прайс"))
			if !errors.Is(err, crash) {
				t.Fatalf("did not stop at %s: %v", point, err)
			}
			r.opt.Stop = nil
			s := r.open()
			if err := s.Recover(context.Background()); err != nil {
				t.Fatal(err)
			}
			got, err := s.Pending(context.Background())
			if err != nil || len(got.Shown) != 1 || got.Shown[0].State != Applied || r.got(prices) != newPrices {
				t.Fatalf("pending=%+v err=%v file=%q", got, err, r.got(prices))
			}
		})
	}
}

func TestForeignEditsBeforeAndDuringExchangeArePreserved(t *testing.T) {
	r := newRig(t)
	r.put(prices, oldPrices)
	s := r.open()
	in := r.priceInput("прайс")
	r.put(prices, "товар;999\n")
	stale := false
	in.OnStale = func() error { stale = true; return nil }
	_, err := s.Prepare(context.Background(), in)
	if f, ok := errors.AsType[*Fault](err); !ok || f.Problem != FileChanged || !stale {
		t.Fatalf("expected stale read: %v marked=%v", err, stale)
	}
	r.put(prices, oldPrices)
	p := r.prepare(s, r.priceInput(""))
	first, second := "товар;111\n", "товар;222\n"
	ctx := context.Background()
	order := uuid.NewString()
	crash := errors.New("stop after conflicting exchange")
	r.opt.Stop = func(point string) error {
		switch point {
		case "before_exchange":
			r.put(prices, first)
		case "exchanged":
			return crash
		}
		return nil
	}
	if _, err := r.open().Apply(ctx, p.Change.ID, order); !errors.Is(err, crash) {
		t.Fatalf("did not stop: %v", err)
	}
	if _, err := r.open().Apply(ctx, p.Change.ID, uuid.NewString()); !errors.Is(err, ErrPreviousOrder) {
		t.Fatalf("second order: %v", err)
	}
	wrote := false
	r.opt.Stop = func(point string) error {
		if point == "before_rollback" && !wrote {
			r.put(prices, second)
			wrote = true
		}
		return nil
	}
	s = r.open()
	if err := s.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := s.Apply(ctx, p.Change.ID, order)
	if err != nil || got.Problem != FileChanged || r.got(prices) != second {
		t.Fatalf("result=%+v err=%v file=%q", got, err, r.got(prices))
	}
	matches, err := filepath.Glob(filepath.Join(r.journal, p.Change.ID, "conflict-*"))
	if err != nil {
		t.Fatal(err)
	}
	versions := make(map[string]bool)
	for _, name := range matches {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		versions[string(b)] = true
	}
	if !versions[first] || !versions[second] {
		t.Fatalf("conflict archive=%v", versions)
	}
}

func TestConfirmWhenTheRequestDoesNotIdentifyOnlyOneRead(t *testing.T) {
	for _, tc := range []struct {
		name, owner string
		why         Why
		change      func(*changeRig, *Input)
	}{
		{name: "missing words", why: Foreign},
		{name: "unnamed", owner: "цены выше", why: NotNamed},
		{name: "page read", owner: "прайс", why: Foreign, change: func(_ *changeRig, in *Input) { in.Other = true }},
		{name: "other file", owner: "прайс", why: Foreign, change: func(_ *changeRig, in *Input) { in.Seen = append(in.Seen, Seen{Path: "другой"}) }},
		{name: "ambiguous", owner: "прайс", why: NotNamed, change: func(r *changeRig, _ *Input) {
			r.put("Прайс новый.csv", oldPrices)
			r.put("Прайс.xlsx", "a")
		}},
		{name: "stale", owner: "прайс", why: ChangedWhilePreparing, change: func(_ *changeRig, in *Input) { in.Changed = true }},
		{name: "open", owner: "прайс", why: OpenInEditor, change: func(r *changeRig, _ *Input) { r.put("~$"+prices, "lock") }},
		{name: "readonly", owner: "прайс", why: FolderReadOnly, change: func(r *changeRig, _ *Input) {
			lookup := r.opt.Folder
			r.opt.Folder = func(name string) (Folder, error) { f, err := lookup(name); f.Writable = false; return f, err }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			r.put(prices, oldPrices)
			in := r.priceInput(tc.owner)
			if tc.change != nil {
				tc.change(r, &in)
			}
			p := r.prepare(r.open(), in)
			if p.Change.State != Waiting || p.Change.Why != tc.why || r.got(prices) != oldPrices {
				t.Fatalf("state=%s why=%s file=%q", p.Change.State, p.Change.Why, r.got(prices))
			}
		})
	}
}

func TestRefusesUnsafeFilesAndReplacedFolder(t *testing.T) {
	r := newRig(t)
	r.put(prices, oldPrices)
	outside := filepath.Join(t.TempDir(), "foreign.csv")
	if err := os.WriteFile(outside, []byte(oldPrices), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(r.root, "Ссылка.csv")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(r.root, prices), filepath.Join(r.root, "hard.csv")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"Ссылка.csv", prices, ".env/Прайс.csv", "../foreign.csv"} {
		in := r.priceInput("прайс")
		in.Entries[0].Path = path
		if _, err := r.open().Prepare(context.Background(), in); err == nil {
			t.Fatalf("accepted %q", path)
		}
	}
	if err := os.Remove(filepath.Join(r.root, "hard.csv")); err != nil {
		t.Fatal(err)
	}
	in := r.priceInput("прайс")
	moved := r.root + "-old"
	t.Cleanup(func() { _ = os.RemoveAll(moved) })
	r.opt.Stop = func(point string) error {
		if point == "before_exchange" {
			if err := os.Rename(r.root, moved); err != nil {
				return err
			}
			return os.Symlink(filepath.Dir(outside), r.root)
		}
		return nil
	}
	got := r.prepare(r.open(), in)
	b, err := os.ReadFile(filepath.Join(moved, prices))
	if err != nil || !bytes.Equal(b, []byte(oldPrices)) || got.Result.Problem != FolderMoved {
		t.Fatalf("result=%+v err=%v original=%q", got.Result, err, b)
	}
}

func TestCreatedFileUndoUsesTheDisplacedVersion(t *testing.T) {
	r := newRig(t)
	source := "result.txt"
	in := Input{
		RequestID: "new", OwnerWords: "В Прайсы", Entries: []Entry{{Folder: "Прайсы", Path: source, From: &source}},
		ReadSource: func(string) ([]byte, error) { return []byte("создан"), nil },
	}
	s := r.open()
	p := r.prepare(s, in)
	if p.Change.State != Applied || r.got(source) != "создан" {
		t.Fatalf("created: %+v", p)
	}
	r.opt.Stop = func(point string) error {
		if point == "before_removal" {
			r.put(source, "сохранён владельцем")
		}
		return nil
	}
	got, err := r.open().Undo(context.Background(), p.Change.ID, uuid.NewString(), nil, UndoMode)
	if err != nil || got.Problem != FileChanged || r.got(source) != "сохранён владельцем" {
		t.Fatalf("result=%+v err=%v file=%q", got, err, r.got(source))
	}
}

func TestVolumeWithoutExchangeKeepsOriginalAndCreatesBeside(t *testing.T) {
	r := newRig(t)
	r.put(prices, oldPrices)
	r.put("Прайс (исправленная версия).csv", "уже есть")
	s := r.open()
	s.swap = func(*os.File, string, string) error { return syscall.ENOTSUP }
	p := r.prepare(s, r.priceInput(""))
	got, err := s.Apply(context.Background(), p.Change.ID, uuid.NewString())
	if err != nil || got.State != Applied || !got.Beside || got.Problem != SystemDenied ||
		got.NewFile != "Прайс (исправленная версия 2).csv" || r.got(got.NewFile) != newPrices || r.got(prices) != oldPrices {
		t.Fatalf("result=%+v err=%v original=%q", got, err, r.got(prices))
	}
	ret, err := s.Undo(context.Background(), p.Change.ID, uuid.NewString(), nil, UndoMode)
	if err != nil || ret.State != Applied || len(ret.Returned) != 2 || r.got(prices) != oldPrices {
		t.Fatalf("undo=%+v err=%v original=%q", ret, err, r.got(prices))
	}
	if _, err := os.Stat(filepath.Join(r.root, got.NewFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("copy remains: %v", err)
	}
}

func TestPartialTextReturnDoesNotRetargetDependentEdits(t *testing.T) {
	r := newRig(t)
	const name = "Записка.txt"
	r.put(name, "A\n")
	info, err := os.Stat(filepath.Join(r.root, name))
	if err != nil {
		t.Fatal(err)
	}
	id := identityOf(info)
	b, c := "B", "C"
	s := r.open()
	p := r.prepare(s, Input{
		RequestID: "req", OwnerWords: "записка",
		Seen:    []Seen{{Path: filepath.Join(r.root, name), Device: id.Device, Inode: id.Inode, SHA: digest([]byte("A\n"))}},
		Entries: []Entry{{Folder: "Прайсы", Path: name, Edits: []TextEdit{{Line: 1, Text: &b}, {Line: 1, Text: &c}}}},
	})
	if p.Change.State != Applied || r.got(name) != "C\n" {
		t.Fatalf("change=%+v file=%q", p, r.got(name))
	}
	ctx := context.Background()
	got, err := s.Undo(ctx, p.Change.ID, uuid.NewString(), []int{1}, UndoMode)
	if err != nil || got.Problem != Depends || r.got(name) != "C\n" {
		t.Fatalf("undo=%+v err=%v file=%q", got, err, r.got(name))
	}
	got, err = s.Undo(ctx, p.Change.ID, uuid.NewString(), nil, UndoMode)
	if err != nil || got.State != Applied || r.got(name) != "A\n" {
		t.Fatalf("undo=%+v err=%v file=%q", got, err, r.got(name))
	}
}

func TestXlsxPriceChangeIsVisibleAndRestoresOriginalBytes(t *testing.T) {
	r := newRig(t)
	const name = "Прайс.xlsx"
	book, _, err := officedoc.XlsxFromCSV([]byte("Товар,Цена\nНасос,1200\n"))
	if err != nil {
		t.Fatal(err)
	}
	r.put(name, string(book))
	wb, err := officedoc.OpenXlsx(book)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(r.root, name))
	if err != nil {
		t.Fatal(err)
	}
	id := identityOf(info)
	s := r.open()
	p := r.prepare(s, Input{
		RequestID: "req", OwnerWords: "подними цену в прайсе",
		Seen:    []Seen{{Path: filepath.Join(r.root, name), Device: id.Device, Inode: id.Inode, SHA: digest(book)}},
		Entries: []Entry{{Folder: "Прайсы", Path: name, Sheet: wb.Sheets[0].Name, Scale: &Scale{Range: "B2", By: "1.10", To: "1"}}},
	})
	if p.Change.State != Applied || len(p.Change.Items) != 1 || p.Change.Items[0].Before != "1200" || p.Change.Items[0].After != "1320" {
		t.Fatalf("change=%+v", p)
	}
	changes, err := officedoc.DiffTable(book, []byte(r.got(name)))
	if err != nil || len(changes) != 1 || changes[0].Ref != "B2" || changes[0].AfterValue != "1320" {
		t.Fatalf("book diff=%+v err=%v", changes, err)
	}
	got, err := s.Undo(context.Background(), p.Change.ID, uuid.NewString(), nil, UndoMode)
	if err != nil || got.State != Applied || !bytes.Equal([]byte(r.got(name)), book) {
		t.Fatalf("undo=%+v err=%v", got, err)
	}
}

func TestRecoverPublicationAndRemovalOfNewFile(t *testing.T) {
	for _, point := range []string{"before_publish", "published", "before_removal", "removed"} {
		t.Run(point, func(t *testing.T) {
			r := newRig(t)
			const name = "Новый.txt"
			crash := errors.New("stop")
			ctx := context.Background()
			s := r.open()
			p := r.prepare(s, Input{
				RequestID: "new", Entries: []Entry{{Folder: "Прайсы", Path: name, From: new(name)}},
				ReadSource: func(string) ([]byte, error) { return []byte("создан"), nil },
			})
			remove := point == "before_removal" || point == "removed"
			if remove {
				result, err := s.Apply(ctx, p.Change.ID, uuid.NewString())
				if err != nil || result.State != Applied {
					t.Fatalf("apply=%+v err=%v", result, err)
				}
			}
			r.opt.Stop = func(at string) error {
				if at == point {
					return crash
				}
				return nil
			}
			order := uuid.NewString()
			var err error
			if remove {
				_, err = r.open().Undo(ctx, p.Change.ID, order, nil, UndoMode)
			} else {
				_, err = r.open().Apply(ctx, p.Change.ID, order)
			}
			if !errors.Is(err, crash) {
				t.Fatalf("did not stop at %q: %v", point, err)
			}
			r.opt.Stop = nil
			s = r.open()
			if err := s.Recover(ctx); err != nil {
				t.Fatal(err)
			}
			if remove {
				got, err := s.Undo(ctx, p.Change.ID, order, nil, UndoMode)
				if _, stat := os.Stat(filepath.Join(r.root, name)); err != nil || got.State != Applied ||
					!slices.Equal(got.Returned, []int{1}) || !errors.Is(stat, os.ErrNotExist) {
					t.Fatalf("undo=%+v err=%v stat=%v", got, err, stat)
				}
			} else {
				got, err := s.Apply(ctx, p.Change.ID, order)
				if err != nil || got.State != Applied || r.got(name) != "создан" {
					t.Fatalf("apply=%+v err=%v", got, err)
				}
			}
		})
	}
}
