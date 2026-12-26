package filechange

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/officedoc"
)

type edit struct {
	N                         int
	Sheet, Ref, Before, After string
	WasNumber                 bool
	Text                      *TextEdit `json:",omitempty"`
	Basis                     textBasis
}

func extension(path string) string { return strings.ToLower(filepath.Ext(path)) }

func isTable(ext string) bool { return ext == ".xlsx" || ext == ".csv" || ext == ".tsv" }

func isText(ext string) bool {
	switch ext {
	case ".txt", ".md", ".json", ".xml", ".html", ".yaml", ".yml", ".log":
		return true
	}
	return false
}

func canCreate(ext string) bool {
	switch ext {
	case ".docx", ".xlsx", ".pptx", ".pdf", ".csv", ".tsv", ".txt", ".md", ".json", ".xml", ".html", ".yaml", ".png", ".jpg", ".jpeg", ".webp", ".gif":
		return true
	}
	return false
}

func validateEntry(e Entry) error {
	if strings.TrimSpace(e.Folder) == "" || !relative(e.Path) {
		return inputFault("Укажи разрешённую папку и путь файла внутри неё.")
	}
	if cloudPlaceholder(filepath.Base(e.Path)) {
		return &Fault{Problem: NotDownloaded}
	}

	kinds := 0
	for _, present := range []bool{len(e.Cells) > 0, e.Scale != nil, len(e.Edits) > 0, e.From != nil} {
		if present {
			kinds++
		}
	}
	if kinds != 1 || (e.Cells != nil && len(e.Cells) == 0) || (e.Edits != nil && len(e.Edits) == 0) {
		return inputFault("В каждой записи укажи ровно одно действие: cells, scale, edits или from.")
	}
	ext := extension(e.Path)
	switch {
	case e.From != nil && (!canCreate(ext) || !relative(*e.From) || extension(*e.From) != ext || e.Sheet != ""):
		return inputFault("Для нового файла укажи from с файлом того же поддерживаемого формата из своей рабочей папки.")
	case e.From != nil:
		return nil
	case ext == ".pdf":
		return inputFault("PDF я не меняю. Могу назвать, что исправить, или сделать рядом новый документ Word.")
	case isTable(ext) && len(e.Edits) == 0 && (ext == ".xlsx" || e.Sheet == ""):
		return nil
	case (ext == ".docx" || isText(ext)) && len(e.Edits) > 0 && e.Sheet == "":
		for _, t := range e.Edits {
			if t.Text == nil || t.Line < 0 || t.Block < 0 || (ext == ".docx" && t.Line != 0) ||
				(ext != ".docx" && (t.Block != 0 || (t.Line != 0 && t.Find != ""))) ||
				(t.Line == 0 && t.Block == 0 && t.Find == "") {
				return inputFault("Для текста укажи место правки и новое значение text. Используй block в Word и line в текстовом файле.")
			}
		}
		return nil
	case isTable(ext) || isText(ext) || ext == ".docx":
		return inputFault("Для таблицы используй cells или scale, для документа и текста — edits.")
	default:
		return inputFault("Менять можно файлы Word, Excel, CSV и текстовые. Попроси прислать исправленную копию.")
	}
}

func inputFault(hint string) *Fault { return &Fault{Problem: CheckFailed, Hint: hint} }

func delimiter(ext string) rune {
	if ext == ".tsv" {
		return '\t'
	}
	return 0
}

func tableWrites(ext string, data []byte, e Entry) (sheetName string, changes []officedoc.CellWrite, skippedRefs []string, err error) {
	var cells []officedoc.Cell
	var name string
	var rng officedoc.Range
	if e.Scale != nil {
		var ok bool
		rng, ok = officedoc.ParseRange(e.Scale.Range)
		if !ok {
			return "", nil, nil, inputFault("Назови диапазон ячеек, например C7:C40.")
		}
	}
	if ext == ".xlsx" {
		wb, err := officedoc.OpenXlsx(data)
		if err != nil {
			return "", nil, nil, err
		}
		sheet, ok := wb.Sheet(e.Sheet)
		if !ok {
			return "", nil, nil, inputFault("Листа с таким именем нет. Прочитай файл и укажи имя листа.")
		}
		name = sheet.Name
		if e.Scale != nil {
			cells, err = wb.Cells(sheet, rng)
			if err != nil {
				return "", nil, nil, err
			}
		} else {
			for ref := range e.Cells {
				cell, ok := officedoc.ParseRange(ref)
				if !ok || cell.Row1 != cell.Row2 || cell.Col1 != cell.Col2 {
					return "", nil, nil, inputFault("Назови одну ячейку, например C7.")
				}
				got, err := wb.Cells(sheet, cell)
				if err != nil {
					return "", nil, nil, err
				}
				cells = append(cells, got...)
			}
		}
	} else if e.Scale != nil {
		table, err := officedoc.ReadTable(data, delimiter(ext))
		if err != nil {
			return "", nil, nil, err
		}
		cells = table.Cells(rng)
	}
	if e.Scale != nil {
		writes, skipped, err := officedoc.ScaleCells(cells, rng, e.Scale.By, e.Scale.To)
		var refs []string
		for _, cell := range skipped {
			reason := "не число"
			switch cell.Reason {
			case "formula":
				reason = "формула"
			case "date":
				reason = "дата"
			}
			refs = append(refs, cell.Ref+" ("+reason+")")
		}
		return name, writes, refs, err
	}
	writes := make([]officedoc.CellWrite, 0, len(e.Cells))
	seen := make(map[string]bool)
	for ref, value := range e.Cells {
		row, col, ok := officedoc.ParseRef(ref)
		if !ok {
			return "", nil, nil, inputFault("Назови одну ячейку, например C7.")
		}
		canonical := officedoc.CellRef(row, col)
		if seen[canonical] {
			return "", nil, nil, inputFault("Укажи каждую ячейку в записи один раз.")
		}
		seen[canonical] = true
		writes = append(writes, officedoc.CellWrite{Row: row, Col: col, Value: value})
	}
	slices.SortFunc(writes, func(a, b officedoc.CellWrite) int {
		return cmp.Or(cmp.Compare(a.Row, b.Row), cmp.Compare(a.Col, b.Col))
	})
	if ext == ".xlsx" {
		if err := officedoc.CheckTypes(cells, writes); err != nil {
			return "", nil, nil, inputFault("Для числовой ячейки укажи число с точкой, для даты — номер дня из чтения файла.")
		}
	}
	return name, writes, nil, nil
}

func setTable(ext string, data []byte, sheet string, writes []officedoc.CellWrite) (updated []byte, recalculates bool, err error) {
	if len(writes) == 0 {
		return data, false, nil
	}
	if ext != ".xlsx" {
		out, writeErr := officedoc.SetTable(data, delimiter(ext), writes)
		return out, false, writeErr
	}
	out, report, err := officedoc.SetXlsx(data, sheet, writes)
	return out, report.Numbers+report.Texts+report.Cleared > 0, err
}

type tableChange struct {
	data         []byte
	edits        []edit
	items        []Item
	skipped      []string
	recalculates bool
}

func buildTable(ext string, data []byte, entries []Entry) (tableChange, error) {
	before := data
	delim := delimiter(ext)
	if ext == ".csv" {
		table, err := officedoc.ReadTable(before, 0)
		if err != nil {
			return tableChange{}, err
		}
		delim = table.Delimiter
	}
	wanted := make(map[[2]string]bool)
	var skipped []string
	var recalculates bool
	count := 0
	for _, e := range entries {
		sheet, writes, skips, err := tableWrites(ext, data, e)
		if err != nil {
			return tableChange{skipped: skipped}, err
		}
		skipped = append(skipped, skips...)
		for _, w := range writes {
			wanted[[2]string{sheet, officedoc.CellRef(w.Row, w.Col)}] = true
		}
		count += len(writes)
		if count > MaxItems {
			return tableChange{skipped: skipped}, inputFault("В одном наборе помещается до 1000 правок. Раздели просьбу на части.")
		}
		var recalc bool
		if ext != ".xlsx" && len(writes) > 0 {
			data, err = officedoc.SetTable(data, delim, writes)
		} else {
			data, recalc, err = setTable(ext, data, sheet, writes)
		}
		if err != nil {
			return tableChange{skipped: skipped}, err
		}
		recalculates = recalculates || recalc
	}
	diff, err := officedoc.DiffTable(before, data, delim)
	if err != nil {
		return tableChange{skipped: skipped}, err
	}
	var edits []edit
	var items []Item
	for _, d := range diff {
		if !wanted[[2]string{d.Sheet, d.Ref}] || d.FormulaChanged {
			return tableChange{skipped: skipped}, &Fault{Problem: CheckFailed}
		}
		place := d.Ref
		if d.Sheet != "" {
			place = d.Sheet + ", " + place
		}
		edits = append(edits, edit{Sheet: d.Sheet, Ref: d.Ref, Before: d.BeforeValue, After: d.AfterValue, WasNumber: d.WasNumber})
		items = append(items, Item{Place: clip(place, 120), Label: clip(d.Label, 120), Before: clip(d.Before, 300), After: clip(d.After, 300)})
	}
	return tableChange{data: data, edits: edits, items: items, skipped: skipped, recalculates: recalculates}, nil
}

type textBasis struct {
	Count  int
	Target [32]byte
}

func editText(ext string, data []byte, e TextEdit) ([]byte, Item, textBasis, error) {
	item := Item{Before: clip(e.Find, 300), After: clip(*e.Text, 300)}
	var basis textBasis
	if ext == ".docx" {
		doc, err := officedoc.ReadDocx(data)
		if err != nil {
			return nil, item, basis, err
		}
		if e.Block > 0 {
			item.Place = fmt.Sprintf("Абзац %d", e.Block)
			for _, b := range doc.Blocks {
				if b.Number == e.Block && e.Find == "" {
					item.Before = clip(b.Text, 300)
					basis.Target = digest([]byte(b.Text))
				}
			}
		}
		out, report, err := officedoc.EditDocx(data, []officedoc.DocxEdit{{Block: e.Block, Find: e.Find, Text: *e.Text}})
		if err != nil {
			return nil, item, basis, err
		}
		if _, err := officedoc.ReadDocx(out); err != nil {
			return nil, item, basis, err
		}
		basis.Count = report[0].Count
		if e.Find != "" {
			var places []byte
			for _, block := range append([]int{report[0].Others}, report[0].Blocks...) {
				if block < 0 || int64(block) > math.MaxUint32 {
					return nil, item, basis, &Fault{Problem: CheckFailed}
				}
				places = binary.LittleEndian.AppendUint32(places, uint32(block))
			}
			basis.Target = digest(places)
		}
		if item.Place == "" && len(report[0].Blocks) == 1 && report[0].Others == 0 {
			item.Place = fmt.Sprintf("Абзац %d", report[0].Blocks[0])
		}
		return out, item, basis, nil
	}
	before, err := officedoc.ReadText(data)
	if err != nil {
		return nil, item, basis, err
	}
	if e.Line > 0 && e.Line <= len(before.Lines) {
		item.Place = fmt.Sprintf("Строка %d", e.Line)
		item.Before = clip(before.Lines[e.Line-1], 300)
		basis = textBasis{Count: 1, Target: digest([]byte(before.Lines[e.Line-1]))}
	} else if e.Find != "" {
		raw, _, err := officedoc.DecodeText(data)
		if err != nil {
			return nil, item, basis, err
		}
		basis.Count = strings.Count(raw, e.Find)
	}
	out, err := officedoc.EditText(data, []officedoc.TextEdit{{Line: e.Line, Find: e.Find, Text: *e.Text}})
	if err == nil {
		_, err = officedoc.ReadText(out)
	}
	return out, item, basis, err
}

func buildText(ext string, data []byte, entries []Entry) (result []byte, edits []edit, items []Item, total int, err error) {
	for _, e := range entries {
		for _, t := range e.Edits {
			out, item, basis, err := editText(ext, data, t)
			if err != nil {
				return nil, nil, nil, 0, err
			}
			if !bytes.Equal(out, data) {
				total += basis.Count
				if total > MaxItems {
					return nil, nil, nil, 0, inputFault("В одном наборе помещается до 1000 правок. Раздели просьбу на части.")
				}
				if item.Place == "" {
					item.Place = fmt.Sprintf("Совпадений: %d", basis.Count)
				}
				items = append(items, item)
				edits = append(edits, edit{Text: &t, Basis: basis})
				data = out
			}
		}
	}
	return data, edits, items, total, nil
}

func clip(value string, limit int) string {
	for i := range value {
		if limit == 0 {
			return value[:i]
		}
		limit--
	}
	return value
}
