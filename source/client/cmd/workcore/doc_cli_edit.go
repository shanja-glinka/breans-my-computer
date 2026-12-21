package main

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/officedoc"
)

// The doc command "change" makes a new file from an existing one with changes (D-179, O3 of 25 November): in a Word document it
// replaces the text of paragraphs, in an Excel workbook it writes values into the cells of a sheet. The existing file stays as it
// was, as with every doc command: the result is always a new file. It is one command of the skill, not two, because a role holds at
// most workrole.MaxTools tools with its skills, and the skill beside git-read already took them all.

// docChange runs "change <путь> <правки> <новый> [лист] [ячейка]": the kind of the file chooses the change.
func docChange(place docPlace, a []string, out *docOut) error {
	switch lowerExt(a[0]) {
	case ".docx":
		if len(a) > 3 {
			return refused("лист и ячейка нужны только для книги .xlsx: документ .docx правится списком правок JSON")
		}
		return docReplace(place, a[0], a[1], a[2], out)
	case ".xlsx":
		if len(a) < 4 || strings.TrimSpace(a[3]) == "" {
			return refused("для книги .xlsx назови лист (sheet), как его показал doc_read")
		}
		start := ""
		if len(a) > 4 {
			start = a[4]
		}
		return docSet(place, a[0], a[3], a[1], a[2], start, out)
	}
	return refused("правятся только файлы .docx и .xlsx, а не %q", nameText(filepath.Base(a[0])))
}

// inlineName is how the output names changes given in the argument itself.
const inlineName = "правки из аргумента"

// changesSource reads the changes of "change": JSON given in the argument itself — a role without a shell, or without the folder,
// has no other way to make them — or a file of the place with one of exts. isJSON tells JSON from CSV.
func changesSource(place docPlace, arg string, exts []string) (data []byte, name string, isJSON bool, err error) {
	if inline := strings.TrimSpace(arg); strings.HasPrefix(inline, "[") || strings.HasPrefix(inline, "{") {
		if len(inline) > officedoc.MaxTextSourceBytes {
			return nil, "", false, refused("правки в аргументе больше %d байт: запиши их в файл", officedoc.MaxTextSourceBytes)
		}
		return []byte(inline), inlineName, true, nil
	}
	data, name, err = readSource(place, arg, exts, officedoc.MaxTextSourceBytes)
	return data, name, err == nil && lowerExt(name) == ".json", err
}

// protectedRefusal says which cells were not written and why; nothing is written then.
func protectedRefusal(err error) error {
	p, _ := errors.AsType[*officedoc.ProtectedCellsError](err)
	var parts []string
	if len(p.Formulas) > 0 {
		parts = append(parts, "ячейки с формулой или внутри диапазона формулы (значения в них не записываются): "+cutText(strings.Join(p.Formulas, ", "), 400))
	}
	if len(p.Merged) > 0 {
		merged := make([]string, len(p.Merged))
		for i, m := range p.Merged {
			merged[i] = fmt.Sprintf("%s (объединение %s — пиши в %s)", m.Ref, m.Range, officedoc.CellRef(m.Range.Row1, m.Range.Col1))
		}
		parts = append(parts, "скрытые ячейки объединений: "+cutText(strings.Join(merged, ", "), 400))
	}
	return refused("%s; ни одно значение не записано, файл не создан", strings.Join(parts, "; "))
}

// docEditWire is one edit of the file of edits, as the agent writes it.
type docEditWire struct {
	Block *int    `json:"block"`
	Find  *string `json:"find"`
	Text  *string `json:"text"`
}

// readEdits reads the edits, given in the argument or in a file: a JSON list of objects {"block": номер, "find": "текст", "text":
// "новый текст"}, where text is required and at least one of block and find is given.
func readEdits(place docPlace, arg string) ([]officedoc.DocxEdit, error) {
	data, name, _, err := changesSource(place, arg, []string{".json"})
	if err != nil {
		return nil, err
	}
	shape := "список JSON вида [{\"find\": \"старый текст\", \"text\": \"новый текст\"}, {\"block\": 12, \"text\": \"новый текст абзаца\"}]"
	dec := json.NewDecoder(bytes.NewReader(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))))
	dec.DisallowUnknownFields()
	var raw []docEditWire
	if err := dec.Decode(&raw); err != nil {
		return nil, refused("%s — не %s (поля: block, find, text)", name, shape)
	}
	if len(raw) == 0 || len(raw) > officedoc.MaxEdits {
		return nil, refused("в %s правок — %d: нужно от 1 до %d", name, len(raw), officedoc.MaxEdits)
	}
	edits := make([]officedoc.DocxEdit, len(raw))
	for i, e := range raw {
		if e.Text == nil {
			return nil, refused("правка %d в %s: нет поля text — нового текста (пустая строка удаляет найденное)", i+1, name)
		}
		edit := officedoc.DocxEdit{Text: *e.Text}
		if e.Find != nil {
			edit.Find = *e.Find
		}
		if e.Block != nil {
			if *e.Block < 1 {
				return nil, refused("правка %d в %s: block — номер абзаца из квадратных скобок вывода doc_read, от 1", i+1, name)
			}
			edit.Block = *e.Block
		}
		if edit.Block == 0 && edit.Find == "" {
			return nil, refused("правка %d в %s: нужен block — номер абзаца, или find — заменяемый текст, или оба", i+1, name)
		}
		edits[i] = edit
	}
	return edits, nil
}

// failEdit turns an error of a change of an existing file into a line for the agent.
func failEdit(name string, err error) error {
	switch {
	case errors.Is(err, officedoc.ErrMacros):
		return refused("файл %s содержит макросы и не правится", name)
	case errors.Is(err, officedoc.ErrUnsafePart):
		return refused("файл %s не правится: в его архиве есть часть с небезопасным именем", name)
	}
	return failDoc(name, err)
}

func docReplace(place docPlace, source, editsPath, output string, out *docOut) error {
	target, err := writeTarget(place, output, ".docx")
	if err != nil {
		return err
	}
	defer target.close()
	data, name, err := readSource(place, source, []string{".docx"}, officedoc.MaxFileBytes)
	if err != nil {
		return err
	}
	edits, err := readEdits(place, editsPath)
	if err != nil {
		return err
	}
	made, results, err := officedoc.EditDocx(data, edits)
	if editErr, ok := errors.AsType[*officedoc.EditError](err); ok {
		return editRefusal(name, editErr, edits[editErr.Index])
	}
	if err != nil {
		return failEdit(name, err)
	}
	if err := createNew(target, made); err != nil {
		return err
	}
	out.add("Создан файл: " + target.shown)
	for i, r := range results {
		line := fmt.Sprintf("Правка %d: заменено мест — %d", i+1, r.Count)
		if edits[i].Find == "" {
			line = fmt.Sprintf("Правка %d: текст абзаца заменён целиком", i+1)
		}
		if len(r.Blocks) > 0 {
			nums := make([]string, len(r.Blocks))
			for k, b := range r.Blocks {
				nums[k] = fmt.Sprint(b)
			}
			line += "; абзацы и строки таблиц: " + cutText(strings.Join(nums, ", "), 400)
		}
		if r.Others > 0 {
			line += fmt.Sprintf("; в колонтитулах — %d", r.Others)
		}
		out.add(line + ".")
	}
	out.tail(fmt.Sprintf("Исходный файл %s не изменён; оформление абзацев, стили, колонтитулы и рисунки сохранены. Проверь результат: doc_read нового файла.", name))
	return nil
}

// editRefusal says why an edit was not applied; no file is made then.
func editRefusal(name string, e *officedoc.EditError, edit officedoc.DocxEdit) error {
	n := e.Index + 1
	find := nameText(cutText(edit.Find, 200))
	switch e.Fault {
	case officedoc.EditNoBlock:
		return refused("правка %d: в документе %s абзацев с текстом и строк таблиц — %d, абзаца %d нет; файл не создан", n, name, e.Blocks, edit.Block)
	case officedoc.EditRow:
		return refused("правка %d: [%d] — строка таблицы, целиком она не заменяется: укажи find — текст ячейки, который нужно заменить; файл не создан", n, edit.Block)
	case officedoc.EditNotFound:
		if edit.Block > 0 {
			return refused("правка %d: текст «%s» не найден в абзаце %d документа %s (сравнение точное, внутри одного абзаца; табуляция — \\t, перенос строки — \\n); файл не создан", n, find, edit.Block, name)
		}
		return refused("правка %d: текст «%s» не найден в документе %s (сравнение точное: регистр и пробелы учитываются, текст ищется внутри одного абзаца, табуляция — \\t, перенос строки — \\n, через рисунок или разрыв страницы не ищется); файл не создан", n, find, name)
	}
	return refused("правка %d: нужен block — номер абзаца, или find — заменяемый текст; файл не создан", n)
}

// readCellValues reads the values to write: a JSON object {"B7": "значение", "C7": 12} — every value a string or a number, an
// empty string clears the cell — or a CSV table written into the sheet from the cell start on, an empty value of it leaving the
// cell as it is.
func readCellValues(place docPlace, arg, start string) ([]officedoc.CellWrite, error) {
	data, name, isJSON, err := changesSource(place, arg, []string{".json", ".csv"})
	if err != nil {
		return nil, err
	}
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	if !utf8.Valid(data) {
		return nil, refused("%s — не текст UTF-8", name)
	}
	var writes []officedoc.CellWrite
	add := func(row, col int, value string) error {
		if utf8.RuneCountInString(value) > officedoc.MaxCellChars {
			return refused("значение для %s длиннее %d символов — столько ячейка Excel не держит", officedoc.CellRef(row, col), officedoc.MaxCellChars)
		}
		if len(writes) >= officedoc.MaxCells {
			return refused("в %s больше %d значений", name, officedoc.MaxCells)
		}
		writes = append(writes, officedoc.CellWrite{Row: row, Col: col, Value: value})
		return nil
	}
	if isJSON {
		if strings.TrimSpace(start) != "" {
			return nil, refused("ячейка начала нужна только для .csv: в %s адрес у каждого значения", name)
		}
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.UseNumber()
		var raw map[string]any
		if err := dec.Decode(&raw); err != nil || raw == nil {
			return nil, refused("%s — не объект JSON вида {\"B7\": \"значение\", \"C7\": 12}", name)
		}
		for ref, v := range raw {
			row, col, ok := officedoc.ParseRef(strings.ReplaceAll(ref, "$", ""))
			if !ok {
				return nil, refused("в %s адрес %q не понят: пиши адрес одной ячейки, как B7", name, ref)
			}
			var value string
			switch t := v.(type) {
			case string:
				value = t
			case json.Number:
				value = t.String()
			default:
				return nil, refused("значение ячейки %s в %s — не строка и не число", ref, name)
			}
			if err := add(row, col, value); err != nil {
				return nil, err
			}
		}
	} else {
		row0, col0, ok := officedoc.ParseRef(strings.ReplaceAll(start, "$", ""))
		if !ok {
			return nil, refused("для таблицы .csv нужна ячейка, с которой её писать, — левый верхний угол, как B7; дано %q", start)
		}
		r := csv.NewReader(bytes.NewReader(data))
		r.FieldsPerRecord = -1
		for i := 0; ; i++ {
			rec, err := r.Read()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return nil, refused("%s не читается как CSV (разделитель — запятая): %v", name, err)
			}
			for j, v := range rec {
				if v == "" {
					continue
				}
				row, col := row0+i, col0+j
				if row > 1048576 || col > 16384 {
					return nil, refused("таблица %s с ячейки %s выходит за пределы листа", name, officedoc.CellRef(row0, col0))
				}
				if err := add(row, col, v); err != nil {
					return nil, err
				}
			}
		}
	}
	if len(writes) == 0 {
		return nil, refused("в %s нет ни одного значения для записи", name)
	}
	return writes, nil
}

func docSet(place docPlace, source, sheetName, valuesPath, output, start string, out *docOut) error {
	target, err := writeTarget(place, output, ".xlsx")
	if err != nil {
		return err
	}
	defer target.close()
	data, name, err := readSource(place, source, []string{".xlsx"}, officedoc.MaxFileBytes)
	if err != nil {
		return err
	}
	writes, err := readCellValues(place, valuesPath, start)
	if err != nil {
		return err
	}
	made, report, err := officedoc.SetXlsx(data, sheetName, writes)
	switch {
	case errors.As(err, new(*officedoc.ProtectedCellsError)):
		return protectedRefusal(err)
	case errors.Is(err, officedoc.ErrNoSheet):
		names := []string{}
		if wb, err := officedoc.OpenXlsx(data); err == nil {
			for _, s := range wb.Sheets {
				names = append(names, "«"+nameText(s.Name)+"»")
			}
		}
		return refused("в книге %s нет листа %q; листы: %s", name, sheetName, cutText(strings.Join(names, ", "), docOutputLimit/2))
	case err != nil:
		return failEdit(name, err)
	}
	if err := createNew(target, made); err != nil {
		return err
	}
	out.add("Создан файл: " + target.shown)
	out.add(fmt.Sprintf("Лист «%s», %s: записано ячеек — %d (числами %d, текстом %d, очищено %d); формат ячеек сохранён.",
		nameText(report.Sheet), report.Ref, report.Numbers+report.Texts+report.Cleared, report.Numbers, report.Texts, report.Cleared))
	out.tail(fmt.Sprintf("Исходный файл %s не изменён; остальные ячейки, листы, стили и формулы сохранены. Формулы, которые читают записанные ячейки, Excel пересчитает при открытии — doc_range показывает у них прежние сохранённые значения. Проверь записанное: doc_range нового файла.", name))
	return nil
}
