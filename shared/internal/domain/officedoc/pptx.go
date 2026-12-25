package officedoc

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Slide is the text of one slide of a presentation.
type Slide struct {
	// Number is the place of the slide by the number of its part, from one.
	Number int
	// Text is the text of its paragraphs, one per line; notes are not read.
	Text string
}

var slidePart = regexp.MustCompile(`^ppt/slides/slide(\d+)\.xml$`)

// ReadPptx reads the text of the slides of a presentation, in the order of their numbers.
func ReadPptx(data []byte) ([]Slide, error) {
	a, err := openArchive(data)
	if err != nil {
		return nil, err
	}
	type found struct {
		n    int
		name string
	}
	var parts []found
	for _, f := range a.zr.File {
		name := strings.TrimPrefix(f.Name, "/")
		if m := slidePart.FindStringSubmatch(name); m != nil {
			n, _ := strconv.Atoi(m[1])
			parts = append(parts, found{n, name})
		}
	}
	if len(parts) == 0 {
		return nil, fmt.Errorf("%w: no slides", ErrNotDocument)
	}
	sort.Slice(parts, func(i, j int) bool { return parts[i].n < parts[j].n })
	slides := make([]Slide, 0, len(parts))
	for i, p := range parts {
		raw, _, err := a.read(p.name)
		if err != nil {
			return nil, err
		}
		text, err := slideText(raw)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", p.name, err)
		}
		slides = append(slides, Slide{Number: i + 1, Text: text})
	}
	return slides, nil
}

// slideText joins the text runs of a slide, a line per paragraph.
func slideText(raw []byte) (string, error) {
	d := xml.NewDecoder(bytes.NewReader(raw))
	var lines []string
	var cur strings.Builder
	for {
		tok, err := d.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", fmt.Errorf("%w: %w", ErrNotDocument, err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "t":
				var s string
				if err := d.DecodeElement(&s, &t); err != nil {
					return "", fmt.Errorf("%w: %w", ErrNotDocument, err)
				}
				cur.WriteString(s)
			case "br":
				cur.WriteByte('\n')
			}
		case xml.EndElement:
			if t.Name.Local == "p" {
				if s := strings.TrimSpace(cur.String()); s != "" {
					lines = append(lines, s)
				}
				cur.Reset()
			}
		}
	}
	return strings.Join(lines, "\n"), nil
}
