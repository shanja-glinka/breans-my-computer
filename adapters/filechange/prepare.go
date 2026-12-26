package filechange

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"golang.org/x/text/unicode/norm"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/officedoc"
)

func digest(b []byte) [sha256.Size]byte { return sha256.Sum256(b) }

type proposal struct {
	entries []Entry
	target  target
	folder  Folder
	file    File
}

// Prepare builds and verifies the exact bytes that will be installed after confirmation.
func (s *Store) Prepare(ctx context.Context, in Input) (Prepared, error) {
	if in.RequestID == "" || len(in.Entries) == 0 || len(in.Entries) > MaxItems {
		return Prepared{}, inputFault("Укажи от одного файла до 20 файлов и не больше 1000 правок.")
	}
	unlock, err := s.lock(ctx)
	if err != nil {
		return Prepared{}, err
	}
	defer unlock()
	groups, err := s.proposals(in.Entries)
	if err != nil {
		return Prepared{}, err
	}
	defer func() {
		for _, g := range groups {
			g.target.close()
		}
	}()
	now := s.now()
	change := Change{ID: uuid.NewString(), RequestID: in.RequestID, State: Waiting, At: now, UndoUntil: now.Add(KeepFor)}
	r := &record{Change: change, Run: in.Run}
	out := Prepared{}
	prep, err := os.MkdirTemp(s.dir, ".preparing-")
	if err != nil {
		return out, filesystemFault(err)
	}
	defer func() { _ = os.RemoveAll(prep) }()
	why, err := s.build(r, groups, in, &out, prep)
	if err != nil {
		return out, err
	}
	r.Why = why
	if why == "" {
		order := Order{ID: r.ID, OrderID: uuid.NewString(), Do: ApplyMode}
		r.Active = &activeOrder{Order: order, Direct: true, Result: Result{ID: r.ID, OrderID: order.OrderID, State: Working}}
	}
	if err := s.savePreparation(r, prep); err != nil {
		return out, filesystemFault(err)
	}

	if err := s.stop("prepared"); err != nil {
		return out, err
	}
	if why == "" {
		out.Result, err = s.runOrder(ctx, r, r.Active.Order, true)
		if err != nil {
			return out, err
		}
		if out.Result.Problem == FileChanged && in.OnStale != nil {
			if err := in.OnStale(); err != nil {
				return out, err
			}
		}
	}
	out.Change = publicChange(r)
	return out, nil
}

func (s *Store) proposals(entries []Entry) (groups []proposal, err error) {
	defer func() {
		if err != nil {
			for _, g := range groups {
				g.target.close()
			}
		}
	}()
	byPath := make(map[string]int)
	planned := 0
	for _, e := range entries {
		if err := validateEntry(e); err != nil {
			return groups, err
		}
		planned += max(1, len(e.Cells), len(e.Edits))
		if planned > MaxItems {
			return groups, inputFault("В одном наборе помещается до 1000 правок. Раздели просьбу на части.")
		}
		folder, err := s.opt.Folder(e.Folder)
		if err != nil {
			return groups, err
		}
		t, err := s.resolve(folder, e.Path, e.From != nil)
		if err != nil {
			return groups, err
		}
		if extension(t.real) != extension(e.Path) {
			t.close()
			return groups, &Fault{Problem: FileProtected}
		}
		if i, ok := byPath[t.real]; ok {
			t.close()
			if e.From != nil || groups[i].file.Created {
				return groups, inputFault("Новый файл укажи один раз. Он должен иметь свободное имя.")
			}
			groups[i].entries = append(groups[i].entries, e)
			continue
		}
		if len(groups) == MaxFiles {
			t.close()
			return groups, inputFault("В одном наборе помещается до 20 файлов. Раздели просьбу на части.")
		}
		byPath[t.real] = len(groups)
		path, _ := inFolder(folder.Path, t.real)
		groups = append(groups, proposal{
			entries: []Entry{e}, target: t, folder: folder,
			file: File{Folder: folder.Name, Path: path, Kind: strings.TrimPrefix(extension(path), "."), Created: e.From != nil},
		})
	}
	return groups, nil
}

func (s *Store) build(r *record, groups []proposal, in Input, out *Prepared, prep string) (Why, error) {
	why, err := s.waitReason(groups, in)
	if err != nil {
		return "", err
	}
	var reserve int64
	total := 0
	for _, g := range groups {
		rootInfo, err := g.target.root.Stat(".")
		if err != nil {
			return "", filesystemFault(err)
		}
		parentInfo, err := g.target.dir.Stat()
		if err != nil {
			return "", filesystemFault(err)
		}
		local := localFile{Real: g.target.real, FolderPath: g.folder.Path, Directory: identityOf(rootInfo), Parent: identityOf(parentInfo)}
		var old, next []byte
		var items []Item
		var count int
		ext := extension(g.file.Path)
		if g.file.Created {
			next, err = creationBytes(g, in)
			if err != nil {
				return "", err
			}
			items = []Item{{Label: clip(filepath.Base(g.file.Path), 120), After: "Создан файл"}}
			count = 1
		} else {
			old, local.Before, err = snapshot(g.target.dir, g.target.base, true)
			if err == nil {
				err = checkRead(in, local)
			}
			if err != nil {
				return "", filesystemFault(err)
			}
			if officedoc.Signed(old) {
				return "", &Fault{Problem: FileProtected, Hint: "В файле есть электронная подпись. Попроси прислать исправленную копию."}
			}
			if isTable(ext) {
				var change tableChange
				change, err = buildTable(ext, old, g.entries)
				next, local.Edits, items = change.data, change.edits, change.items
				g.file.Recalculates = change.recalculates
				out.Skipped = append(out.Skipped, change.skipped...)
				count = len(items)
			} else {
				next, local.Edits, items, count, err = buildText(ext, old, g.entries)
			}
		}
		if err != nil {
			if fault, ok := errors.AsType[*Fault](err); ok {
				return "", fault
			}
			// The assistant can correct a call only when it knows what did not fit: a text that is not there, a cell with a formula.
			return "", inputFault("Правка не подошла к файлу: " + strings.TrimPrefix(err.Error(), "officedoc: ") + ". Перечитай это место через file_read и исправь вызов.")
		}
		if len(next) > officedoc.MaxFileBytes || total+count > MaxItems {
			return "", inputFault("В одном наборе помещается до 1000 правок, файл может занимать до 25 МБ. Раздели просьбу на части.")
		}
		total += count
		if len(items) == 0 {
			continue
		}
		local.Now, local.After = local.Before, digest(next)
		g.file.N = len(r.Files) + 1
		for i, item := range items {
			item.N, item.File = len(r.Items)+1, g.file.N
			r.Items = append(r.Items, item)
			if !g.file.Created {
				local.Edits[i].N = item.N
			}
		}
		r.Files = append(r.Files, g.file)
		r.Local = append(r.Local, local)
		reserve += int64(len(old) + len(next))
		if err := s.sweep(reserve); err != nil {
			return "", filesystemFault(err)
		}
		if err := durable(prep, filepath.Base(s.blob(r.ID, "before", len(r.Files)-1)), old); err != nil {
			return "", filesystemFault(err)
		}
		if err := durable(prep, filepath.Base(s.blob(r.ID, "after", len(r.Files)-1)), next); err != nil {
			return "", filesystemFault(err)
		}
		if g.target.editorOpen(s.now) {
			why = OpenInEditor
		}
	}
	if total == 0 {
		return "", inputFault("По этому списку менять нечего. Проверь ячейки или места правок.")
	}
	return why, nil
}

func checkRead(in Input, local localFile) error {
	for _, mark := range in.Seen {
		if !samePath(mark.Path, local.Real) {
			continue
		}
		if mark.Device == local.Before.ID.Device && mark.Inode == local.Before.ID.Inode && mark.SHA == local.Before.SHA {
			return nil
		}
		if in.OnStale != nil {
			if err := in.OnStale(); err != nil {
				return err
			}
		}
		return &Fault{Problem: FileChanged, Hint: "Файл изменился после чтения. Перечитай его через file_read и повтори правку."}
	}
	return inputFault("Сначала прочитай этот файл через file_read, затем повтори правку.")
}

func creationBytes(g proposal, in Input) ([]byte, error) {
	if in.ReadSource == nil {
		return nil, inputFault("Положи исходник нового файла в рабочую папку помощника.")
	}
	if _, err := statAt(g.target.dir, g.target.base); !errors.Is(err, os.ErrNotExist) {
		if err != nil {
			return nil, filesystemFault(err)
		}
		return nil, &Fault{Problem: FileChanged, Hint: "Файл с таким именем уже есть. Укажи свободное имя."}
	}
	if hasCloudPlaceholder(g.target.dir, g.target.base) {
		return nil, &Fault{Problem: NotDownloaded}
	}

	return in.ReadSource(*g.entries[0].From)
}

func (s *Store) savePreparation(r *record, prep string) error {
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if err := durable(prep, "change.json", data); err != nil {
		return err
	}
	if err := os.Rename(prep, filepath.Join(s.dir, r.ID)); err != nil {
		return err
	}
	return syncPath(s.dir)
}

func (s *Store) waitReason(groups []proposal, in Input) (Why, error) {
	if len(groups) != 1 {
		return ManyFiles, nil
	}
	g := groups[0]
	if in.Changed {
		return ChangedWhilePreparing, nil
	}
	if strings.TrimSpace(in.OwnerWords) == "" || in.Other || (g.file.Created && len(in.Seen) != 0) ||
		(!g.file.Created && (len(in.Seen) != 1 || !samePath(in.Seen[0].Path, g.target.real))) {
		return Foreign, nil
	}
	records, err := s.all()
	if err != nil {
		return "", err
	}
	repeated := false
	for _, r := range records {
		if r.RequestID != in.RequestID {
			continue
		}
		if slices.ContainsFunc(r.Local, func(f localFile) bool { return f.Real != g.target.real }) {
			return ManyFiles, nil
		}
		repeated = repeated || r.Run != in.Run && r.State == Applied && len(r.Returned) < len(r.Items)
	}
	if repeated {
		return Repeated, nil
	}
	if g.file.Created {
		if !named(g.folder.Name, in.OwnerWords) {
			return NotNamed, nil
		}
	} else if !named(stem(g.target.base), in.OwnerWords) || !uniqueName(g, in.OwnerWords) {
		return NotNamed, nil
	}
	return "", nil
}

func stem(name string) string { return strings.TrimSuffix(name, filepath.Ext(name)) }

func samePath(a, b string) bool {
	return strings.EqualFold(norm.NFC.String(a), norm.NFC.String(b))
}

func normalized(s string) string {
	return strings.ReplaceAll(norm.NFC.String(strings.ToLower(s)), "ё", "е")
}

func words(s string) []string {
	return strings.FieldsFunc(normalized(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) })
}

func named(name, owner string) bool {
	var stems []string
	for _, w := range words(name) {
		if r := []rune(w); len(r) >= 3 && slices.ContainsFunc(r, unicode.IsLetter) {
			stems = append(stems, string(r[:min(len(r), max(4, len(r)-2))]))
		}
	}
	if len(stems) == 0 {
		return literalName(normalized(name), normalized(owner))
	}
	ownerWords := words(owner)
	for _, stem := range stems {
		if !slices.ContainsFunc(ownerWords, func(w string) bool { return strings.HasPrefix(w, stem) }) {
			return false
		}
	}
	return true
}

func literalName(name, owner string) bool {
	if name == "" {
		return false
	}
	word := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }
	for at := strings.Index(owner, name); at >= 0; at = strings.Index(owner, name) {
		left, _ := utf8.DecodeLastRuneInString(owner[:at])
		right, _ := utf8.DecodeRuneInString(owner[at+len(name):])
		if !word(left) && !word(right) {
			return true
		}
		owner = owner[at+len(name):]
	}
	return false
}

func uniqueName(g proposal, owner string) bool {
	f, err := g.target.root.Open(".")
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	// Walk the allowed tree because a competing document can live in another subfolder.
	count, scanned := 0, 0
	err = scanNames(f, g.target.root, ".", &scanned, func(name string) bool {
		if named(stem(name), owner) {
			count++
		}
		return count < 2
	})
	return err == nil && count == 1
}

func scanNames(f *os.File, root *os.Root, path string, scanned *int, visit func(string) bool) error {
	for {
		entries, err := f.ReadDir(128)
		for _, e := range entries {
			*scanned++
			if *scanned > 10000 {
				return errors.New("filechange: too many matching candidates to confirm uniqueness")
			}
			if strings.HasPrefix(e.Name(), ".") || strings.HasPrefix(e.Name(), "~$") {
				continue
			}
			if e.IsDir() {
				childPath := filepath.Join(path, e.Name())
				child, err := root.Open(childPath)
				if err != nil {
					return err
				}
				err = scanNames(child, root, childPath, scanned, visit)
				_ = child.Close()
				if err != nil {
					return err
				}
			} else if !visit(e.Name()) {
				return errors.New("filechange: more than one file matches")
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func besideName(base, label string, n int) string {
	if n > 1 {
		label += " " + strconv.Itoa(n)
	}
	return stem(base) + " (" + label + ")" + filepath.Ext(base)
}
