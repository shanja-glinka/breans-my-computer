package main

import (
	"errors"
	"fmt"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/ownerdesk"
)

// notesFailure says why the notes did not answer and what the owner can do.
func notesFailure(err error) error {
	const allow = "владелец разрешает это в «Системные настройки → Конфиденциальность и безопасность → Автоматизация»: у программы Breans («Мой компьютер») включить «Заметки»"
	switch {
	case errors.Is(err, ownerdesk.ErrNoNotes):
		return refused("заметки есть только на Mac, в приложении «Заметки»: на этом компьютере его нет. Сохрани текст ответом в беседе")
	case errors.Is(err, ownerdesk.ErrNotesDenied):
		return refused("система не разрешает доступ к приложению «Заметки»: %s, потом повтори", allow)
	case errors.Is(err, ownerdesk.ErrNotesSilent):
		return refused("приложение «Заметки» не ответило. При первом вызове Mac спрашивает владельца о доступе в окне на экране: пусть он нажмёт «Разрешить», потом повтори. Окна нет — %s", allow)
	case errors.Is(err, ownerdesk.ErrNoNote):
		return refused("такой заметки нет или она закрыта паролем: найди её заново через note_find")
	}
	return broken("приложение «Заметки» ответило ошибкой: пусть владелец откроет его и проверит, что оно работает, потом повтори")
}

// noteText turns the written "\n" into a line: an argument of a tool holds no line breaks.
func noteText(text string) string { return strings.ReplaceAll(cleanText(text), `\n`, "\n") }

func (d *deskRun) noteCreate(title, text, folder string) error {
	title, text = nameText(title), noteText(text)
	if len(title) > 1000 || len(text) > ownerdesk.MaxNoteBytes {
		return refused("заметка слишком длинная: до %d КБ, раздели её на несколько", ownerdesk.MaxNoteBytes>>10)
	}
	made, folders, err := d.notes.Create(d.ctx, title, text, strings.TrimSpace(folder))
	switch {
	case errors.Is(err, ownerdesk.ErrNoNotesFolder):
		return refused("папки «%s» в «Заметках» нет. Есть: %s. Назови одну из них или создай заметку без папки", nameText(folder), nameText(strings.Join(folders, ", ")))
	case errors.Is(err, ownerdesk.ErrNotesSilent):
		return refused("%s. Перед повтором проверь через note_find, не появилась ли заметка", strings.TrimSuffix(notesFailure(err).Error(), "."))
	case err != nil:
		return notesFailure(err)
	}
	d.out.tail("Заметка «" + nameText(made.Title) + "» создана в папке «" + nameText(made.Folder) + "» приложения «Заметки».")
	return nil
}

func (d *deskRun) noteFind(request, words string) error {
	found, more, err := d.notes.Find(d.ctx, strings.TrimSpace(words))
	if err != nil {
		return notesFailure(err)
	}
	if len(found) == 0 {
		d.out.tail("Заметок с этими словами нет. Попробуй другое слово или его часть: ищутся точные буквы в названии и тексте.")
		return nil
	}
	if err := d.privateRead(request); err != nil {
		return err
	}
	var lines []string
	for _, n := range found {
		lines = append(lines, nameText(cutText(n.Title, 200))+" — папка «"+nameText(n.Folder)+"», изменена "+nameText(n.Changed)+", номер "+nameText(n.ID))
	}
	d.framed(noteOpen, strings.Join(lines, "\n"), noteClose)
	if more {
		d.out.tail("Это не все: уточни слова. Текст заметки — note_read с её номером.")
	} else {
		d.out.tail("Текст заметки — note_read с её номером.")
	}
	return nil
}

func (d *deskRun) noteRead(request, id, part string) error {
	number, err := partNumber(part)
	if err != nil {
		return err
	}
	note, err := d.notes.Read(d.ctx, strings.TrimSpace(id))
	if err != nil {
		return notesFailure(err)
	}
	parts := textParts(note.Text, deskPageBytes)
	if number > len(parts) {
		return refused("у заметки частей: %d, части %d нет", len(parts), number)
	}
	if err := d.privateRead(request); err != nil {
		return err
	}
	d.framed(noteOpen, cleanText(parts[number-1]), noteClose)
	if number < len(parts) {
		d.out.tail(fmt.Sprintf("Часть %d из %d. Дальше — note_read с тем же номером и part=%d.", number, len(parts), number+1))
	}
	return nil
}

// privateRead remembers, before anything is given out, that the request read something of the owner, so it opens no page after it.
func (d *deskRun) privateRead(request string) error {
	desk, err := d.desk()
	if err != nil {
		return deskFailure(err)
	}
	if err := desk.NoteRead(d.ctx, request, d.now()); err != nil {
		return deskFailure(err)
	}
	return nil
}
