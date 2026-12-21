package officedoc

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"
)

// SheetName is the name of the one sheet of a workbook made from CSV.
const SheetName = "Лист1"

// MadeSheet tells what a new workbook holds.
type MadeSheet struct {
	// Ref is the range its cells take, as "A1:D15".
	Ref string
	// Rows and Cols are the size of the table, the header row among the rows.
	Rows, Cols int
	// Numbers counts the cells written as numbers.
	Numbers int
}

// XlsxFromCSV makes a new workbook with one sheet, SheetName, from CSV text: a comma separates the values, quotes follow
// RFC 4180, the first row is the bold header. A value that is a plain number — an integer or a decimal with a point, at
// most 15 digits, no leading zero, no space — is written as a number; every other value, a value with leading zeros such
// as a tax number or an account among them, is written as text. A value that begins with "=" is text, never a formula.
func XlsxFromCSV(src []byte) ([]byte, MadeSheet, error) {
	if len(src) > MaxTextSourceBytes {
		return nil, MadeSheet{}, fmt.Errorf("%w: the table is %d bytes, at most %d", ErrTooLarge, len(src), MaxTextSourceBytes)
	}
	if !utf8.Valid(src) {
		return nil, MadeSheet{}, fmt.Errorf("%w: the table is not UTF-8", ErrSource)
	}
	r := csv.NewReader(strings.NewReader(strings.TrimPrefix(string(src), "\ufeff")))
	r.FieldsPerRecord = -1
	var (
		rows  [][]string
		cells int
	)
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, MadeSheet{}, fmt.Errorf("%w: %w", ErrSource, err)
		}
		if len(rec) > maxColumn {
			return nil, MadeSheet{}, fmt.Errorf("%w: a row has %d values, at most %d", ErrSource, len(rec), maxColumn)
		}
		if cells += len(rec); cells > MaxCells {
			return nil, MadeSheet{}, fmt.Errorf("%w: the table has more than %d values", ErrResultTooLarge, MaxCells)
		}
		rows = append(rows, rec)
	}
	if len(rows) == 0 {
		return nil, MadeSheet{}, fmt.Errorf("%w: the table is empty", ErrSource)
	}
	made := MadeSheet{Rows: len(rows)}
	widths := []int{}
	for _, rec := range rows {
		made.Cols = max(made.Cols, len(rec))
		for j, v := range rec {
			if j >= len(widths) {
				widths = append(widths, 0)
			}
			widths[j] = max(widths[j], utf8.RuneCountInString(v))
		}
	}
	made.Ref = CellRef(1, 1) + ":" + CellRef(made.Rows, max(made.Cols, 1))
	if size := sheetLen(rows, len(widths)); size > MaxMadeBytes {
		return nil, MadeSheet{}, fmt.Errorf("%w: the sheet would take more than %d bytes", ErrResultTooLarge, MaxMadeBytes)
	}
	var sheet strings.Builder
	sheet.WriteString(xmlHeader + "<worksheet xmlns=\"" + nsS + "\"><dimension ref=\"" + made.Ref + "\"/>")
	sheet.WriteString("<sheetViews><sheetView workbookViewId=\"0\"><pane ySplit=\"1\" topLeftCell=\"A2\" activePane=\"bottomLeft\" state=\"frozen\"/></sheetView></sheetViews>")
	if len(widths) > 0 {
		sheet.WriteString("<cols>")
		for j, w := range widths {
			fmt.Fprintf(&sheet, "<col min=\"%d\" max=\"%d\" width=\"%d\" customWidth=\"1\"/>", j+1, j+1, min(max(w+2, 8), 60))
		}
		sheet.WriteString("</cols>")
	}
	sheet.WriteString("<sheetData>")
	for i, rec := range rows {
		fmt.Fprintf(&sheet, "<row r=\"%d\">", i+1)
		for j, v := range rec {
			if v == "" {
				continue
			}
			ref := CellRef(i+1, j+1)
			switch {
			case i == 0:
				fmt.Fprintf(&sheet, "<c r=\"%s\" s=\"1\" t=\"inlineStr\"><is><t xml:space=\"preserve\">%s</t></is></c>", ref, xmlText(v))
			case plainNumber(v):
				fmt.Fprintf(&sheet, "<c r=\"%s\"><v>%s</v></c>", ref, v)
				made.Numbers++
			default:
				fmt.Fprintf(&sheet, "<c r=\"%s\" t=\"inlineStr\"><is><t xml:space=\"preserve\">%s</t></is></c>", ref, xmlText(v))
			}
		}
		sheet.WriteString("</row>")
	}
	sheet.WriteString("</sheetData></worksheet>")
	packed, err := pack([]part{
		{"[Content_Types].xml", xlsxContentTypes},
		{"_rels/.rels", xlsxRootRels},
		{"xl/workbook.xml", xlsxWorkbook},
		{"xl/_rels/workbook.xml.rels", xlsxWorkbookRels},
		{"xl/worksheets/sheet1.xml", sheet.String()},
		{"xl/styles.xml", xlsxStyles},
	})
	if err != nil {
		return nil, MadeSheet{}, err
	}
	return packed, made, nil
}

// sheetLen is at most the length of the XML of the sheet made from rows with cols columns, counted before it is written.
func sheetLen(rows [][]string, cols int) int {
	const (
		head = 1024
		col  = len("<col min=\"16384\" max=\"16384\" width=\"60\" customWidth=\"1\"/>")
		row  = len("<row r=\"1048576\"></row>")
		cell = len("<c r=\"XFD1048576\" s=\"1\" t=\"inlineStr\"><is><t xml:space=\"preserve\"></t></is></c>")
	)
	n := head + cols*col
	for _, rec := range rows {
		n += row
		for _, v := range rec {
			if v != "" {
				n += cell + xmlTextLen(v)
			}
		}
	}
	return n
}

// plainNumber reports a value written as a number: an optional minus, an integer part with no leading zero (a single zero
// is one), an optional point and decimals, at most 15 digits in all, nothing else.
func plainNumber(v string) bool {
	s := strings.TrimPrefix(v, "-")
	intPart, frac, hasPoint := strings.Cut(s, ".")
	if intPart == "" || (hasPoint && frac == "") || len(intPart)+len(frac) > 15 {
		return false
	}
	if len(intPart) > 1 && intPart[0] == '0' {
		return false
	}
	for _, part := range []string{intPart, frac} {
		for i := 0; i < len(part); i++ {
			if part[i] < '0' || part[i] > '9' {
				return false
			}
		}
	}
	return true
}

const (
	xlsxContentTypes = xmlHeader + "<Types xmlns=\"http://schemas.openxmlformats.org/package/2006/content-types\">" +
		"<Default Extension=\"rels\" ContentType=\"application/vnd.openxmlformats-package.relationships+xml\"/>" +
		"<Default Extension=\"xml\" ContentType=\"application/xml\"/>" +
		"<Override PartName=\"/xl/workbook.xml\" ContentType=\"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml\"/>" +
		"<Override PartName=\"/xl/worksheets/sheet1.xml\" ContentType=\"application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml\"/>" +
		"<Override PartName=\"/xl/styles.xml\" ContentType=\"application/vnd.openxmlformats-officedocument.spreadsheetml.styles+xml\"/>" +
		"</Types>"
	xlsxRootRels = xmlHeader + "<Relationships xmlns=\"" + nsPkgRels + "\">" +
		"<Relationship Id=\"rId1\" Type=\"" + relOffice + "\" Target=\"xl/workbook.xml\"/></Relationships>"
	xlsxWorkbook = xmlHeader + "<workbook xmlns=\"" + nsS + "\" xmlns:r=\"" + nsR + "\"><sheets>" +
		"<sheet name=\"" + SheetName + "\" sheetId=\"1\" r:id=\"rId1\"/></sheets></workbook>"
	xlsxWorkbookRels = xmlHeader + "<Relationships xmlns=\"" + nsPkgRels + "\">" +
		"<Relationship Id=\"rId1\" Type=\"http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet\" Target=\"worksheets/sheet1.xml\"/>" +
		"<Relationship Id=\"rId2\" Type=\"" + relStyles + "\" Target=\"styles.xml\"/></Relationships>"
	xlsxStyles = xmlHeader + "<styleSheet xmlns=\"" + nsS + "\">" +
		"<fonts count=\"2\"><font><sz val=\"11\"/><name val=\"Calibri\"/></font><font><b/><sz val=\"11\"/><name val=\"Calibri\"/></font></fonts>" +
		"<fills count=\"2\"><fill><patternFill patternType=\"none\"/></fill><fill><patternFill patternType=\"gray125\"/></fill></fills>" +
		"<borders count=\"1\"><border><left/><right/><top/><bottom/><diagonal/></border></borders>" +
		"<cellStyleXfs count=\"1\"><xf numFmtId=\"0\" fontId=\"0\" fillId=\"0\" borderId=\"0\"/></cellStyleXfs>" +
		"<cellXfs count=\"2\"><xf numFmtId=\"0\" fontId=\"0\" fillId=\"0\" borderId=\"0\" xfId=\"0\"/>" +
		"<xf numFmtId=\"0\" fontId=\"1\" fillId=\"0\" borderId=\"0\" xfId=\"0\" applyFont=\"1\"/></cellXfs>" +
		"<cellStyles count=\"1\"><cellStyle name=\"Normal\" xfId=\"0\" builtinId=\"0\"/></cellStyles></styleSheet>"
)
