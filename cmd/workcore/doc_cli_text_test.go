package main

import (
	"bytes"
	"compress/zlib"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/text/encoding/charmap"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/officedoc"
)

// testPDF is a PDF file of pages with the given lines, each page one content stream packed with Flate.
func testPDF(t *testing.T, pages ...[]string) []byte {
	t.Helper()
	var objs []string
	add := func(s string) int {
		objs = append(objs, s)
		return len(objs)
	}
	add("<< /Type /Catalog /Pages 2 0 R >>")
	add("")
	font := add("<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>")
	var kids []string
	for _, lines := range pages {
		var content strings.Builder
		content.WriteString("BT /F1 11 Tf 14 TL 72 760 Td ")
		for _, l := range lines {
			fmt.Fprintf(&content, "(%s) Tj T* ", l)
		}
		content.WriteString("ET")
		var packed bytes.Buffer
		zw := zlib.NewWriter(&packed)
		_, _ = zw.Write([]byte(content.String()))
		_ = zw.Close()
		c := add(fmt.Sprintf("<< /Filter /FlateDecode /Length %d >>\nstream\n%s\nendstream", packed.Len(), packed.Bytes()))
		kids = append(kids, fmt.Sprintf("%d 0 R", add(fmt.Sprintf("<< /Type /Page /Parent 2 0 R /Contents %d 0 R >>", c))))
	}
	objs[1] = fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d /Resources << /Font << /F1 %d 0 R >> >> >>", strings.Join(kids, " "), len(kids), font)
	return pdfFile(objs)
}

// pdfFile writes objects as a PDF file with a cross-reference table; object 1 is the catalog.
func pdfFile(objs []string) []byte {
	var out bytes.Buffer
	out.WriteString("%PDF-1.4\n")
	offs := make([]int, len(objs))
	for i, o := range objs {
		offs[i] = out.Len()
		fmt.Fprintf(&out, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	x := out.Len()
	fmt.Fprintf(&out, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
	for _, o := range offs {
		fmt.Fprintf(&out, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&out, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, x)
	return out.Bytes()
}

func TestDocReadsAPDFFileByPages(t *testing.T) {
	r := newDocRig(t)
	env := r.env("read")
	r.put(t, filepath.Join(r.folder, "Отчёт.pdf"), testPDF(t, []string{"Annual report 2026", "Revenue: 1 500 000"}, []string{"Contract No 17/2026", "INN 0123456789"}))
	code, out, errOut := doc(env, "read", "Отчёт.pdf")
	if code != exitOK || errOut != "" || !strings.Contains(out, "PDF Отчёт.pdf: страниц — 2, с текстом — 2.") ||
		!strings.Contains(out, "[стр. 1] Annual report 2026\n    Revenue: 1 500 000\n[стр. 2] Contract No 17/2026\n    INN 0123456789\n") {
		t.Fatalf("read: %d %q %q", code, out, errOut)
	}
	code, out, _ = doc(env, "part", "Отчёт.pdf", "2")
	if code != exitOK || !strings.Contains(out, "PDF Отчёт.pdf со страницы 2 из 2:") || strings.Contains(out, "Annual") || !strings.Contains(out, "[стр. 2] Contract") {
		t.Fatalf("part: %d %q", code, out)
	}
	code, out, _ = doc(env, "part", "Отчёт.pdf", "1-1")
	if code != exitOK || !strings.Contains(out, "[стр. 1] Annual") || strings.Contains(out, "Contract") {
		t.Fatalf("part 1-1: %d %q", code, out)
	}
	code, out, _ = doc(env, "find", "Отчёт.pdf", "inn 0123456789")
	if code != exitOK || !strings.Contains(out, "найдено строк — 1.") || !strings.Contains(out, "[стр. 2] INN 0123456789") {
		t.Fatalf("find: %d %q", code, out)
	}
	code, _, errOut = doc(env, "part", "Отчёт.pdf", "3")
	if code != exitRefused || !strings.Contains(errOut, "страниц — 2, страницы 3 нет") {
		t.Fatalf("part past the end: %d %q", code, errOut)
	}
	// A scan, an encrypted file and a broken file are refused in words.
	content := "q 612 0 0 792 0 0 cm /I Do Q"
	r.put(t, filepath.Join(r.folder, "Скан.pdf"), pdfFile([]string{
		"<< /Type /Catalog /Pages 2 0 R >>", "<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /Resources << /XObject << /I 5 0 R >> >> /Contents 4 0 R >>",
		fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(content), content),
		"<< /Subtype /Image /Width 1 /Height 1 /Filter /DCTDecode /Length 2 >>\nstream\n\xff\xd8\nendstream",
	}))
	if code, _, errOut := doc(env, "read", "Скан.pdf"); code != exitRefused || !strings.Contains(errOut, "нет текстового слоя — это скан") {
		t.Fatalf("scan: %d %q", code, errOut)
	}
	locked := bytes.Replace(testPDF(t, []string{"secret"}), []byte("/Root 1 0 R"), []byte("/Root 1 0 R /Encrypt << /Filter /Standard >>"), 1)
	r.put(t, filepath.Join(r.folder, "Закрытый.pdf"), locked)
	if code, _, errOut := doc(env, "find", "Закрытый.pdf", "secret"); code != exitRefused || !strings.Contains(errOut, "зашифрован") {
		t.Fatalf("encrypted: %d %q", code, errOut)
	}
	r.put(t, filepath.Join(r.folder, "Битый.pdf"), []byte("%PDF-1.4 nothing here"))
	if code, _, errOut := doc(env, "read", "Битый.pdf"); code == exitOK || !strings.Contains(errOut, "файл повреждён или это другой формат") {
		t.Fatalf("broken: %d %q", code, errOut)
	}
}

func TestDocReadsTextFilesByLines(t *testing.T) {
	r := newDocRig(t)
	env := r.env("read")
	lines := make([]string, 3000)
	for i := range lines {
		lines[i] = fmt.Sprintf("2026-11-25 10:%02d:%02d INFO request %d done", i/60%60, i%60, i+1)
	}
	lines[1499] = "2026-11-25 10:24:59 ERROR payment 1500 failed"
	r.put(t, filepath.Join(r.folder, "logs", "app.log"), []byte(strings.Join(lines, "\r\n")+"\r\n"))
	code, out, errOut := doc(env, "read", "logs/app.log")
	if code != exitOK || errOut != "" || !strings.Contains(out, "Текстовый файл app.log (UTF-8): строк — 3000.") || !strings.Contains(out, "[1] 2026-11-25 10:00:00 INFO request 1 done\n") ||
		!strings.Contains(out, "Вывод обрезан: показаны строки 1–") {
		t.Fatalf("read: %d %q", code, out[max(0, len(out)-300):])
	}
	code, out, _ = doc(env, "part", "logs/app.log", "1499-1501")
	if code != exitOK || !strings.Contains(out, "[1500] 2026-11-25 10:24:59 ERROR payment 1500 failed\n[1501]") || strings.Contains(out, "[1502]") {
		t.Fatalf("part: %d %q", code, out)
	}
	code, out, _ = doc(env, "find", "logs/app.log", "error")
	if code != exitOK || !strings.Contains(out, "найдено строк — 1.") || !strings.Contains(out, "[1500] 2026-11-25 10:24:59 ERROR") {
		t.Fatalf("find: %d %q", code, out)
	}
	cp1251, _ := charmap.Windows1251.NewEncoder().String("Заметка\nв кодировке Windows\n")
	r.put(t, filepath.Join(r.folder, "заметка.txt"), []byte(cp1251))
	code, out, _ = doc(env, "read", "заметка.txt")
	if code != exitOK || !strings.Contains(out, "(Windows-1251): строк — 2.") || !strings.Contains(out, "[2] в кодировке Windows") {
		t.Fatalf("cp1251: %d %q", code, out)
	}
	r.put(t, filepath.Join(r.folder, "picture.txt"), []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"))
	if code, _, errOut := doc(env, "read", "picture.txt"); code != exitRefused || !strings.Contains(errOut, "двоичный файл, а не текст") {
		t.Fatalf("binary: %d %q", code, errOut)
	}
}

func TestDocReadsCSVAsATable(t *testing.T) {
	r := newDocRig(t)
	env := r.env("read")
	src, _ := charmap.Windows1251.NewEncoder().String("Клиент;ИНН;Сумма\n\"ООО \"\"Ромашка\"\"\";0123456789;1500\nИП Петров;771234567890;42\n")
	r.put(t, filepath.Join(r.folder, "реестр.csv"), []byte(src))
	code, out, errOut := doc(env, "read", "реестр.csv")
	if code != exitOK || errOut != "" || !strings.Contains(out, "Таблица реестр.csv (Windows-1251, разделитель — точка с запятой): строк — 3, первая — заголовки; столбцов — 3; диапазон A1:C3.") ||
		!strings.Contains(out, "Заголовки (строка 1): A «Клиент», B «ИНН», C «Сумма»") || !strings.Contains(out, "[строка 2] A2: ООО \"Ромашка\" | B2: 0123456789 | C2: 1500") {
		t.Fatalf("read: %d %q %q", code, out, errOut)
	}
	code, out, _ = doc(env, "range", "реестр.csv", "Лист1", "B2:C3")
	if code != exitOK || !strings.Contains(out, "заполненных ячеек — 4.") || !strings.Contains(out, "[строка 3] B3: 771234567890 | C3: 42") || strings.Contains(out, "A3") {
		t.Fatalf("range: %d %q", code, out)
	}
	code, out, _ = doc(env, "find", "реестр.csv", "петров")
	if code != exitOK || !strings.Contains(out, "найдено ячеек — 1.") || !strings.Contains(out, "A3: ИП Петров — [строка 3] A3: ИП Петров | B3: 771234567890 | C3: 42") {
		t.Fatalf("find: %d %q", code, out)
	}
	r.put(t, filepath.Join(r.folder, "t.tsv"), []byte("a\tb\n1\t2\n"))
	if code, out, _ := doc(env, "range", "t.tsv", "любой", "A1:B2"); code != exitOK || !strings.Contains(out, "[строка 2] A2: 1 | B2: 2") {
		t.Fatalf("tsv: %d %q", code, out)
	}
}

// A page whose text stream is broken says so, not that it is a scan, though it draws an image (review r6, finding 4).
func TestPDFBlocksNameABrokenPage(t *testing.T) {
	doc := &officedoc.PDF{Pages: []officedoc.PDFPage{
		{Number: 1, Images: true, Broken: true},
		{Number: 2, Text: "Intact", Broken: true},
		{Number: 3, Images: true},
	}}
	blocks := pdfBlocks(doc)
	if blocks[0].Text != "(текст страницы не извлечён: поток повреждён)" || blocks[1].Text != "Intact\n(часть текста страницы не извлечена: поток повреждён)" ||
		blocks[2].Text != "(нет текстового слоя: страница — изображение, скан)" {
		t.Fatalf("%+v", blocks)
	}
}
