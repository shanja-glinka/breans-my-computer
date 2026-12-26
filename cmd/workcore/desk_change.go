package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/officedoc"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/filechange"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/ownerdesk"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/roletoolexec"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
)

func folderAccess(f ownerdesk.Folder) string {
	if f.WritableAt != nil {
		info, err := os.Lstat(f.Path)
		if err == nil && info.IsDir() && f.Holds(info) {
			return "можно менять и создавать файлы"
		}
	}
	return "только чтение"
}

func (d *deskRun) folderWrite(name string, write bool) error {
	desk, err := d.desk()
	if err != nil {
		return deskFailure(err)
	}
	folder, err := desk.Find(name)
	if errors.Is(err, ownerdesk.ErrUnknown) {
		return refused("Этой папки нет в списке. Посмотрите разрешённые папки командой breans folders.")
	}
	if err != nil {
		return deskFailure(err)
	}
	if write {
		if _, err := d.changeFolder(desk, folder.Name); err != nil {
			return changeFailure(err)
		}
		err = desk.AllowWrite(d.ctx, folder, d.now())
	} else {
		err = desk.TakeWrite(d.ctx, folder)
	}
	if errors.Is(err, ownerdesk.ErrMoved) {
		return refused("Папка изменилась. Разрешите её снова командой breans folders allow.")
	}
	if err != nil {
		return deskFailure(err)
	}
	if write {
		d.out.tail("Готово: ассистент может менять и создавать файлы в папке «" + nameText(folder.Name) +
			"». Вернуть только чтение: breans folders readonly «" + nameText(folder.Name) + "»")
	} else {
		d.out.tail("Готово: папка «" + nameText(folder.Name) + "» разрешена только для чтения.")
	}
	return nil
}

func (d *deskRun) changeFolder(desk ownerdesk.Desk, name string) (ownerdesk.Folder, error) {
	pol, err := d.policy()
	if err != nil {
		return ownerdesk.Folder{}, &filechange.Fault{Problem: filechange.SystemDenied}
	}
	folder, err := desk.ChangeFolder(name, func(path string) (string, error) {
		return workruntime.CheckDeskFolder(path, pol)
	})
	if err != nil {
		return ownerdesk.Folder{}, &filechange.Fault{Problem: filechange.FolderMoved}
	}
	return folder, nil
}

func (d *deskRun) askFolderWrite(ctx context.Context, desk ownerdesk.Desk, folder filechange.Folder) error {
	if d.askWrite == nil {
		return &filechange.Fault{Problem: filechange.NoWindow}
	}
	chosen, err := d.changeFolder(desk, folder.Name)
	if err != nil {
		return err
	}
	if err := desk.TakeWriteWindow(ctx, d.now()); err != nil {
		return &filechange.Fault{Problem: filechange.NoWindow}
	}
	allow, err := d.askWrite(ctx, chosen.Name)
	if err != nil {
		return &filechange.Fault{Problem: filechange.NoWindow}
	}
	if !allow {
		return &filechange.Fault{Problem: filechange.FolderRefused}
	}
	if err := desk.AllowWrite(ctx, chosen, d.now()); err != nil {
		return &filechange.Fault{Problem: filechange.FolderMoved}
	}
	return nil
}

func (d *deskRun) changeFiles(request, arg string) error {
	var work docPlace
	defer func() { work.close() }()
	source := func(path string, limit int64) ([]byte, error) {
		if !filepath.IsLocal(path) || path == "." || filepath.Clean(path) != path || strings.ContainsAny(path, "\x00\\") {
			return nil, refused("Положи файл в рабочую папку помощника и передай относительный путь к нему.")
		}
		if work.folderRoot == nil {
			var err error
			work, err = d.changeWorkspace()
			if err != nil {
				return nil, err
			}
		}
		data, _, err := readSource(work, path, []string{lowerExt(path)}, limit)
		return data, err
	}

	data := []byte(arg)
	if !strings.HasPrefix(strings.TrimSpace(arg), "{") {
		if lowerExt(arg) != ".json" {
			return refused("Передай список правок как JSON или как имя файла .json в рабочей папке помощника.")
		}
		var err error
		data, err = source(arg, 2<<20)
		if err != nil {
			return err
		}
	} else if len(data) > 4<<10 {
		return refused("Список больше 4 КБ. Сохрани его как .json в рабочей папке помощника и передай имя файла.")
	}
	entries, err := decodeChanges(data)
	if err != nil {
		return err
	}
	desk, err := d.desk()
	if err != nil {
		return deskFailure(err)
	}
	store, err := filechange.Open(desk.ChangesDir(), filechange.Options{
		Now: d.now,
		Folder: func(name string) (filechange.Folder, error) {
			f, err := d.changeFolder(desk, name)
			return filechange.Folder{Name: f.Name, Path: f.Path, Writable: f.WritableAt != nil, Holds: f.Holds}, err
		},
		CheckName: ownerdesk.CheckDeskFileName,
		AskWrite:  func(ctx context.Context, f filechange.Folder) error { return d.askFolderWrite(ctx, desk, f) },
	})
	if err != nil {
		return deskFailure(err)
	}
	history, err := desk.ReadHistory(request)
	if err != nil {
		return deskFailure(err)
	}
	seen := make([]filechange.Seen, 0, len(history.Files))
	for _, f := range history.Files {
		seen = append(seen, filechange.Seen(f))
	}
	owner, _ := d.lookup(roletoolexec.EnvOwnerWords)
	if len(owner) > 4<<10 {
		owner = ""
	}
	run, _ := d.lookup(roletoolexec.EnvRun)
	prepared, err := store.Prepare(d.ctx, filechange.Input{
		RequestID: request, Run: run, OwnerWords: owner, Entries: entries, Seen: seen, Other: history.Other, Changed: history.Changed,
		ReadSource: func(path string) ([]byte, error) { return source(path, officedoc.MaxFileBytes) },
		OnStale:    func() error { return desk.NoteChanged(d.ctx, request, d.now()) },
	})
	if err != nil {
		return changeFailure(err)
	}
	d.changeAnswer(prepared)
	return nil
}

func (d *deskRun) changeWorkspace() (docPlace, error) {
	dir, _ := d.lookup(roletoolexec.EnvWorkFolder)
	unavailable := refused("Рабочая папка помощника недоступна. Повтори запуск.")
	if !filepath.IsAbs(dir) {
		return docPlace{}, unavailable
	}
	chosen, err := os.Lstat(dir)
	if err != nil || !chosen.IsDir() {
		return docPlace{}, unavailable
	}
	actual, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return docPlace{}, unavailable
	}
	root, err := os.OpenRoot(actual)
	if err != nil {
		return docPlace{}, unavailable
	}
	opened, err := root.Stat(".")
	if err != nil || !os.SameFile(chosen, opened) {
		_ = root.Close()
		return docPlace{}, unavailable
	}
	return docPlace{folder: actual, folderRoot: root, mode: "read", closed: ownerdesk.SecretPath}, nil
}

func decodeChanges(data []byte) ([]filechange.Entry, error) {
	invalid := func() error {
		return refused("Список правок не читается. Передай JSON с массивом files, без неизвестных и повторяющихся полей.")
	}
	d := json.NewDecoder(strings.NewReader(string(data)))
	d.UseNumber()
	if err := changeObject(d, "set"); err != nil {
		return nil, invalid()
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return nil, invalid()
	}
	var set struct {
		Files []filechange.Entry `json:"files"`
	}
	if err := json.Unmarshal(data, &set); err != nil || len(set.Files) == 0 || len(set.Files) > filechange.MaxItems {
		return nil, invalid()
	}
	return set.Files, nil
}

func changeObject(d *json.Decoder, kind string) error {
	t, err := d.Token()
	if err != nil || t != json.Delim('{') {
		return errors.New("expected an object")
	}
	seen := make(map[string]bool)
	for d.More() {
		t, err := d.Token()
		key, ok := t.(string)
		if err != nil || !ok || seen[key] {
			return errors.New("invalid or duplicate key")
		}
		seen[key] = true
		if err := changeValue(d, kind, key); err != nil {
			return err
		}
	}
	_, err = d.Token()
	return err
}

func changeValue(d *json.Decoder, kind, key string) error {
	switch {
	case kind == "set" && key == "files":
		return changeArray(d, "entry")
	case kind == "entry" && key == "edits":
		return changeArray(d, "edit")
	case kind == "entry" && (key == "cells" || key == "scale"):
		return changeObject(d, key)
	case kind == "cells", kind == "entry" && (key == "folder" || key == "path" || key == "sheet" || key == "from"),
		kind == "edit" && (key == "find" || key == "text" || key == "line" || key == "block"),
		kind == "scale" && (key == "range" || key == "by" || key == "to"):
		t, err := d.Token()
		if err == nil && t != nil {
			switch t.(type) {
			case string, json.Number:
				return nil
			}
		}
	}
	return errors.New("unknown key or invalid value")
}

func changeArray(d *json.Decoder, kind string) error {
	t, err := d.Token()
	if err != nil || t != json.Delim('[') {
		return errors.New("expected an array")
	}
	for d.More() {
		if err := changeObject(d, kind); err != nil {
			return err
		}
	}
	_, err = d.Token()
	return err
}

func (d *deskRun) changeAnswer(p filechange.Prepared) {
	var line string
	switch {
	case p.Result.Beside:
		line = "В этой папке диск не умеет безопасно заменять файлы. Исправленная версия лежит рядом. Карточка появится в разговоре."
	case p.Change.State == filechange.Applied:
		line = fmt.Sprintf("Сделано: изменено мест — %d, файлов — %d. Карточка с разницей и «Вернуть» появится в разговоре. Не повторяй список.",
			len(p.Change.Items), len(p.Change.Files))
	default:
		var reason string
		switch p.Change.Why {
		case filechange.ManyFiles:
			reason = "в просьбе несколько файлов"
		case filechange.NotNamed:
			reason = "нужный файл или папка не названы однозначно"
		case filechange.Foreign:
			reason = "для правки нужно подтверждение владельца"
		case filechange.FolderReadOnly:
			reason = "папка пока разрешена только для чтения. На компьютере откроется окно с вопросом"
		case filechange.ChangedWhilePreparing:
			reason = "файл изменился. Перечитай его и подготовь правку заново"
		case filechange.OpenInEditor:
			reason = "файл открыт в редакторе. Закрой его перед переносом"
		case filechange.Repeated:
			reason = "этот файл по этой же просьбе уже изменён прошлым запуском. Проверь, нужна ли ещё одна правка"
		}
		if p.Result.Problem != "" && p.Change.Why == filechange.ChangedWhilePreparing {
			reason = problemText(p.Result.Problem)
		}
		line = "Ничего не изменено. Карточка ждёт нажатия «Перенести»: " + reason + "."
	}
	if len(p.Skipped) > 0 {
		line += " Пропущены ячейки: " + nameText(strings.Join(p.Skipped, ", ")) + "."
	}
	d.out.tail(line)
}

func changeFailure(err error) error {
	if failure, ok := errors.AsType[*filechange.Fault](err); ok {
		if failure.Hint != "" {
			return refused("%s", failure.Hint)
		}
		return refused("%s", problemText(failure.Problem))
	}
	if failure, ok := errors.AsType[*docFailure](err); ok {
		return failure
	}
	return broken("Не получилось подготовить правку. Проверь доступ к папке и повтори.")
}

func problemText(problem filechange.Problem) string {
	switch problem {
	case filechange.FileChanged:
		return "Файл изменился. Перечитай его через file_read и повтори правку"
	case filechange.FileMissing:
		return "Файла больше нет. Проверь его имя в разрешённой папке"
	case filechange.FolderMoved:
		return "Папка перемещена, удалена или заменена. Попроси владельца разрешить её снова"
	case filechange.FileProtected:
		return "Файл защищён или находится в закрытой папке. Попроси обычную копию в разрешённой папке"
	case filechange.NotDownloaded:
		return "Файл пока в облаке. Открой его на компьютере, дождись загрузки и повтори"
	case filechange.NoSpace:
		return "На компьютере не хватает места для прежней версии. Освободи место и повтори"
	case filechange.SystemDenied:
		return "Система не даёт менять эту папку. Проверь разрешения программы «Мой компьютер»"
	default:
		return "После правки файл не прошёл проверку. Попроси прислать исправленную копию"
	}
}
