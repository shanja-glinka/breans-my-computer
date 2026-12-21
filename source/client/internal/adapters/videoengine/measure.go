package videoengine

import (
	"io/fs"
	"strings"
	"sync"

	"golang.org/x/image/font"
	"golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"
)

// face is one embedded font, by family and style.
type face struct {
	family       string
	bold, italic bool
	font         *sfnt.Font
}

var (
	facesOnce sync.Once //nolint:gochecknoglobals // the embedded fonts are parsed once per process
	faces     []face    //nolint:gochecknoglobals // see facesOnce
)

func loadFaces() {
	_ = fs.WalkDir(assets, "assets/fonts", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || (!strings.HasSuffix(p, ".ttf") && !strings.HasSuffix(p, ".otf")) {
			return err
		}
		b, err := assets.ReadFile(p)
		if err != nil {
			return err
		}
		f, err := sfnt.Parse(b)
		if err != nil {
			return nil //nolint:nilerr // a face that does not parse is not measured; it still draws
		}
		var buf sfnt.Buffer
		fam, _ := f.Name(&buf, sfnt.NameIDFamily)
		sub, _ := f.Name(&buf, sfnt.NameIDSubfamily)
		sub = strings.ToLower(sub)
		faces = append(faces, face{family: fam, bold: strings.Contains(sub, "bold"), italic: strings.Contains(sub, "italic") || strings.Contains(sub, "oblique"), font: f})
		return nil
	})
}

func pick(family string, bold, italic bool) []*sfnt.Font {
	facesOnce.Do(loadFaces)
	switch strings.ToLower(strings.TrimSpace(family)) {
	case "serif", "":
		family = "DejaVu Serif"
	case "sans-serif", "sans":
		family = "DejaVu Sans"
	case "monospace", "mono":
		family = "DejaVu Sans Mono"
	}
	var exact, fallback []*sfnt.Font
	for _, f := range faces {
		if strings.EqualFold(f.family, family) {
			if f.bold == bold && f.italic == italic {
				exact = append([]*sfnt.Font{f.font}, exact...)
			} else {
				exact = append(exact, f.font)
			}
		}
		if f.family == "DejaVu Sans" && f.bold == bold && !f.italic {
			fallback = append(fallback, f.font)
		}
	}
	return append(exact, fallback...)
}

// MeasureText returns the advance width of text in pixels at size, with the embedded face of family (the generic names
// serif, sans-serif and monospace too); a glyph the face lacks is measured in DejaVu Sans, as the rasterizer falls back.
func MeasureText(text, family string, size float64, bold, italic bool) float64 {
	fonts := pick(family, bold, italic)
	if len(fonts) == 0 || size <= 0 {
		return 0
	}
	var buf sfnt.Buffer
	ppem := fixed.Int26_6(size * 64)
	total := fixed.Int26_6(0)
	for _, r := range text {
		for _, f := range fonts {
			idx, err := f.GlyphIndex(&buf, r)
			if err != nil || idx == 0 {
				continue
			}
			adv, err := f.GlyphAdvance(&buf, idx, ppem, font.HintingNone)
			if err == nil {
				total += adv
			}
			break
		}
	}
	return float64(total) / 64
}
