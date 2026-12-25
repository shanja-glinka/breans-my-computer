package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/officedoc"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
)

// The command "workcore doc" is the program of the library skill "Documents and spreadsheets" (D-179): it shows Word, Excel,
// PowerPoint, PDF, CSV and text files as text and makes new Word and Excel files. A role runs it as its tool on the owner's computer; the
// computer tells it where it may read and write in the environment of the run (roletoolexec.EnvWorkFolder, EnvFolderMode,
// EnvTurnDir), never in its working directory. Its messages are in Russian: the agent reads them and the owner may see them.

// docOutputLimit bounds what one doc command prints, under the bound Work keeps of the output of a tool
// (workruntime.MaxToolOutputToAgent), so the last line, which says how to read on, always reaches the agent.
const docOutputLimit = workruntime.MaxToolOutputToAgent - 2<<10

// docTailRoom is kept free under docOutputLimit for the closing line.
const docTailRoom = 1 << 10

// docPreviewRows and docPreviewCols bound the start of the first sheet that doc read shows.
const (
	docPreviewRows = 40
	docPreviewCols = 20
)

const docUsage = "использование: workcore doc <подкоманда> …\n" +
	"  read <путь>                         .docx по абзацам с номерами, .xlsx — листы и начало первого листа, .pptx — текст слайдов,\n" +
	"                                      .pdf — текст по страницам, .csv/.tsv — размер, заголовки и начало таблицы,\n" +
	"                                      .txt .md .json .log .xml .html .yaml — строки с номерами\n" +
	"  part <путь> <номер>[-<номер>] [символ]  с абзаца .docx, страницы .pdf или строки текстового файла; символ — откуда\n" +
	"                                      продолжить обрезанный абзац, страницу или строку\n" +
	"  sheets <путь.xlsx>                  листы и занятый диапазон каждого\n" +
	"  range <путь.xlsx|.csv|.tsv> <лист> <диапазон> ячейки диапазона с адресами, например A1:F40 (у .csv лист любой)\n" +
	"  find <путь> <текст>                 найти текст (регистр и лишние пробелы не различаются)\n" +
	"  fields <шаблон.docx>                поля шаблона {{название}} и сколько раз каждое встречается\n" +
	"  fill <шаблон.docx> <значения.json> <новый.docx>\n" +
	"  from-text <текст.md|.txt> <новый.docx>\n" +
	"  from-table <таблица.csv> <новый.xlsx>\n" +
	"  change <документ.docx> <правки.json> <новый.docx>   заменить текст абзацев с сохранением оформления\n" +
	"  change <книга.xlsx> <значения.json|.csv> <новая.xlsx> <лист> [ячейка]   записать значения в ячейки листа\n" +
	"Относительный путь — от корня папки работы, у роли без папки работы — от корня области хода; полный путь — только внутри папки работы или области хода.\n" +
	"Существующий файл не перезаписывается.\n"

// docEnv is what the command reads from the process: the environment and the working directory.
type docEnv struct {
	lookup func(string) (string, bool)
	getwd  func() (string, error)
}

// docCommand runs "workcore doc" with the environment of this process.
func docCommand(_ context.Context, args []string, stdout, stderr io.Writer) int {
	return runDoc(args, stdout, stderr, docEnv{lookup: os.LookupEnv, getwd: os.Getwd})
}

// docFailure is a refusal or a failure of a doc command: one line for the agent and the exit code.
type docFailure struct {
	code int
	msg  string
}

func (f *docFailure) Error() string { return f.msg }

func refused(format string, args ...any) error {
	return &docFailure{code: exitRefused, msg: fmt.Sprintf(format, args...)}
}

func broken(format string, args ...any) error {
	return &docFailure{code: exitFailure, msg: fmt.Sprintf(format, args...)}
}

func runDoc(args []string, stdout, stderr io.Writer, env docEnv) int {
	want := map[string]int{"read": 1, "part": 2, "sheets": 1, "range": 3, "find": 2, "fields": 1, "fill": 3, "from-text": 2, "from-table": 2, "change": 3}
	optional := map[string]int{"part": 1, "change": 2}
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		say(stdout, "%s", docUsage)
		if len(args) == 0 {
			return exitUsage
		}
		return exitOK
	}
	n, known := want[args[0]]
	if !known {
		say(stderr, "workcore doc: нет подкоманды %q\n%s", args[0], docUsage)
		return exitUsage
	}
	if given := len(args) - 1; given < n || given > n+optional[args[0]] {
		say(stderr, "workcore doc %s: нужно аргументов: %d, дано: %d\n%s", args[0], n, given, docUsage)
		return exitUsage
	}
	place, manual, err := docPlaceFrom(env)
	defer place.close()
	if err == nil && manual {
		say(stderr, "workcore doc: запуск вне инструмента роли — текущий каталог %s считается папкой работы с правом записи\n", nameText(place.folder))
	}
	out := &docOut{limit: docOutputLimit}
	if err == nil {
		err = docRun(args[0], args[1:], place, out)
	}
	if err != nil {
		var f *docFailure
		if !errors.As(err, &f) {
			f = &docFailure{code: exitFailure, msg: err.Error()}
		}
		say(stderr, "workcore doc %s: %s\n", args[0], nameText(oneLineText(f.msg)))
		return f.code
	}
	say(stdout, "%s", out.String())
	return exitOK
}

func docRun(cmd string, a []string, place docPlace, out *docOut) error {
	switch cmd {
	case "read":
		return docRead(place, a[0], out)
	case "part":
		from, to, ok := partRange(a[1])
		if !ok {
			return refused("номер — целое число от 1 или диапазон вида 12-20, дано %q", a[1])
		}
		offset := 1
		if len(a) > 2 {
			var err error
			if offset, err = strconv.Atoi(strings.TrimSpace(a[2])); err != nil || offset < 1 {
				return refused("номер символа — целое число от 1, дано %q", a[2])
			}
		}
		return docPart(place, a[0], from, to, offset, out)
	case "sheets":
		return docSheets(place, a[0], out)
	case "range":
		return docRange(place, a[0], a[1], a[2], out)
	case "find":
		return docFind(place, a[0], a[1], out)
	case "fields":
		return docFields(place, a[0], out)
	case "fill":
		return docFill(place, a[0], a[1], a[2], out)
	case "from-text":
		return docFromText(place, a[0], a[1], out)
	case "change":
		return docChange(place, a, out)
	default:
		return docFromTable(place, a[0], a[1], out)
	}
}

// docOut is the output of a command, bounded by limit.
type docOut struct {
	b     strings.Builder
	limit int
}

// Every line the output takes passes cleanText: text, names of files and sheets from a document never carry a control
// character or an escape sequence to the agent or to a terminal.

// room is how many bytes a line may still take with room for the closing line.
func (o *docOut) room() int { return o.limit - docTailRoom - o.b.Len() - 1 }

// add writes a line when it fits under the limit with room for the closing line, and reports whether it did.
func (o *docOut) add(line string) bool {
	line = cleanText(line)
	if len(line) > o.room() {
		return false
	}
	o.b.WriteString(line)
	o.b.WriteByte('\n')
	return true
}

// addText writes label and as much of text as fits, lines after the first indented, marked as cut, and returns how many
// characters of text it wrote.
func (o *docOut) addText(label, text string) int {
	room := o.room() - len(label) - 64
	var b strings.Builder
	n := 0
	for _, r := range text {
		cost := utf8.RuneLen(r)
		if r == '\n' {
			cost += 4
		}
		if b.Len()+max(cost, 1) > room {
			break
		}
		if r == '\n' {
			b.WriteString("\n    ")
		} else {
			b.WriteRune(r)
		}
		n++
	}
	o.b.WriteString(cleanText(label + b.String() + " …(обрезано)"))
	o.b.WriteByte('\n')
	return n
}

// addList writes head and the items after it, separated by commas, as many as fit; a list that does not fit says so and how
// many items it has.
func (o *docOut) addList(head string, items []string) {
	line := head
	for i, it := range items {
		piece := it
		if i > 0 {
			piece = ", " + it
		}
		if len(cleanText(line+piece)) > o.room()-160 {
			o.add(fmt.Sprintf("%s … — список обрезан: показано %d из %d", line, i, len(items)))
			return
		}
		line += piece
	}
	o.add(line)
}

// tail writes the closing line, which always fits.
func (o *docOut) tail(line string) {
	o.b.WriteString(cleanText(line))
	o.b.WriteByte('\n')
}

func (o *docOut) String() string { return o.b.String() }

func oneLineText(s string) string { return strings.Join(strings.Fields(s), " ") }

// failDoc turns an error of the documents into a line for the agent.
func failDoc(name string, err error) error {
	switch {
	case errors.Is(err, officedoc.ErrTooLarge):
		return refused("%s слишком велик для чтения: файл до %d МиБ, распакованное содержимое до %d МиБ, текст ячеек книги или PDF до %d МиБ, строк текста до %d", name, officedoc.MaxFileBytes>>20, officedoc.MaxUnpackedBytes>>20, officedoc.MaxCellTextBytes>>20, officedoc.MaxTextLines)
	case errors.Is(err, officedoc.ErrEncrypted):
		return refused("%s зашифрован (защищён паролем): текст из него не читается — нужен файл без защиты", name)
	case errors.Is(err, officedoc.ErrNoTextLayer):
		return refused("в файле %s нет текстового слоя — это скан: страницы — изображения, текст с них команды не читают", name)
	case errors.Is(err, officedoc.ErrTextNotExtractable):
		return refused("текст файла %s набран шрифтами без таблицы символов — текст не извлекается: нужен этот документ в другом виде (.docx или PDF, сохранённый заново)", name)
	case errors.Is(err, officedoc.ErrNoText):
		return refused("в файле %s нет текста", name)
	case errors.Is(err, officedoc.ErrBinary):
		return refused("%s — двоичный файл, а не текст: расширение у него текстовое, а содержимое нет", name)
	case errors.Is(err, officedoc.ErrResultTooLarge):
		return refused("из %s получился бы слишком большой документ (предел %d МиБ содержимого): сократи значения, таблицу или текст", name, officedoc.MaxMadeBytes>>20)
	case errors.Is(err, officedoc.ErrMacros):
		return refused("шаблон %s содержит макросы и не заполняется: нужен шаблон .docx без макросов", name)
	case errors.Is(err, officedoc.ErrUnsafePart):
		return refused("шаблон %s не заполняется: в его архиве есть часть с небезопасным именем", name)
	case errors.Is(err, officedoc.ErrNotDocument):
		return broken("%s не читается как документ этого вида: файл повреждён или это другой формат", name)
	case errors.Is(err, officedoc.ErrSource):
		return refused("из %s нельзя собрать документ: %v", name, err)
	}
	return broken("%s: %v", name, err)
}

func docRead(place docPlace, arg string, out *docOut) error {
	data, name, err := readSource(place, arg, docExts(), officedoc.MaxFileBytes)
	if err != nil {
		return err
	}
	switch lowerExt(name) {
	case ".docx":
		doc, err := officedoc.ReadDocx(data)
		if err != nil {
			return failDoc(name, err)
		}
		out.add(fmt.Sprintf("Документ Word %s: абзацев с текстом и строк таблиц — %d, таблиц — %d.", name, len(doc.Blocks), doc.Tables))
		if len(doc.Blocks) == 0 {
			out.add("В документе нет текста.")
			return nil
		}
		writeBlocks(out, paragraphUnit(), doc.Blocks, len(doc.Blocks), 1)
	case ".xlsx":
		wb, err := officedoc.OpenXlsx(data)
		if err != nil {
			return failDoc(name, err)
		}
		writeSheets(out, name, wb)
		if len(wb.Sheets) == 0 {
			return nil
		}
		first := wb.Sheets[0]
		if first.Ref == "" {
			out.add(fmt.Sprintf("Лист «%s» пуст.", first.Name))
			return nil
		}
		sheetName := nameText(first.Name)
		cells, err := wb.Cells(first, officedoc.Range{Row1: 1, Col1: 1, Row2: 1048576, Col2: docPreviewCols})
		if err != nil {
			return failDoc(name, err)
		}
		used, _ := officedoc.ParseRange(first.Ref)
		rows := groupRows(cells)
		if len(rows) == 0 {
			// The cells of the sheet all lie right of the preview: name where they are.
			out.add(fmt.Sprintf("В столбцах A–%s листа «%s» нет заполненных ячеек; лист занимает %s.", officedoc.ColumnName(docPreviewCols), sheetName, first.Ref))
			out.tail(fmt.Sprintf("Читай doc_range с листом «%s» и диапазоном внутри %s (например %s).", sheetName, first.Ref, previewOf(used, used.Row1, used.Col1)))
			return nil
		}
		shownRows := rows
		if len(shownRows) > docPreviewRows {
			shownRows = shownRows[:docPreviewRows]
		}
		out.add(fmt.Sprintf("Начало листа «%s» (до %d строк, столбцы A–%s):", sheetName, docPreviewRows, officedoc.ColumnName(docPreviewCols)))
		next := writeRows(out, shownRows)
		switch {
		case next > 0:
			out.tail(fmt.Sprintf("Вывод обрезан. Дальше — doc_range с листом «%s» и диапазоном %s.", sheetName, officedoc.Range{Row1: next, Col1: 1, Row2: next + docPreviewRows - 1, Col2: docPreviewCols}))
		case len(rows) > len(shownRows):
			from := shownRows[len(shownRows)-1][0].Row + 1
			out.tail(fmt.Sprintf("Показано начало листа. Остальное — doc_range с листом «%s» и нужным диапазоном внутри %s (например %s).", sheetName, first.Ref, officedoc.Range{Row1: from, Col1: 1, Row2: from + docPreviewRows - 1, Col2: docPreviewCols}))
		case used.Col2 > docPreviewCols:
			out.tail(fmt.Sprintf("Показаны столбцы A–%s. Остальное — doc_range с листом «%s» и нужным диапазоном внутри %s (например %s).", officedoc.ColumnName(docPreviewCols), sheetName, first.Ref, previewOf(used, used.Row1, docPreviewCols+1)))
		}
	case ".pdf":
		return readPDF(name, data, out)
	case ".pptx":
		slides, err := officedoc.ReadPptx(data)
		if err != nil {
			return failDoc(name, err)
		}
		out.add(fmt.Sprintf("Презентация %s: слайдов — %d. Читается только текст слайдов.", name, len(slides)))
		for _, s := range slides {
			line := fmt.Sprintf("[слайд %d] %s", s.Number, strings.ReplaceAll(s.Text, "\n", "\n    "))
			if !out.add(line) {
				out.tail(fmt.Sprintf("Вывод обрезан на слайде %d: остальной текст презентации не показан.", s.Number))
				break
			}
		}
	default:
		return readText(name, data, out)
	}
	return nil
}

// previewOf is a range of at most docPreviewRows rows and docPreviewCols columns from row, col inside used.
func previewOf(used officedoc.Range, row, col int) officedoc.Range {
	return officedoc.Range{Row1: row, Col1: col, Row2: min(row+docPreviewRows-1, max(used.Row2, row)), Col2: min(col+docPreviewCols-1, max(used.Col2, col))}
}

// blockUnit is how the output names the numbered blocks of a kind of file: paragraphs of Word, pages of PDF, lines of text.
type blockUnit struct {
	label   string // the label of a block: its number
	labelAt string // the label of a block shown from a character: its number and the character
	cut     string // a block shown in part: its number, the characters shown, all of them, then from= and offset= to read on
	more    string // blocks that did not all fit: the first and the last shown, all of them, then from= to read on
}

func paragraphUnit() blockUnit {
	return blockUnit{
		label: "[%d] ", labelAt: "[%d, с символа %d] ",
		cut:  "Абзац [%d] показан не полностью: символы %d–%d из %d. Остаток абзаца — doc_part с тем же путём, from=%d и offset=%d.",
		more: "Вывод обрезан: показаны абзацы %d–%d из %d. Дальше — doc_part с тем же путём и from=%d.",
	}
}

// writeBlocks writes numbered blocks and, when they do not all fit, the line that says where to read on. The first block is
// shown from its character offset (from one). A block longer than the whole output is shown in part, and the closing line
// names the character its rest begins with.
func writeBlocks(out *docOut, unit blockUnit, blocks []officedoc.Block, total, offset int) {
	shown := 0
	for i, b := range blocks {
		text, label := b.Text, fmt.Sprintf(unit.label, b.Number)
		if i == 0 && offset > 1 {
			text, label = fromRune(text, offset), fmt.Sprintf(unit.labelAt, b.Number, offset)
		}
		if out.add(label + strings.ReplaceAll(text, "\n", "\n    ")) {
			shown++
			continue
		}
		if shown == 0 {
			start := max(offset, 1)
			n := out.addText(label, text)
			out.tail(fmt.Sprintf(unit.cut, b.Number, start, start+n-1, utf8.RuneCountInString(b.Text), b.Number, start+n))
			return
		}
		break
	}
	if shown < len(blocks) {
		next := blocks[shown].Number
		out.tail(fmt.Sprintf(unit.more, blocks[0].Number, next-1, total, next))
	}
}

// fromRune is s from its character n (from one).
func fromRune(s string, n int) string {
	for i := range s {
		n--
		if n == 0 {
			return s[i:]
		}
	}
	return ""
}

// docPart shows a Word document from a paragraph, a PDF file from a page or a text file from a line, up to the number to
// when it is given (zero: to the end).
func docPart(place docPlace, arg string, from, to, offset int, out *docOut) error {
	data, name, err := readSource(place, arg, append([]string{".docx", ".pdf"}, textExts()...), officedoc.MaxFileBytes)
	if err != nil {
		return err
	}
	if lowerExt(name) != ".docx" {
		return partOther(name, data, from, to, offset, out)
	}
	doc, err := officedoc.ReadDocx(data)
	if err != nil {
		return failDoc(name, err)
	}
	blocks := upTo(doc.From(from), to)
	if len(blocks) == 0 {
		return refused("в документе %s абзацев с текстом и строк таблиц — %d, абзаца %d нет", name, len(doc.Blocks), from)
	}
	if chars := utf8.RuneCountInString(blocks[0].Text); offset > 1 && offset > chars {
		return refused("в абзаце %d документа %s символов — %d, символа %d нет", from, name, chars, offset)
	}
	out.add(fmt.Sprintf("Документ Word %s с абзаца %d из %d:", name, from, len(doc.Blocks)))
	writeBlocks(out, paragraphUnit(), blocks, len(doc.Blocks), offset)
	return nil
}

func writeSheets(out *docOut, name string, wb *officedoc.Workbook) {
	out.add(fmt.Sprintf("Книга Excel %s: листов — %d.", name, len(wb.Sheets)))
	for i, s := range wb.Sheets {
		if s.Ref == "" {
			out.add(fmt.Sprintf("%d. «%s» — пусто", i+1, nameText(s.Name)))
			continue
		}
		out.add(fmt.Sprintf("%d. «%s» — %s (строк %d, столбцов %d)", i+1, nameText(s.Name), s.Ref, s.Rows, s.Cols))
	}
}

func docSheets(place docPlace, arg string, out *docOut) error {
	data, name, err := readSource(place, arg, []string{".xlsx"}, officedoc.MaxFileBytes)
	if err != nil {
		return err
	}
	wb, err := officedoc.OpenXlsx(data)
	if err != nil {
		return failDoc(name, err)
	}
	writeSheets(out, name, wb)
	return nil
}

// cellText writes one cell: address, value, the formula and a date format when it has them. The value and the formula are cut
// to the bound of the output before they are copied, so a long text many cells share is never unfolded into one line.
func cellText(c officedoc.Cell) string {
	v := strings.ReplaceAll(strings.ReplaceAll(cutText(c.Value, docOutputLimit), "\r\n", "\n"), "\n", " / ")
	c.Formula = cutText(c.Formula, docOutputLimit)
	if v == "" {
		v = "(нет значения)"
	}
	s := c.Ref + ": " + v
	if c.Formula != "" {
		s += " [=" + c.Formula + "]"
	}
	if c.Date {
		s += " [формат даты: число дней Excel]"
	}
	return s
}

// groupRows splits cells sorted by row into rows.
func groupRows(cells []officedoc.Cell) [][]officedoc.Cell {
	var rows [][]officedoc.Cell
	for _, c := range cells {
		if n := len(rows); n > 0 && rows[n-1][0].Row == c.Row {
			rows[n-1] = append(rows[n-1], c)
			continue
		}
		rows = append(rows, []officedoc.Cell{c})
	}
	return rows
}

// rowText writes a row of cells, at most about the bound of the output: the cells past it are left out, marked as cut.
func rowText(row []officedoc.Cell) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[строка %d] ", row[0].Row)
	for i, c := range row {
		if b.Len() > docOutputLimit {
			b.WriteString(" …(обрезано)")
			break
		}
		if i > 0 {
			b.WriteString(" | ")
		}
		b.WriteString(cellText(c))
	}
	return b.String()
}

// cutText is s cut to at most limit bytes on a character boundary.
func cutText(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// writeRows writes rows and returns the number of the first row that did not fit, zero when all did.
func writeRows(out *docOut, rows [][]officedoc.Cell) int {
	for i, row := range rows {
		line := rowText(row)
		if !out.add(line) {
			if i == 0 {
				out.addText("", line)
				if len(rows) > 1 {
					return rows[1][0].Row
				}
				return 0
			}
			return row[0].Row
		}
	}
	return 0
}

func docRange(place docPlace, arg, sheetName, rangeText string, out *docOut) error {
	rng, ok := officedoc.ParseRange(rangeText)
	if !ok {
		return refused("диапазон %q не понят: пиши как A1:F40 или B7", rangeText)
	}
	data, name, err := readSource(place, arg, []string{".xlsx", ".csv", ".tsv"}, officedoc.MaxFileBytes)
	if err != nil {
		return err
	}
	if lowerExt(name) != ".xlsx" {
		return rangeTable(name, data, rng, out)
	}
	wb, err := officedoc.OpenXlsx(data)
	if err != nil {
		return failDoc(name, err)
	}
	sheet, ok := wb.Sheet(sheetName)
	if !ok {
		names := make([]string, len(wb.Sheets))
		for i, s := range wb.Sheets {
			names[i] = "«" + nameText(s.Name) + "»"
		}
		return refused("в книге %s нет листа %q; листы: %s", name, sheetName, cutText(strings.Join(names, ", "), docOutputLimit/2))
	}
	cells, err := wb.Cells(sheet, rng)
	if err != nil {
		return failDoc(name, err)
	}
	out.add(fmt.Sprintf("Лист «%s» книги %s, диапазон %s: заполненных ячеек — %d.", nameText(sheet.Name), name, rng, len(cells)))
	if len(cells) == 0 {
		out.add("В диапазоне нет заполненных ячеек.")
		return nil
	}
	if next := writeRows(out, groupRows(cells)); next > 0 {
		rest := officedoc.Range{Row1: next, Col1: rng.Col1, Row2: rng.Row2, Col2: rng.Col2}
		out.tail(fmt.Sprintf("Вывод обрезан на строке %d. Дальше — doc_range с листом «%s» и диапазоном %s.", next, nameText(sheet.Name), rest))
	}
	return nil
}

func docFind(place docPlace, arg, needle string, out *docOut) error {
	if officedoc.Normalize(needle) == "" {
		return refused("искомый текст пуст")
	}
	data, name, err := readSource(place, arg, docExts(), officedoc.MaxFileBytes)
	if err != nil {
		return err
	}
	switch lowerExt(name) {
	case ".docx", ".xlsx", ".pptx":
	default:
		return findOther(name, data, needle, out)
	}
	switch lowerExt(name) {
	case ".docx":
		doc, err := officedoc.ReadDocx(data)
		if err != nil {
			return failDoc(name, err)
		}
		found := doc.Find(needle)
		if len(found) == 0 {
			out.add(fmt.Sprintf("Не найдено: «%s» в %s.", nameText(needle), name))
			return nil
		}
		out.add(fmt.Sprintf("«%s» в %s: найдено абзацев и строк таблиц — %d.", nameText(needle), name, len(found)))
		for i, b := range found {
			if !out.add(fmt.Sprintf("[%d] %s", b.Number, strings.ReplaceAll(b.Text, "\n", "\n    "))) {
				out.tail(fmt.Sprintf("Вывод обрезан: показаны %d из %d — уточни искомый текст.", i, len(found)))
				break
			}
		}
	case ".xlsx":
		wb, err := officedoc.OpenXlsx(data)
		if err != nil {
			return failDoc(name, err)
		}
		hits, total, err := wb.Find(needle)
		if err != nil {
			return failDoc(name, err)
		}
		if total == 0 {
			out.add(fmt.Sprintf("Не найдено: «%s» в %s.", nameText(needle), name))
			return nil
		}
		out.add(fmt.Sprintf("«%s» в %s: найдено ячеек — %d.", nameText(needle), name, total))
		for i, h := range hits {
			if !out.add(fmt.Sprintf("«%s»!%s — %s", nameText(h.Sheet), cellText(h.Cell), rowText(h.Row))) {
				out.tail(fmt.Sprintf("Вывод обрезан: показаны %d из %d — уточни искомый текст.", i, total))
				return nil
			}
		}
		if total > len(hits) {
			out.tail(fmt.Sprintf("Показаны первые %d из %d — уточни искомый текст.", len(hits), total))
		}
	default:
		slides, err := officedoc.ReadPptx(data)
		if err != nil {
			return failDoc(name, err)
		}
		n := officedoc.Normalize(needle)
		var lines []string
		for _, s := range slides {
			for line := range strings.SplitSeq(s.Text, "\n") {
				if strings.Contains(officedoc.Normalize(line), n) {
					lines = append(lines, fmt.Sprintf("[слайд %d] %s", s.Number, line))
				}
			}
		}
		if len(lines) == 0 {
			out.add(fmt.Sprintf("Не найдено: «%s» в %s.", nameText(needle), name))
			return nil
		}
		out.add(fmt.Sprintf("«%s» в %s: найдено строк — %d.", nameText(needle), name, len(lines)))
		for i, line := range lines {
			if !out.add(line) {
				out.tail(fmt.Sprintf("Вывод обрезан: показаны %d из %d — уточни искомый текст.", i, len(lines)))
				break
			}
		}
	}
	return nil
}

func docFields(place docPlace, arg string, out *docOut) error {
	data, name, err := readSource(place, arg, []string{".docx"}, officedoc.MaxFileBytes)
	if err != nil {
		return err
	}
	fields, err := officedoc.DocxFields(data)
	if err != nil {
		return failDoc(name, err)
	}
	if len(fields) == 0 {
		out.add(fmt.Sprintf("В шаблоне %s нет полей вида {{название}}: заполнять нечего — собери документ из текста (doc_from_text).", name))
		return nil
	}
	out.add(fmt.Sprintf("Поля шаблона %s: %d.", name, len(fields)))
	for i, f := range fields {
		if !out.add(fmt.Sprintf("{{%s}} — %d", f.Name, f.Count)) {
			out.tail(fmt.Sprintf("Вывод обрезан: показаны %d полей из %d.", i, len(fields)))
			break
		}
	}
	return nil
}

// readValues reads the values of the fields: a JSON object whose values are strings or numbers.
func readValues(place docPlace, arg string) (map[string]string, error) {
	data, name, err := readSource(place, arg, []string{".json"}, officedoc.MaxTextSourceBytes)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))))
	dec.UseNumber()
	var raw map[string]any
	if err := dec.Decode(&raw); err != nil || raw == nil {
		return nil, refused("%s — не объект JSON вида {\"название поля\": \"значение\"}", name)
	}
	values := make(map[string]string, len(raw))
	for k, v := range raw {
		switch t := v.(type) {
		case string:
			values[strings.TrimSpace(k)] = t
		case json.Number:
			values[strings.TrimSpace(k)] = t.String()
		default:
			return nil, refused("значение поля %q в %s — не строка и не число", k, name)
		}
	}
	return values, nil
}

func docFill(place docPlace, template, valuesPath, output string, out *docOut) error {
	target, err := writeTarget(place, output, ".docx")
	if err != nil {
		return err
	}
	defer target.close()
	data, name, err := readSource(place, template, []string{".docx"}, officedoc.MaxFileBytes)
	if err != nil {
		return err
	}
	values, err := readValues(place, valuesPath)
	if err != nil {
		return err
	}
	filled, report, err := officedoc.FillDocx(data, values)
	if err != nil {
		return failDoc(name, err)
	}
	if len(report.Fields) == 0 {
		return refused("в шаблоне %s нет полей вида {{название}}: заполнять нечего — собери документ из текста (doc_from_text)", name)
	}
	if err := createNew(target, filled); err != nil {
		return err
	}
	out.add("Создан файл: " + target.shown)
	out.add(fmt.Sprintf("Заполнено полей: %d из %d.", len(report.Filled), len(report.Fields)))
	if len(report.Missing) > 0 {
		out.addList("Без значения (метка осталась в документе): ", marks(report.Missing))
	}
	if len(report.Unused) > 0 {
		unused := make([]string, len(report.Unused))
		for i, n := range report.Unused {
			unused[i] = nameText(n)
		}
		out.addList("Значения без поля в шаблоне (не использованы): ", unused)
	}
	return nil
}

func marks(names []string) []string {
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = "{{" + nameText(n) + "}}"
	}
	return out
}

func docFromText(place docPlace, source, output string, out *docOut) error {
	target, err := writeTarget(place, output, ".docx")
	if err != nil {
		return err
	}
	defer target.close()
	data, name, err := readSource(place, source, []string{".md", ".txt"}, officedoc.MaxTextSourceBytes)
	if err != nil {
		return err
	}
	var (
		packed []byte
		made   officedoc.Made
	)
	if lowerExt(name) == ".md" {
		packed, made, err = officedoc.DocxFromMarkdown(string(data))
	} else {
		packed, made, err = officedoc.DocxFromPlain(string(data))
	}
	if err != nil {
		return failDoc(name, err)
	}
	if err := createNew(target, packed); err != nil {
		return err
	}
	out.add("Создан файл: " + target.shown)
	out.add(fmt.Sprintf("Абзацев: %d, таблиц: %d. Оформление простое: шрифты, колонтитулы и печати даёт только шаблон.", made.Paragraphs, made.Tables))
	return nil
}

func docFromTable(place docPlace, source, output string, out *docOut) error {
	target, err := writeTarget(place, output, ".xlsx")
	if err != nil {
		return err
	}
	defer target.close()
	data, name, err := readSource(place, source, []string{".csv"}, officedoc.MaxTextSourceBytes)
	if err != nil {
		return err
	}
	packed, made, err := officedoc.XlsxFromCSV(data)
	if err != nil {
		return failDoc(name, err)
	}
	if err := createNew(target, packed); err != nil {
		return err
	}
	out.add("Создан файл: " + target.shown)
	out.add(fmt.Sprintf("Лист «%s», %s: строк %d (первая — заголовки), столбцов %d; числами записано ячеек — %d, остальное — текстом.", officedoc.SheetName, made.Ref, made.Rows, made.Cols, made.Numbers))
	return nil
}
