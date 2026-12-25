package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/officedoc"
)

// TestDocReplaceAndSetMakeNewFilesFromExistingOnes is the change of an existing document (O3 of 25 November): replace changes the
// text of a Word document by a pattern, in one paragraph or the whole paragraph, set writes values into the cells of a sheet from
// JSON or from CSV; the result is a new file, read back by the doc commands, and the existing file stays as it was. An edit whose
// text is not found, a cell with a formula and an existing file to write are refused with nothing made.
func TestDocReplaceAndSetMakeNewFilesFromExistingOnes(t *testing.T) {
	r := newDocRig(t)
	env := r.env("write")
	src, _, err := officedoc.DocxFromMarkdown("# Договор № 17\n\nПоставщик: ООО «Ромашка», ИНН 0123456789.\n\nСрок поставки — 10 дней.\n")
	if err != nil {
		t.Fatal(err)
	}
	r.put(t, filepath.Join(r.folder, "Договор.docx"), src)
	r.put(t, filepath.Join(r.folder, "правки.json"), []byte(`[{"find": "ООО «Ромашка»", "text": "ООО «Лютик»"}, {"block": 3, "text": "Срок поставки — 5 дней."}]`))
	code, out, errOut := doc(env, "change", "Договор.docx", "правки.json", "Договор-2.docx")
	if code != exitOK || !strings.Contains(out, "Создан файл: Договор-2.docx (в папке работы)") || !strings.Contains(out, "Правка 1: заменено мест — 1; абзацы и строки таблиц: 2.") || !strings.Contains(out, "Правка 2: текст абзаца заменён целиком") {
		t.Fatalf("replace: %d %q %s", code, out, errOut)
	}
	if code, out, _ = doc(env, "read", "Договор-2.docx"); code != exitOK || !strings.Contains(out, "[2] Поставщик: ООО «Лютик», ИНН 0123456789.") || !strings.Contains(out, "[3] Срок поставки — 5 дней.") {
		t.Fatalf("the new document: %q", out)
	}
	if b, _ := os.ReadFile(filepath.Join(r.folder, "Договор.docx")); string(b) != string(src) {
		t.Fatal("the existing document changed")
	}
	r.put(t, filepath.Join(r.folder, "нет.json"), []byte(`[{"find": "ООО «Ромашка»", "text": "x"}, {"block": 2, "find": "Иванов", "text": "x"}]`))
	if code, _, errOut = doc(env, "change", "Договор.docx", "нет.json", "Договор-3.docx"); code != exitRefused || !strings.Contains(errOut, "правка 2: текст «Иванов» не найден в абзаце 2") {
		t.Fatalf("a text not found: %d %s", code, errOut)
	}
	r.put(t, filepath.Join(r.folder, "строка.json"), []byte(`[{"block": 1, "find": "", "text": "x", "extra": 1}]`))
	if code, _, errOut = doc(env, "change", "Договор.docx", "строка.json", "Договор-3.docx"); code != exitRefused || !strings.Contains(errOut, "не список JSON") {
		t.Fatalf("an unknown field: %d %s", code, errOut)
	}
	if code, _, errOut = doc(env, "change", "Договор.docx", "правки.json", "Договор-2.docx"); code != exitRefused || !strings.Contains(errOut, "уже есть") {
		t.Fatalf("an existing file: %d %s", code, errOut)
	}
	if _, err := os.Stat(filepath.Join(r.folder, "Договор-3.docx")); err == nil {
		t.Fatal("a refused replace made a file")
	}

	r.put(t, filepath.Join(r.folder, "реестр.csv"), []byte("ИНН,Название,Сумма\n0123456789,ООО «Ромашка»,1500\n"))
	if code, _, errOut = doc(env, "from-table", "реестр.csv", "реестр.xlsx"); code != exitOK {
		t.Fatalf("from-table: %s", errOut)
	}
	r.put(t, filepath.Join(r.folder, "ячейки.json"), []byte(`{"C2": 2500, "A3": "00777", "B3": "ООО «Лютик»", "C3": "12345678901234567890"}`))
	code, out, errOut = doc(env, "change", "реестр.xlsx", "ячейки.json", "реестр-2.xlsx", "Лист1")
	if code != exitOK || !strings.Contains(out, "Лист «Лист1», A2:C3: записано ячеек — 4 (числами 1, текстом 3, очищено 0)") {
		t.Fatalf("set from JSON: %d %q %s", code, out, errOut)
	}
	if code, out, _ = doc(env, "range", "реестр-2.xlsx", "Лист1", "A1:C3"); code != exitOK || !strings.Contains(out, "C2: 2500") || !strings.Contains(out, "A3: 00777") || !strings.Contains(out, "C3: 12345678901234567890") || !strings.Contains(out, "A2: 0123456789") {
		t.Fatalf("the written cells: %q", out)
	}
	r.put(t, filepath.Join(r.folder, "строки.csv"), []byte("1,,x\n"))
	if code, out, errOut = doc(env, "change", "реестр-2.xlsx", "строки.csv", "реестр-3.xlsx", "Лист1", "B4"); code != exitOK || !strings.Contains(out, "B4:D4: записано ячеек — 2") {
		t.Fatalf("set from CSV: %d %q %s", code, out, errOut)
	}
	if code, _, errOut = doc(env, "change", "реестр-2.xlsx", "строки.csv", "реестр-4.xlsx", "Лист1"); code != exitRefused || !strings.Contains(errOut, "нужна ячейка") {
		t.Fatalf("CSV without a start: %d %s", code, errOut)
	}
	if code, _, errOut = doc(env, "change", "реестр-2.xlsx", "ячейки.json", "реестр-4.xlsx", "Итог"); code != exitRefused || !strings.Contains(errOut, "нет листа") || !strings.Contains(errOut, "«Лист1»") {
		t.Fatalf("no sheet: %d %s", code, errOut)
	}
	r.put(t, filepath.Join(r.folder, "адрес.json"), []byte(`{"A1:B2": "x"}`))
	if code, _, errOut = doc(env, "change", "реестр-2.xlsx", "адрес.json", "реестр-4.xlsx", "Лист1"); code != exitRefused || !strings.Contains(errOut, "не понят") {
		t.Fatalf("a range as an address: %d %s", code, errOut)
	}
	if code, _, errOut = doc(env, "change", "реестр-2.xlsx", "ячейки.json", "реестр-4.xlsx"); code != exitRefused || !strings.Contains(errOut, "назови лист") {
		t.Fatalf("a workbook without a sheet: %d %s", code, errOut)
	}
	if code, _, errOut = doc(env, "change", "Договор.docx", "правки.json", "Договор-3.docx", "Лист1"); code != exitRefused || !strings.Contains(errOut, "только для книги .xlsx") {
		t.Fatalf("a document with a sheet: %d %s", code, errOut)
	}
	if code, _, errOut = doc(env, "change", "реестр.csv", "ячейки.json", "реестр-4.csv"); code != exitRefused || !strings.Contains(errOut, "только файлы .docx и .xlsx") {
		t.Fatalf("another kind of file: %d %s", code, errOut)
	}
	for _, p := range []string{"реестр-4.xlsx", "Договор-3.docx", "реестр-4.csv"} {
		if _, err := os.Stat(filepath.Join(r.folder, p)); err == nil {
			t.Fatalf("a refused change made %s", p)
		}
	}
}

// TestADocRoleWithoutAFolderWorksInTheAreaOfItsTurn is D-179 item 6 as O3 of 25 November changed it: a role without the work folder
// reads the file a person attached in the area of its turn, by the path from the root of the area or by the full path, and makes new
// files there, a changed copy of the attached one among them; a path out of the area, into the folder among them, is refused.
func TestADocRoleWithoutAFolderWorksInTheAreaOfItsTurn(t *testing.T) {
	r := newDocRig(t)
	env := r.env("none")
	src, _, err := officedoc.DocxFromMarkdown("# Договор\n\nПоставщик: ООО «Ромашка».\n")
	if err != nil {
		t.Fatal(err)
	}
	r.put(t, filepath.Join(r.turn, "attachments", "f-1-Договор.docx"), src)
	r.put(t, filepath.Join(r.folder, "чужой.docx"), src)
	if code, out, errOut := doc(env, "read", "attachments/f-1-Договор.docx"); code != exitOK || !strings.Contains(out, "[2] Поставщик: ООО «Ромашка».") {
		t.Fatalf("the attached file from the root of the area: %d %q %s", code, out, errOut)
	}
	r.put(t, filepath.Join(r.turn, "правки.json"), []byte(`[{"find": "Ромашка", "text": "Лютик"}]`))
	code, out, errOut := doc(env, "change", filepath.Join(r.turn, "attachments", "f-1-Договор.docx"), "правки.json", "Договор-исправленный.docx")
	if code != exitOK || !strings.Contains(out, "Создан файл: "+filepath.Join(r.turn, "Договор-исправленный.docx")+"\n") {
		t.Fatalf("a changed copy in the area: %d %q %s", code, out, errOut)
	}
	if code, out, _ = doc(env, "read", "Договор-исправленный.docx"); code != exitOK || !strings.Contains(out, "ООО «Лютик»") {
		t.Fatalf("the new file: %q", out)
	}
	r.put(t, filepath.Join(r.turn, "таблица.csv"), []byte("a,b\n1,2\n"))
	if code, _, errOut = doc(env, "from-table", "таблица.csv", "таблица.xlsx"); code != exitOK {
		t.Fatalf("a new workbook in the area: %s", errOut)
	}
	if _, err := os.Stat(filepath.Join(r.turn, "таблица.xlsx")); err != nil {
		t.Fatalf("the workbook is not in the area: %v", err)
	}
	for name, args := range map[string][]string{
		"read the folder by its full path": {"read", filepath.Join(r.folder, "чужой.docx")},
		"read out of the area":             {"read", "../Папка работы/чужой.docx"},
		"write into the folder":            {"change", "attachments/f-1-Договор.docx", "правки.json", filepath.Join(r.folder, "новый.docx")},
		"write out of the area":            {"from-table", "таблица.csv", "../outside/новая.xlsx"},
	} {
		if code, _, errOut := doc(env, args...); code != exitRefused || !strings.Contains(errOut, "за пределы") {
			t.Errorf("%s: %d %s", name, code, errOut)
		}
	}
	for _, p := range []string{filepath.Join(r.folder, "новый.docx"), filepath.Join(r.outside, "новая.xlsx")} {
		if _, err := os.Lstat(p); err == nil {
			t.Fatalf("%s was created", p)
		}
	}
}

// TestDocChangeTakesTheChangesInItsArgument is the review r5, finding 9: a role without a shell, and without the folder, cannot write
// a file of changes, so the changes are JSON in the argument itself — a list of edits for a document, an object of cells for a
// workbook; a file stays the second way. A cell a formula or a merge owns is refused by its address.
func TestDocChangeTakesTheChangesInItsArgument(t *testing.T) {
	r := newDocRig(t)
	env := r.env("none")
	src, _, err := officedoc.DocxFromMarkdown("# Договор\n\nПоставщик: ООО «Ромашка».\n")
	if err != nil {
		t.Fatal(err)
	}
	r.put(t, filepath.Join(r.turn, "attachments", "f-1-Договор.docx"), src)
	code, out, errOut := doc(env, "change", "attachments/f-1-Договор.docx", ` [{"find": "Ромашка", "text": "Лютик"}, {"block": 1, "text": "Договор № 18"}]`, "итог.docx")
	if code != exitOK || !strings.Contains(out, "Правка 1: заменено мест — 1") || !strings.Contains(out, "Правка 2: текст абзаца заменён целиком") {
		t.Fatalf("edits in the argument: %d %q %s", code, out, errOut)
	}
	if code, out, _ = doc(env, "read", "итог.docx"); code != exitOK || !strings.Contains(out, "[1] # Договор № 18") || !strings.Contains(out, "ООО «Лютик»") {
		t.Fatalf("the new document: %q", out)
	}
	if code, _, errOut = doc(env, "change", "attachments/f-1-Договор.docx", `[{"find": "Ромашка"}]`, "итог-2.docx"); code != exitRefused || !strings.Contains(errOut, "нет поля text") || !strings.Contains(errOut, "правки из аргумента") {
		t.Fatalf("an edit without text in the argument: %d %s", code, errOut)
	}
	book, _, err := officedoc.XlsxFromCSV([]byte("ИНН,Сумма\n0123456789,1500\n"))
	if err != nil {
		t.Fatal(err)
	}
	r.put(t, filepath.Join(r.turn, "attachments", "f-2-реестр.xlsx"), book)
	code, out, errOut = doc(env, "change", "attachments/f-2-реестр.xlsx", `{"B2": 2500, "A3": "00777"}`, "реестр.xlsx", "Лист1")
	if code != exitOK || !strings.Contains(out, "записано ячеек — 2 (числами 1, текстом 1") {
		t.Fatalf("cells in the argument: %d %q %s", code, out, errOut)
	}
	if code, out, _ = doc(env, "range", "реестр.xlsx", "Лист1", "A1:B3"); code != exitOK || !strings.Contains(out, "B2: 2500") || !strings.Contains(out, "A3: 00777") {
		t.Fatalf("the written cells: %q", out)
	}
	if code, _, errOut = doc(env, "change", "attachments/f-2-реестр.xlsx", `{"B2": 1}`, "реестр-2.xlsx", "Лист1", "A1"); code != exitRefused || !strings.Contains(errOut, "только для .csv") {
		t.Fatalf("a start with cells in the argument: %d %s", code, errOut)
	}
}

// TestDocKeepsOutOfTheNotesOfWorksAndTheProtectedPlaces is the review r6, new finding 3: the doc commands follow the policy of the
// protected paths of a work. The notes of works (.breans at any depth, .git/breans) are neither read nor written, in the folder and in
// the area of the turn; the configuration of the CLIs and the editor is read and not written; .git stays closed as a secret name.
func TestDocKeepsOutOfTheNotesOfWorksAndTheProtectedPlaces(t *testing.T) {
	r := newDocRig(t)
	env := r.env("write")
	note := []byte("# Заметка работы\n\nслужебный текст\n")
	docx, _, err := officedoc.DocxFromMarkdown("# Документ\n")
	if err != nil {
		t.Fatal(err)
	}
	r.put(t, filepath.Join(r.folder, ".breans", "work-1.md"), note)
	r.put(t, filepath.Join(r.folder, ".breans", "work-1.docx"), docx)
	r.put(t, filepath.Join(r.folder, "Проект", ".BREANS", "work-2.md"), note)
	r.put(t, filepath.Join(r.folder, ".git", "breans", "work-3.md"), note)
	r.put(t, filepath.Join(r.folder, ".claude", "заметки.md"), note)
	r.put(t, filepath.Join(r.turn, ".breans", "work-4.md"), note)
	r.put(t, filepath.Join(r.folder, "текст.md"), note)
	for name, args := range map[string][]string{
		"a note in the folder":               {"read", ".breans/work-1.md"},
		"a document among the notes":         {"read", ".breans/work-1.docx"},
		"a note deeper, in another case":     {"read", "Проект/.BREANS/work-2.md"},
		"a note in the area of the turn":     {"read", filepath.Join(r.turn, ".breans", "work-4.md")},
		"a note searched":                    {"find", ".breans/work-1.md", "служебный"},
		"a new file among the notes":         {"from-text", "текст.md", ".breans/новый.docx"},
		"a changed copy among the notes":     {"change", ".breans/work-1.docx", `[{"find": "Документ", "text": "x"}]`, ".breans/копия.docx"},
		"a new file in the configuration":    {"from-text", "текст.md", ".claude/новый.docx"},
		"a new file in nested configuration": {"from-text", "текст.md", "Проект/.vscode/новый.docx"},
	} {
		if err := os.MkdirAll(filepath.Join(r.folder, "Проект", ".vscode"), 0o755); err != nil {
			t.Fatal(err)
		}
		code, out, errOut := doc(env, args...)
		if code != exitRefused || out != "" || strings.Contains(errOut, "служебный текст") {
			t.Errorf("%s: %d %q %s", name, code, out, errOut)
		}
	}
	if code, _, errOut := doc(env, "read", ".git/breans/work-3.md"); code != exitRefused || !strings.Contains(errOut, "похоже на секрет") {
		t.Errorf("a note under .git: %d %s", code, errOut)
	}
	// The configuration is read, as a turn reads it; an ordinary file is read and written.
	if code, out, errOut := doc(env, "read", ".claude/заметки.md"); code != exitOK || !strings.Contains(out, "служебный текст") {
		t.Errorf("the configuration is not read: %d %s", code, errOut)
	}
	if code, _, errOut := doc(env, "from-text", "текст.md", "новый.docx"); code != exitOK {
		t.Errorf("an ordinary file: %s", errOut)
	}
	for _, p := range []string{".breans/новый.docx", ".breans/копия.docx", ".claude/новый.docx", "Проект/.vscode/новый.docx"} {
		if _, err := os.Lstat(filepath.Join(r.folder, p)); err == nil {
			t.Errorf("%s was created", p)
		}
	}
}
