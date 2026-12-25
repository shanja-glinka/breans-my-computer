package main

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/officedoc"
)

// The doc commands read PDF files by pages and text files by numbered lines; CSV and TSV files are tables besides, with the
// addresses of their cells as in a workbook, so a role that analyses data reads every table one way.

// textExts are the extensions of the text files the doc commands read by lines.
func textExts() []string {
	return []string{".txt", ".md", ".csv", ".tsv", ".json", ".log", ".xml", ".html", ".htm", ".yaml", ".yml"}
}

// docExts are the extensions of the files the doc commands read.
func docExts() []string { return append([]string{".docx", ".xlsx", ".pptx", ".pdf"}, textExts()...) }

// tableDelimiter is the separator of the cells of a table file: tab for .tsv, guessed for .csv; ok is false for a file that
// is not a table.
func tableDelimiter(name string) (delimiter rune, ok bool) {
	switch lowerExt(name) {
	case ".tsv":
		return '\t', true
	case ".csv":
		return 0, true
	}
	return 0, false
}

func delimiterName(r rune) string {
	switch r {
	case ';':
		return "точка с запятой"
	case '\t':
		return "табуляция"
	}
	return "запятая"
}

// partRange reads the number doc part starts from, or a range of numbers "12-20"; to is zero for no end.
func partRange(s string) (from, to int, ok bool) {
	s = strings.TrimSpace(s)
	a, b, isRange := strings.Cut(strings.ReplaceAll(s, "–", "-"), "-")
	from, err := strconv.Atoi(strings.TrimSpace(a))
	if err != nil || from < 1 {
		return 0, 0, false
	}
	if !isRange {
		return from, 0, true
	}
	to, err = strconv.Atoi(strings.TrimSpace(b))
	if err != nil || to < from {
		return 0, 0, false
	}
	return from, to, true
}

// upTo is the blocks numbered at most to; all of them when to is zero.
func upTo(blocks []officedoc.Block, to int) []officedoc.Block {
	if to <= 0 {
		return blocks
	}
	for i, b := range blocks {
		if b.Number > to {
			return blocks[:i]
		}
	}
	return blocks
}

func pageUnit() blockUnit {
	return blockUnit{
		label: "[стр. %d] ", labelAt: "[стр. %d, с символа %d] ",
		cut:  "Страница %d показана не полностью: символы %d–%d из %d. Остаток страницы — doc_part с тем же путём, from=%d и offset=%d.",
		more: "Вывод обрезан: показаны страницы %d–%d из %d. Дальше — doc_part с тем же путём и from=%d.",
	}
}

func lineUnit() blockUnit {
	return blockUnit{
		label: "[%d] ", labelAt: "[%d, с символа %d] ",
		cut:  "Строка %d показана не полностью: символы %d–%d из %d. Остаток строки — doc_part с тем же путём, from=%d и offset=%d.",
		more: "Вывод обрезан: показаны строки %d–%d из %d. Дальше — doc_part с тем же путём и from=%d.",
	}
}

// pdfBlocks are the pages of a PDF file as blocks; a page without text says why it has none.
func pdfBlocks(doc *officedoc.PDF) []officedoc.Block {
	blocks := doc.Blocks()
	for i, p := range doc.Pages {
		if p.Text != "" {
			if p.Broken {
				blocks[i].Text += "\n(часть текста страницы не извлечена: поток повреждён)"
			}
			continue
		}
		switch {
		case p.Broken:
			blocks[i].Text = "(текст страницы не извлечён: поток повреждён)"
		case p.Unmapped > 0:
			blocks[i].Text = "(текст не извлекается: шрифт без таблицы символов)"
		case p.Images:
			blocks[i].Text = "(нет текстового слоя: страница — изображение, скан)"
		default:
			blocks[i].Text = "(пустая страница)"
		}
	}
	return blocks
}

// maxLinesShown bounds the lines a text command turns into blocks: more never fit into the output.
const maxLinesShown = docOutputLimit / 4

func readPDF(name string, data []byte, out *docOut) error {
	doc, err := officedoc.ReadPDF(data)
	if err != nil {
		return failDoc(name, err)
	}
	out.add(fmt.Sprintf("PDF %s: страниц — %d, с текстом — %d. Читается текстовый слой: рисунки и сканы страниц — нет, таблицы приходят строками текста.", name, len(doc.Pages), doc.TextPages()))
	writeBlocks(out, pageUnit(), pdfBlocks(doc), len(doc.Pages), 1)
	return nil
}

func readText(name string, data []byte, out *docOut) error {
	if delimiter, ok := tableDelimiter(name); ok {
		return readTable(name, data, delimiter, out)
	}
	f, err := officedoc.ReadText(data)
	if err != nil {
		return failDoc(name, err)
	}
	out.add(fmt.Sprintf("Текстовый файл %s (%s): строк — %d.", name, f.Encoding, len(f.Lines)))
	if len(f.Lines) == 0 {
		out.add("Файл пуст.")
		return nil
	}
	writeBlocks(out, lineUnit(), f.Blocks(1, maxLinesShown), len(f.Lines), 1)
	return nil
}

func readTable(name string, data []byte, delimiter rune, out *docOut) error {
	tab, err := officedoc.ReadTable(data, delimiter)
	if err != nil {
		return failDoc(name, err)
	}
	if tab.Ref == "" {
		out.add(fmt.Sprintf("Таблица %s пуста.", name))
		return nil
	}
	out.add(fmt.Sprintf("Таблица %s (%s, разделитель — %s): строк — %d, первая — заголовки; столбцов — %d; диапазон %s. Лист для doc_range — «%s».",
		name, tab.Encoding, delimiterName(tab.Delimiter), tab.Rows, tab.Cols, tab.Ref, officedoc.SheetName))
	var heads []string
	for _, c := range tab.Cells(officedoc.Range{Row1: 1, Col1: 1, Row2: 1, Col2: tab.Cols}) {
		heads = append(heads, officedoc.ColumnName(c.Col)+" «"+nameText(cutText(c.Value, 200))+"»")
	}
	out.addList("Заголовки (строка 1): ", heads)
	if tab.Rows < 2 {
		return nil
	}
	preview := officedoc.Range{Row1: 2, Col1: 1, Row2: docPreviewRows, Col2: docPreviewCols}
	rows := groupRows(tab.Cells(preview))
	out.add(fmt.Sprintf("Начало таблицы (строки 2–%d, столбцы A–%s):", docPreviewRows, officedoc.ColumnName(docPreviewCols)))
	next := writeRows(out, rows)
	used, _ := officedoc.ParseRange(tab.Ref)
	switch {
	case next > 0:
		out.tail(fmt.Sprintf("Вывод обрезан. Дальше — doc_range с листом «%s» и диапазоном %s.", officedoc.SheetName, officedoc.Range{Row1: next, Col1: 1, Row2: next + docPreviewRows - 1, Col2: docPreviewCols}))
	case tab.Rows > docPreviewRows:
		out.tail(fmt.Sprintf("Показано начало таблицы. Остальное — doc_range с листом «%s» и нужным диапазоном внутри %s (например %s).", officedoc.SheetName, tab.Ref, previewOf(used, docPreviewRows+1, 1)))
	case tab.Cols > docPreviewCols:
		out.tail(fmt.Sprintf("Показаны столбцы A–%s. Остальное — doc_range с листом «%s» и нужным диапазоном внутри %s (например %s).", officedoc.ColumnName(docPreviewCols), officedoc.SheetName, tab.Ref, previewOf(used, 1, docPreviewCols+1)))
	}
	return nil
}

// partOther is doc part for a PDF file (pages) and a text file (lines).
func partOther(name string, data []byte, from, to, offset int, out *docOut) error {
	var (
		blocks []officedoc.Block
		total  int
		unit   blockUnit
		head   string
		noun   = "странице"
	)
	if lowerExt(name) == ".pdf" {
		doc, err := officedoc.ReadPDF(data)
		if err != nil {
			return failDoc(name, err)
		}
		total, unit = len(doc.Pages), pageUnit()
		if from > total {
			return refused("в файле %s страниц — %d, страницы %d нет", name, total, from)
		}
		blocks = upTo(pdfBlocks(doc)[from-1:], to)
		head = fmt.Sprintf("PDF %s со страницы %d из %d:", name, from, total)
	} else {
		f, err := officedoc.ReadText(data)
		if err != nil {
			return failDoc(name, err)
		}
		total, unit, noun = len(f.Lines), lineUnit(), "строке"
		if from > total {
			return refused("в файле %s строк — %d, строки %d нет", name, total, from)
		}
		last := from + maxLinesShown
		if to > 0 {
			last = min(to, last)
		}
		blocks = f.Blocks(from, last)
		head = fmt.Sprintf("Текстовый файл %s (%s) со строки %d из %d:", name, f.Encoding, from, total)
	}
	if chars := utf8.RuneCountInString(blocks[0].Text); offset > 1 && offset > chars {
		return refused("в %s %d файла %s символов — %d, символа %d нет", noun, from, name, chars, offset)
	}
	out.add(head)
	writeBlocks(out, unit, blocks, total, offset)
	return nil
}

// rangeTable is doc range for a CSV or TSV file: the cells of the range with their addresses.
func rangeTable(name string, data []byte, rng officedoc.Range, out *docOut) error {
	delimiter, _ := tableDelimiter(name)
	tab, err := officedoc.ReadTable(data, delimiter)
	if err != nil {
		return failDoc(name, err)
	}
	cells := tab.Cells(rng)
	out.add(fmt.Sprintf("Таблица %s (диапазон таблицы %s), диапазон %s: заполненных ячеек — %d.", name, tab.Ref, rng, len(cells)))
	if len(cells) == 0 {
		out.add("В диапазоне нет заполненных ячеек.")
		return nil
	}
	if next := writeRows(out, groupRows(cells)); next > 0 {
		rest := officedoc.Range{Row1: next, Col1: rng.Col1, Row2: rng.Row2, Col2: rng.Col2}
		out.tail(fmt.Sprintf("Вывод обрезан на строке %d. Дальше — doc_range с листом «%s» и диапазоном %s.", next, officedoc.SheetName, rest))
	}
	return nil
}

// findOther is doc find for a PDF file (lines with their pages), a table file (cells with their rows) and a text file (lines
// with their numbers).
func findOther(name string, data []byte, needle string, out *docOut) error {
	var (
		lines []string
		total int
		unit  = "строк"
	)
	if delimiter, ok := tableDelimiter(name); ok {
		tab, err := officedoc.ReadTable(data, delimiter)
		if err != nil {
			return failDoc(name, err)
		}
		hits, n := tab.Find(needle)
		for _, h := range hits {
			lines = append(lines, cellText(h.Cell)+" — "+rowText(h.Row))
		}
		total, unit = n, "ячеек"
	} else if lowerExt(name) == ".pdf" {
		doc, err := officedoc.ReadPDF(data)
		if err != nil {
			return failDoc(name, err)
		}
		hits, n := doc.Find(needle)
		for _, h := range hits {
			lines = append(lines, fmt.Sprintf("[стр. %d] %s", h.Page, h.Text))
		}
		total = n
	} else {
		f, err := officedoc.ReadText(data)
		if err != nil {
			return failDoc(name, err)
		}
		hits, n := f.Find(needle)
		for _, h := range hits {
			lines = append(lines, fmt.Sprintf("[%d] %s", h.Number, h.Text))
		}
		total = n
	}
	if total == 0 {
		out.add(fmt.Sprintf("Не найдено: «%s» в %s.", nameText(needle), name))
		return nil
	}
	out.add(fmt.Sprintf("«%s» в %s: найдено %s — %d.", nameText(needle), name, unit, total))
	for i, line := range lines {
		if !out.add(line) {
			out.tail(fmt.Sprintf("Вывод обрезан: показаны %d из %d — уточни искомый текст.", i, total))
			return nil
		}
	}
	if total > len(lines) {
		out.tail(fmt.Sprintf("Показаны первые %d из %d — уточни искомый текст.", len(lines), total))
	}
	return nil
}
