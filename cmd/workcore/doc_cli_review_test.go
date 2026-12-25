package main

import (
	"archive/zip"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/officedoc"
)

// The fixes of the review r4 of the command "workcore doc" (D-179): the numbers in the names of the tests are its findings.

func docxOf(t *testing.T, md string) []byte {
	t.Helper()
	data, _, err := officedoc.DocxFromMarkdown(md)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// TestDocOpensFilesBelowItsPinnedPlaces is finding 1: a parent directory swapped for a link after the checks leads nowhere, a
// file with a second hard link is not read, and a link inside the place still works.
func TestDocOpensFilesBelowItsPinnedPlaces(t *testing.T) {
	r := newDocRig(t)
	env := r.env("write")
	r.put(t, filepath.Join(r.folder, "Шаблоны", "договор.docx"), docxOf(t, "# Свой\n"))
	r.put(t, filepath.Join(r.outside, "Шаблоны", "договор.docx"), docxOf(t, "# Чужой\n"))
	r.put(t, filepath.Join(r.folder, "a.md"), []byte("# Текст\n"))
	defer func() { docBeforeOpen = func(string) {} }()
	swap := func(dir string) {
		if err := os.Rename(dir, dir+".было"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(r.outside, filepath.Base(dir)), dir); err != nil {
			t.Fatal(err)
		}
	}
	restore := func(dir string) {
		_ = os.Remove(dir)
		if err := os.Rename(dir+".было", dir); err != nil {
			t.Fatal(err)
		}
	}
	templates := filepath.Join(r.folder, "Шаблоны")
	docBeforeOpen = func(string) { swap(templates) }
	code, out, errOut := doc(env, "read", "Шаблоны/договор.docx")
	if code != exitRefused || strings.Contains(out, "Чужой") || !strings.Contains(errOut, "изменился во время проверки") {
		t.Fatalf("read through a swapped parent: %d %q %q", code, out, errOut)
	}
	restore(templates)
	docBeforeOpen = func(string) { swap(templates) }
	code, _, errOut = doc(env, "from-text", "a.md", "Шаблоны/новый.docx")
	if code != exitRefused || !strings.Contains(errOut, "изменился во время проверки") {
		t.Fatalf("create through a swapped parent: %d %q", code, errOut)
	}
	if _, err := os.Lstat(filepath.Join(r.outside, "Шаблоны", "новый.docx")); err == nil {
		t.Fatal("a file was created outside")
	}
	restore(templates)
	docBeforeOpen = func(string) {}

	// A second hard link, here from outside the place, makes the file unreadable.
	r.put(t, filepath.Join(r.outside, "секрет.docx"), docxOf(t, "# Секрет\n"))
	if err := os.Link(filepath.Join(r.outside, "секрет.docx"), filepath.Join(r.folder, "копия.docx")); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := doc(env, "read", "копия.docx"); code != exitRefused || strings.Contains(out, "Секрет") || !strings.Contains(errOut, "несколько жёстких ссылок") {
		t.Fatalf("a hard link: %d %q %q", code, out, errOut)
	}

	// A link inside the place leads to a directory inside it: read and create through it as before.
	if err := os.Symlink(templates, filepath.Join(r.folder, "ссылка")); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := doc(env, "read", "ссылка/договор.docx"); code != exitOK || !strings.Contains(out, "[1] # Свой") {
		t.Fatalf("read through a link inside: %d %q %q", code, out, errOut)
	}
	if code, out, errOut := doc(env, "from-text", "a.md", "ссылка/через-ссылку.docx"); code != exitOK || !strings.Contains(out, "Создан файл: Шаблоны/через-ссылку.docx (в папке работы)") {
		t.Fatalf("create through a link inside: %d %q %q", code, out, errOut)
	}
	// A link as the new file is never followed.
	if err := os.Symlink(filepath.Join(r.outside, "цель.docx"), filepath.Join(r.folder, "висячая.docx")); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := doc(env, "from-text", "a.md", "висячая.docx"); code != exitRefused {
		t.Fatal("a dangling link was written through")
	}
	if _, err := os.Lstat(filepath.Join(r.outside, "цель.docx")); err == nil {
		t.Fatal("the target of a link was created")
	}
}

// TestDocReadNamesTheRangeOfASparseSheet is finding 9: a sheet whose cells all lie right of the preview does not break doc read.
func TestDocReadNamesTheRangeOfASparseSheet(t *testing.T) {
	r := newDocRig(t)
	env := r.env("write")
	r.put(t, filepath.Join(r.folder, "s.csv"), []byte(strings.Repeat(",", 20)+"u"+strings.Repeat(",", 20)+"ao\n"))
	if code, _, errOut := doc(env, "from-table", "s.csv", "s.xlsx"); code != exitOK {
		t.Fatal(errOut)
	}
	code, out, errOut := doc(env, "read", "s.xlsx")
	if code != exitOK || !strings.Contains(out, "В столбцах A–T листа «Лист1» нет заполненных ячеек; лист занимает U1:AO1.") || !strings.Contains(out, "doc_range с листом «Лист1» и диапазоном внутри U1:AO1 (например U1:AN1)") {
		t.Fatalf("sparse: %d %q %q", code, out, errOut)
	}
}

// TestDocPartReadsALongParagraphToItsEnd is finding 10: a paragraph longer than the output is read in pieces from the character
// the last line names, and nothing of it is lost; a long list of empty fields says it is cut and how long it is.
func TestDocPartReadsALongParagraphToItsEnd(t *testing.T) {
	r := newDocRig(t)
	env := r.env("write")
	var para strings.Builder
	for i := 0; para.Len() < 100_000; i++ {
		fmt.Fprintf(&para, "слово%d ", i)
	}
	text := strings.TrimSpace(para.String())
	r.put(t, filepath.Join(r.folder, "long.txt"), []byte("Короткий абзац\n\n"+text+"\n\nПоследний"))
	if code, _, errOut := doc(env, "from-text", "long.txt", "long.docx"); code != exitOK {
		t.Fatal(errOut)
	}
	code, out, _ := doc(env, "part", "long.docx", "2")
	var got strings.Builder
	for round := 0; ; round++ {
		if code != exitOK || len(out) > docOutputLimit || round > 20 {
			t.Fatalf("round %d: %d, %d bytes", round, code, len(out))
		}
		lines := strings.Split(strings.TrimSpace(out), "\n")
		piece := lines[1]
		piece = piece[strings.Index(piece, "] ")+2:]
		last := lines[len(lines)-1]
		if !strings.Contains(last, "показан не полностью") {
			got.WriteString(piece)
			break
		}
		got.WriteString(strings.TrimSuffix(piece, " …(обрезано)"))
		_, tail, _ := strings.CutLast(last, "offset=")
		offset, err := strconv.Atoi(strings.TrimSuffix(tail, "."))
		if err != nil {
			t.Fatalf("last line %q", last)
		}
		code, out, _ = doc(env, "part", "long.docx", "2", strconv.Itoa(offset))
		if !strings.Contains(out, fmt.Sprintf("[2, с символа %d] ", offset)) {
			t.Fatalf("part from %d: %.200s", offset, out)
		}
	}
	if got.String() != text {
		t.Fatalf("the paragraph read in pieces differs: %d of %d bytes", got.Len(), len(text))
	}
	if code, _, errOut := doc(env, "part", "long.docx", "1", "999999"); code != exitRefused || !strings.Contains(errOut, "символа 999999 нет") {
		t.Fatalf("an offset past the end: %d %s", code, errOut)
	}
	if code, _, _ := doc(env, "part", "long.docx", "1", "0"); code != exitRefused {
		t.Fatal("offset 0 was taken")
	}

	var tpl strings.Builder
	for i := range 3000 {
		fmt.Fprintf(&tpl, "{{Поле с довольно длинным названием номер %d}}\n\n", i)
	}
	r.put(t, filepath.Join(r.folder, "fields.md"), []byte(tpl.String()))
	r.put(t, filepath.Join(r.folder, "empty.json"), []byte("{}"))
	if code, _, errOut := doc(env, "from-text", "fields.md", "fields.docx"); code != exitOK {
		t.Fatal(errOut)
	}
	code, out, errOut := doc(env, "fill", "fields.docx", "empty.json", "filled.docx")
	if code != exitOK || len(out) > docOutputLimit || !strings.Contains(out, "Без значения (метка осталась в документе): {{Поле") || !strings.Contains(out, "список обрезан: показано") || !strings.Contains(out, "из 3000") {
		t.Fatalf("fill with many empty fields: %d %d bytes %.300q %q", code, len(out), out, errOut)
	}
}

// TestDocMessagesNameNoPathOfTheComputerAndNoControls is finding 11: a failed creation names the path as the agent did, without
// the path of the computer; the text and the names of a document reach the output without control characters.
func TestDocMessagesNameNoPathOfTheComputerAndNoControls(t *testing.T) {
	r := newDocRig(t)
	env := r.env("write")
	r.put(t, filepath.Join(r.folder, "a.md"), []byte("# Текст \u009b31m красный \u202eобратный\n"))
	if os.Geteuid() != 0 {
		ro := filepath.Join(r.folder, "только-чтение")
		if err := os.Mkdir(ro, 0o500); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = os.Chmod(ro, 0o700) }()
		code, _, errOut := doc(env, "from-text", "a.md", "только-чтение/новый.docx")
		if code != exitFailure || !strings.Contains(errOut, "файл только-чтение/новый.docx не создан: нет прав") || strings.Contains(errOut, r.folder) {
			t.Fatalf("a refused creation: %d %q", code, errOut)
		}
	}
	name := "имя\x1b[31m\x07.docx"
	code, out, errOut := doc(env, "from-text", "a.md", name)
	if code != exitOK || strings.ContainsAny(out, "\x1b\x07") {
		t.Fatalf("a name with controls: %d %q %q", code, out, errOut)
	}
	code, out, _ = doc(env, "read", name)
	if code != exitOK || strings.ContainsAny(out, "\x1b\x07\u009b\u202e") || !strings.Contains(out, "31m красный обратный") {
		t.Fatalf("read: %d %q", code, out)
	}
	if _, _, errOut := doc(env, "read", "нет\x1b[2J.docx"); strings.ContainsRune(errOut, 0x1b) {
		t.Fatalf("a refusal carries ESC: %q", errOut)
	}

	// A sheet whose name holds a C1 control (CSI) is named without it.
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range map[string]string{
		"xl/workbook.xml":          "<workbook xmlns=\"http://schemas.openxmlformats.org/spreadsheetml/2006/main\"><sheets><sheet name=\"Лист\u009b2J\" sheetId=\"1\"/></sheets></workbook>",
		"xl/worksheets/sheet1.xml": "<worksheet xmlns=\"http://schemas.openxmlformats.org/spreadsheetml/2006/main\"><sheetData><row r=\"1\"><c r=\"A1\" t=\"inlineStr\"><is><t>x\u009by</t></is></c></row></sheetData></worksheet>",
	} {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(content))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	r.put(t, filepath.Join(r.folder, "c1.xlsx"), buf.Bytes())
	code, out, _ = doc(env, "read", "c1.xlsx")
	if code != exitOK || strings.ContainsRune(out, 0x9b) || !strings.Contains(out, "«Лист2J»") || !strings.Contains(out, "A1: xy") {
		t.Fatalf("a sheet name with CSI: %d %q", code, out)
	}
}
