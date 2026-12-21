package attachment

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/media"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/officedoc"
)

// Format is one document family the server extracts text from (block C).
type Format string

// Extractable formats. The generic zip archive has no entry: the server
// does not extract it (see [ExtractableFormat]).
const (
	FormatPlain Format = "plain" // text/plain, text/markdown, text/csv: decoded as text as-is.
	FormatDocx  Format = "docx"  // application/vnd...wordprocessingml.document
	FormatXlsx  Format = "xlsx"  // application/vnd...spreadsheetml.sheet
	FormatPptx  Format = "pptx"  // application/vnd...presentationml.presentation
	FormatPDF   Format = "pdf"   // application/pdf: the text layer by pages (officedoc.ReadPDF).
)

// ExtractableFormat maps an allowed document MIME (see [media.Types]) to
// the [Format] the server knows how to extract text from. It reports false
// for the generic zip archive, whose contents are never inspected;
// [UnsupportedDocumentReason] explains it in Russian.
func ExtractableFormat(mime string) (Format, bool) {
	switch mime {
	case media.MIMEText, media.MIMEMarkdown, media.MIMECSV:
		return FormatPlain, true
	case media.MIMEDocx:
		return FormatDocx, true
	case media.MIMEXlsx:
		return FormatXlsx, true
	case media.MIMEPptx:
		return FormatPptx, true
	case media.MIMEPDF:
		return FormatPDF, true
	default:
		return "", false
	}
}

// UnsupportedDocumentReason explains, in Russian and ready for the
// agent-facing marking, why a document MIME outside [ExtractableFormat] is
// never extracted.
func UnsupportedDocumentReason(string) string {
	return "формат документа не поддерживает извлечение текста"
}

// UnreadableReason explains, in Russian and ready for the agent-facing
// marking, why [ExtractText] returned err: a scan, an encrypted PDF or a
// PDF in fonts without characters is named as such, not as a broken file.
func UnreadableReason(err error) string {
	switch {
	case errors.Is(err, officedoc.ErrNoTextLayer):
		return "в файле нет текстового слоя — это скан: текст страниц — изображения"
	case errors.Is(err, officedoc.ErrEncrypted):
		return "PDF зашифрован (защищён паролем): текст не читается"
	case errors.Is(err, officedoc.ErrTextNotExtractable):
		return "текст PDF набран шрифтами без таблицы символов и не извлекается"
	case errors.Is(err, officedoc.ErrNoText):
		return "в файле нет текста"
	case errors.Is(err, officedoc.ErrTooLarge):
		return "содержимое файла больше лимита извлечения текста"
	}
	return "файл повреждён или не удалось разобрать формат"
}

// maxXMLPartBytes bounds one decompressed XML part read from an OOXML
// package, independently of [MaxDocumentSourceBytes] on the compressed
// source: it is a guard against a crafted archive expanding far past its
// compressed size, not an ordinary document's expected shape.
const maxXMLPartBytes = 64 << 20 // 64 MiB

// ExtractText extracts the readable text of one document already
// classified as format, from its raw bytes. It is a pure function: no I/O,
// no truncation to [MaxExtractedRunes] (the caller applies [Deliver] to the
// result) and UTF-8 sanitised. It returns an error when the bytes do not
// parse as the declared format (a corrupt archive or XML part), which the
// caller turns into [StatusUnreadable].
func ExtractText(format Format, data []byte) (string, error) {
	switch format {
	case FormatPlain:
		return sanitizeText(data), nil
	case FormatDocx:
		return extractOOXMLText(data, []string{"word/document.xml"}, "t", "p")
	case FormatXlsx:
		return extractOOXMLText(data, []string{"xl/sharedStrings.xml"}, "t", "si")
	case FormatPptx:
		return extractPptxText(data)
	case FormatPDF:
		return extractPDFText(data)
	default:
		return "", fmt.Errorf("attachment: unknown format %q", format)
	}
}

// Deliver turns text already extracted by [ExtractText] into what an
// executor actually receives and the [Status]/reason it is told (block C:
// an agent must not act as though it examined a whole file it did not).
// Text longer than [MaxExtractedRunes] is cut to that many runes and
// marked [StatusPartial] naming the delivered share; xlsx and pptx are
// always [StatusPartial] even when short, because [ExtractText] reads only
// text runs for them — numbers, formulas, slide notes and embedded objects
// never reach the executor, and that is stated once here rather than
// implied by a silently incomplete "full".
func Deliver(text string, format Format) (status Status, reason, delivered string) {
	runes := []rune(text)
	total := len(runes)
	truncated := total > MaxExtractedRunes
	if truncated {
		runes = runes[:MaxExtractedRunes]
	}
	delivered = string(runes)
	switch {
	case truncated:
		return StatusPartial, fmt.Sprintf("передано %d из %d извлечённых символов", MaxExtractedRunes, total), delivered
	case format == FormatXlsx:
		return StatusPartial, "извлечены только текстовые строки таблиц; числа, формулы и объекты не включены", delivered
	case format == FormatPptx:
		return StatusPartial, "извлечён только текст слайдов; заметки и объекты не включены", delivered
	case format == FormatPDF:
		return StatusPartial, "извлечён только текстовый слой PDF по страницам; рисунки, сканированные страницы и вид таблиц не включены", delivered
	default:
		return StatusFull, "", delivered
	}
}

// sanitizeText replaces invalid UTF-8 and trims surrounding whitespace so
// extracted text is always safe to embed in a prompt.
func sanitizeText(data []byte) string {
	return strings.TrimSpace(strings.ToValidUTF8(string(data), "�"))
}

// extractOOXMLText opens data as a zip (every OOXML document is one) and
// reads the plain text of the first name in names that exists, collecting
// the character data of every textLocal element (ignoring its XML
// namespace prefix, only the local name) and inserting a line break after
// every breakLocal element.
func extractOOXMLText(data []byte, names []string, textLocal, breakLocal string) (string, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", fmt.Errorf("attachment: open archive: %w", err)
	}
	for _, name := range names {
		raw, ok, err := readZipFile(zr, name)
		if err != nil {
			return "", err
		}
		if !ok {
			continue
		}
		return xmlTextByLocal(raw, textLocal, breakLocal)
	}
	return "", fmt.Errorf("attachment: %s not found in archive", names[0])
}

// extractPptxText reads every ppt/slides/slideN.xml part in slide order
// and joins their text runs under a "--- слайд N ---" heading each.
func extractPptxText(data []byte) (string, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", fmt.Errorf("attachment: open archive: %w", err)
	}
	var names []string
	for _, f := range zr.File {
		if strings.HasPrefix(f.Name, "ppt/slides/slide") && strings.HasSuffix(f.Name, ".xml") && !strings.Contains(f.Name, "_rels") {
			names = append(names, f.Name)
		}
	}
	if len(names) == 0 {
		return "", fmt.Errorf("attachment: pptx has no slides")
	}
	sort.Slice(names, func(i, j int) bool { return slideNumber(names[i]) < slideNumber(names[j]) })
	var b strings.Builder
	for i, name := range names {
		raw, ok, err := readZipFile(zr, name)
		if err != nil {
			return "", err
		}
		if !ok {
			continue
		}
		text, err := xmlTextByLocal(raw, "t", "")
		if err != nil {
			return "", err
		}
		if i > 0 {
			b.WriteString("\n\n")
		}
		fmt.Fprintf(&b, "--- слайд %d ---\n%s", i+1, text)
	}
	return sanitizeText([]byte(b.String())), nil
}

// extractPDFText reads the text layer of a PDF page by page under a
// "--- страница N ---" heading each, within the bounds of officedoc (the
// unpacked streams within 64 MiB, the same bound as [maxXMLPartBytes]); a
// page without text says so. A scan, an encrypted file or a file without
// text is an error [UnreadableReason] names.
func extractPDFText(data []byte) (string, error) {
	doc, err := officedoc.ReadPDF(data)
	if err != nil {
		return "", fmt.Errorf("attachment: pdf: %w", err)
	}
	var b strings.Builder
	for i, p := range doc.Pages {
		if i > 0 {
			b.WriteString("\n\n")
		}
		text := p.Text
		switch {
		case text == "" && p.Broken:
			text = "(текст страницы не извлечён: её поток повреждён)"
		case text == "":
			text = "(на странице нет текста)"
		case p.Broken:
			text += "\n(часть текста страницы не извлечена: её поток повреждён)"
		}
		fmt.Fprintf(&b, "--- страница %d ---\n%s", p.Number, text)
	}
	return sanitizeText([]byte(b.String())), nil
}

// slideNumber reads the numeric suffix of a "ppt/slides/slideN.xml" part
// name; an unparseable name sorts as 0, ahead of every real slide, rather
// than failing the whole extraction over one unexpected file name.
func slideNumber(name string) int {
	base := strings.TrimSuffix(strings.TrimPrefix(name, "ppt/slides/slide"), ".xml")
	n, _ := strconv.Atoi(base)
	return n
}

// readZipFile returns the decompressed content of the first archive entry
// named exactly name, bounded by [maxXMLPartBytes], or ok=false when no
// entry has that name.
func readZipFile(zr *zip.Reader, name string) (data []byte, ok bool, err error) {
	for _, f := range zr.File {
		if f.Name != name {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return nil, false, fmt.Errorf("attachment: open %s: %w", name, err)
		}
		data, err := io.ReadAll(io.LimitReader(rc, maxXMLPartBytes))
		closeErr := rc.Close()
		if err != nil {
			return nil, false, fmt.Errorf("attachment: read %s: %w", name, err)
		}
		if closeErr != nil {
			return nil, false, fmt.Errorf("attachment: close %s: %w", name, closeErr)
		}
		return data, true, nil
	}
	return nil, false, nil
}

// xmlTextByLocal parses data as XML and concatenates the character data of
// every element whose local name (namespace prefix ignored) is textLocal,
// inserting a line break after every element whose local name is
// breakLocal ("" disables that break).
func xmlTextByLocal(data []byte, textLocal, breakLocal string) (string, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	var b strings.Builder
	depth := 0
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", fmt.Errorf("attachment: parse xml: %w", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local == textLocal {
				depth++
			}
		case xml.EndElement:
			if t.Name.Local == textLocal && depth > 0 {
				depth--
			}
			if breakLocal != "" && t.Name.Local == breakLocal {
				b.WriteString("\n")
			}
		case xml.CharData:
			if depth > 0 {
				b.Write(t)
			}
		}
	}
	return sanitizeText([]byte(b.String())), nil
}
