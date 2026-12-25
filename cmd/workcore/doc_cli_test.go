package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/officedoc"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/roletoolexec"
)

// docRig is a work folder, the area of a turn and a directory outside both, with links resolved.
type docRig struct {
	folder, turn, outside string
}

func newDocRig(t *testing.T) docRig {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r := docRig{folder: filepath.Join(root, "Папка работы"), turn: filepath.Join(root, "turn"), outside: filepath.Join(root, "outside")}
	for _, d := range []string{r.folder, r.turn, r.outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

// env is the environment a tool of a role gets for the given mode.
func (r docRig) env(mode string) docEnv {
	vars := map[string]string{roletoolexec.EnvFolderMode: mode, roletoolexec.EnvWorkFolder: r.folder, roletoolexec.EnvTurnDir: r.turn}
	return docEnv{
		lookup: func(k string) (string, bool) { v, ok := vars[k]; return v, ok },
		getwd:  func() (string, error) { return r.outside, nil },
	}
}

func (r docRig) put(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func doc(env docEnv, args ...string) (code int, stdout, stderr string) {
	var out, errOut bytes.Buffer
	code = runDoc(args, &out, &errOut, env)
	return code, out.String(), errOut.String()
}

func TestDocMakesAndReadsDocumentsInTheWorkFolder(t *testing.T) {
	r := newDocRig(t)
	env := r.env("write")
	r.put(t, filepath.Join(r.folder, "Черновики", "договор.md"), []byte("# Договор\n\nКлиент: {{ФИО}}, ИНН {{ИНН}}.\n\n| Поле | Значение |\n|---|---|\n| Счёт | {{Счёт}} |\n"))
	code, out, errOut := doc(env, "from-text", "Черновики/договор.md", "Шаблоны.docx")
	if code != exitOK || !strings.Contains(out, "Создан файл: Шаблоны.docx (в папке работы)") || errOut != "" {
		t.Fatalf("from-text: %d %q %q", code, out, errOut)
	}
	code, out, _ = doc(env, "read", "Шаблоны.docx")
	if code != exitOK || !strings.Contains(out, "[1] # Договор\n[2] Клиент: {{ФИО}}, ИНН {{ИНН}}.\n[3] | Поле | Значение |\n[4] | Счёт | {{Счёт}} |\n") {
		t.Fatalf("read: %d %s", code, out)
	}
	code, out, _ = doc(env, "fields", "Шаблоны.docx")
	if code != exitOK || !strings.Contains(out, "{{ФИО}} — 1") || !strings.Contains(out, "{{Счёт}} — 1") {
		t.Fatalf("fields: %s", out)
	}
	values, _ := json.Marshal(map[string]any{"ФИО": "Иванов И. И.", "ИНН": json.Number("7701234567"), "Город": "Москва"})
	r.put(t, filepath.Join(r.folder, "значения.json"), values)
	code, out, _ = doc(env, "fill", "Шаблоны.docx", "значения.json", "Договор Иванова.docx")
	if code != exitOK || !strings.Contains(out, "Заполнено полей: 2 из 3.") || !strings.Contains(out, "Без значения (метка осталась в документе): {{Счёт}}") || !strings.Contains(out, "не использованы): Город") {
		t.Fatalf("fill: %d %s", code, out)
	}
	code, out, _ = doc(env, "find", "Договор Иванова.docx", "иванов  и. и.")
	if code != exitOK || !strings.Contains(out, "[2] Клиент: Иванов И. И., ИНН 7701234567.") {
		t.Fatalf("find: %s", out)
	}
	code, out, _ = doc(env, "find", "Договор Иванова.docx", "Петров")
	if code != exitOK || !strings.Contains(out, "Не найдено") {
		t.Fatalf("find nothing: %s", out)
	}

	r.put(t, filepath.Join(r.folder, "реестр.csv"), []byte("ИНН,Счёт,Сумма\n0123456789,40702810000000000001,1500.50\n7701234567,123,7\n"))
	code, out, _ = doc(env, "from-table", "реестр.csv", "Реестр контрагентов.xlsx")
	if code != exitOK || !strings.Contains(out, "Лист «Лист1», A1:C3") {
		t.Fatalf("from-table: %d %s", code, out)
	}
	code, out, _ = doc(env, "sheets", "Реестр контрагентов.xlsx")
	if code != exitOK || !strings.Contains(out, "1. «Лист1» — A1:C3 (строк 3, столбцов 3)") {
		t.Fatalf("sheets: %s", out)
	}
	code, out, _ = doc(env, "range", "Реестр контрагентов.xlsx", "«Лист1»", "A2:C2")
	if code != exitOK || !strings.Contains(out, "[строка 2] A2: 0123456789 | B2: 40702810000000000001 | C2: 1500.50") {
		t.Fatalf("range: %s", out)
	}
	code, out, _ = doc(env, "find", "Реестр контрагентов.xlsx", "0123456789")
	if code != exitOK || !strings.Contains(out, "«Лист1»!A2: 0123456789 — [строка 2]") {
		t.Fatalf("find xlsx: %s", out)
	}
	code, out, _ = doc(env, "read", "Реестр контрагентов.xlsx")
	if code != exitOK || !strings.Contains(out, "Начало листа «Лист1»") || !strings.Contains(out, "[строка 3] A3: 7701234567 | B3: 123 | C3: 7") {
		t.Fatalf("read xlsx: %s", out)
	}
	if code, _, errOut := doc(env, "range", "Реестр контрагентов.xlsx", "Нет", "A1"); code != exitRefused || !strings.Contains(errOut, "листы: «Лист1»") {
		t.Fatalf("no sheet: %d %s", code, errOut)
	}
}

func TestDocLongOutputSaysHowToReadOn(t *testing.T) {
	r := newDocRig(t)
	env := r.env("write")
	var src strings.Builder
	for i := 1; i <= 2000; i++ {
		fmt.Fprintf(&src, "Абзац номер %d с достаточно длинным текстом, чтобы вывод не поместился целиком.\n\n", i)
	}
	r.put(t, filepath.Join(r.folder, "long.md"), []byte(src.String()))
	if code, _, _ := doc(env, "from-text", "long.md", "long.docx"); code != exitOK {
		t.Fatal("from-text")
	}
	code, out, _ := doc(env, "read", "long.docx")
	if code != exitOK || len(out) > docOutputLimit {
		t.Fatalf("read: %d, %d bytes", code, len(out))
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	last := lines[len(lines)-1]
	var from int
	if _, err := fmt.Sscanf(last[strings.Index(last, "from=")+len("from="):], "%d", &from); err != nil || !strings.Contains(last, "Дальше — doc_part") {
		t.Fatalf("last line %q", last)
	}
	code, out, _ = doc(env, "part", "long.docx", fmt.Sprint(from))
	if code != exitOK || !strings.Contains(out, fmt.Sprintf("[%d] Абзац номер %d ", from, from)) {
		t.Fatalf("part %d: %s", from, out[:200])
	}
	if code, _, errOut := doc(env, "part", "long.docx", "9999"); code != exitRefused || !strings.Contains(errOut, "абзаца 9999 нет") {
		t.Fatalf("part past the end: %d %s", code, errOut)
	}
}

func TestDocRefusesEverythingOutsideItsPlaces(t *testing.T) {
	r := newDocRig(t)
	md := []byte("# Текст\n")
	r.put(t, filepath.Join(r.folder, "a.md"), md)
	r.put(t, filepath.Join(r.turn, "attachments", "вложение.md"), md)
	r.put(t, filepath.Join(r.outside, "secret.md"), md)
	data, _, err := officedoc.DocxFromMarkdown("# Документ\n")
	if err != nil {
		t.Fatal(err)
	}
	r.put(t, filepath.Join(r.folder, "есть.docx"), data)
	r.put(t, filepath.Join(r.outside, "чужой.docx"), data)
	r.put(t, filepath.Join(r.folder, ".env.docx"), data)
	r.put(t, filepath.Join(r.folder, "a.txt.doc"), data)
	if err := os.Symlink(filepath.Join(r.outside, "чужой.docx"), filepath.Join(r.folder, "ссылка.docx")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(r.outside, filepath.Join(r.folder, "наружу")); err != nil {
		t.Fatal(err)
	}
	attached := filepath.Join(r.turn, "attachments", "вложение.md")
	turnOut := filepath.Join(r.turn, "итог.docx")

	refusals := []struct {
		name, mode string
		args       []string
		says       string
	}{
		{"dot-dot", "write", []string{"read", "../outside/чужой.docx"}, "за пределы"},
		{"absolute outside", "write", []string{"read", filepath.Join(r.outside, "чужой.docx")}, "за пределы"},
		{"link to a file outside", "write", []string{"read", "ссылка.docx"}, "за пределы"},
		{"link to a directory outside", "write", []string{"read", "наружу/чужой.docx"}, "за пределы"},
		{"write through a link outside", "write", []string{"from-text", "a.md", "наружу/новый.docx"}, "за пределы"},
		{"write with dot-dot", "write", []string{"from-text", "a.md", "../outside/новый.docx"}, "за пределы"},
		{"overwrite", "write", []string{"from-text", "a.md", "есть.docx"}, "уже есть"},
		{"foreign extension to read", "write", []string{"read", "a.txt.doc"}, "только файлы"},
		{"foreign extension to write", "write", []string{"from-text", "a.md", "новый.doc"}, "только .docx"},
		{"xlsx from text", "write", []string{"from-text", "a.md", "новый.xlsx"}, "только .docx"},
		{"secret name to read", "write", []string{"read", ".env.docx"}, "похоже на секрет"},
		{"secret name to write", "write", []string{"from-text", "a.md", "credentials.docx"}, "похоже на секрет"},
		{"missing directory", "write", []string{"from-text", "a.md", "нет/новый.docx"}, "каталога"},
		{"read role writes the folder", "read", []string{"from-text", "a.md", "новый.docx"}, "роль не меняет файлы папки работы"},
		{"read role writes the folder by full path", "read", []string{"from-text", "a.md", filepath.Join(r.folder, "новый.docx")}, "роль не меняет файлы папки работы"},
		{"none role reads the folder", "none", []string{"read", "есть.docx"}, "файл не найден"},
		{"none role reads out of the area", "none", []string{"read", "../Папка работы/есть.docx"}, "за пределы"},
		{"none role writes out of the area", "none", []string{"from-text", attached, "../Папка работы/новый.docx"}, "за пределы"},
		{"none role reads the folder by full path", "none", []string{"read", filepath.Join(r.folder, "есть.docx")}, "за пределы"},
	}
	for _, c := range refusals {
		code, out, errOut := doc(r.env(c.mode), c.args...)
		if code != exitRefused || out != "" || !strings.Contains(errOut, c.says) || strings.Count(strings.TrimSpace(errOut), "\n") != 0 {
			t.Errorf("%s: code %d, out %q, err %q", c.name, code, out, errOut)
		}
	}
	for _, p := range []string{filepath.Join(r.outside, "новый.docx"), filepath.Join(r.folder, "новый.docx"), filepath.Join(r.folder, "новый.doc")} {
		if _, err := os.Lstat(p); err == nil {
			t.Fatalf("%s was created", p)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(r.folder, "есть.docx")); !bytes.Equal(b, data) {
		t.Fatal("an existing file was changed")
	}

	// What is allowed: a read role reads the folder and writes the turn area; any role reads and writes the turn area.
	if code, _, errOut := doc(r.env("read"), "from-text", "a.md", turnOut); code != exitOK {
		t.Fatalf("read role into the turn area: %s", errOut)
	}
	if code, out, errOut := doc(r.env("none"), "read", turnOut); code != exitOK || !strings.Contains(out, "[1] # Текст") {
		t.Fatalf("none role reads the turn area: %s %s", out, errOut)
	}
	if code, _, errOut := doc(r.env("none"), "from-text", attached, filepath.Join(r.turn, "второй.docx")); code != exitOK {
		t.Fatalf("none role writes the turn area: %s", errOut)
	}
	// An unknown mode and wrong arguments.
	if code, _, _ := doc(r.env("all"), "read", "есть.docx"); code != exitRefused {
		t.Fatal("an unknown mode was taken")
	}
	if code, _, _ := doc(r.env("write"), "read"); code != exitUsage {
		t.Fatal("a missing argument")
	}
	if code, _, _ := doc(r.env("write"), "edit", "есть.docx"); code != exitUsage {
		t.Fatal("an unknown subcommand")
	}
}

func TestDocWithoutTheEnvironmentWorksInTheCurrentDirectory(t *testing.T) {
	r := newDocRig(t)
	r.put(t, filepath.Join(r.outside, "t.txt"), []byte("Первый абзац\n\nВторой"))
	env := docEnv{lookup: func(string) (string, bool) { return "", false }, getwd: func() (string, error) { return r.outside, nil }}
	code, out, errOut := doc(env, "from-text", "t.txt", "t.docx")
	if code != exitOK || !strings.Contains(errOut, "вне инструмента роли") || strings.Count(errOut, "\n") != 1 || !strings.Contains(out, "Абзацев: 2") {
		t.Fatalf("manual: %d %q %q", code, out, errOut)
	}
	if _, err := os.Stat(filepath.Join(r.outside, "t.docx")); err != nil {
		t.Fatal(err)
	}
}
