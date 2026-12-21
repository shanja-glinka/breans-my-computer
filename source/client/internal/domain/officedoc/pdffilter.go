package officedoc

import (
	"bytes"
	"compress/flate"
	"compress/zlib"
	"encoding/ascii85"
	"fmt"
	"io"
	"slices"
)

func tooLargeStream() error {
	return fmt.Errorf("%w: a stream unpacks to more than %d bytes", ErrTooLarge, MaxUnpackedBytes)
}

// inflate unpacks a FlateDecode stream to at most limit bytes. A stream cut short or with a wrong checksum keeps what it
// gave, as readers do; a zlib header that is missing is read as a raw deflate stream.
func inflate(src []byte, limit int64) ([]byte, error) {
	var r io.Reader
	if zr, err := zlib.NewReader(bytes.NewReader(src)); err == nil {
		defer func() { _ = zr.Close() }()
		r = zr
	} else {
		r = flate.NewReader(bytes.NewReader(src))
	}
	out, err := io.ReadAll(io.LimitReader(r, max(limit, 0)+1))
	if int64(len(out)) > limit {
		return nil, tooLargeStream()
	}
	if err != nil && len(out) == 0 {
		return nil, fmt.Errorf("%w: %w", ErrNotDocument, err)
	}
	return out, nil
}

// unpredict undoes the predictor of a Flate or LZW stream (TIFF 2 for 8 bits a component, PNG 10–15).
func (d *pdfDoc) unpredict(data []byte, p pdfDict) ([]byte, error) {
	pred := d.intOr(p["Predictor"], 1)
	if pred < 2 {
		return data, nil
	}
	colors := min(max(d.intOr(p["Colors"], 1), 1), 32)
	bpc := d.intOr(p["BitsPerComponent"], 8)
	if !slices.Contains([]int{1, 2, 4, 8, 16}, bpc) {
		return nil, fmt.Errorf("%w: %d bits a component", ErrNotDocument, bpc)
	}
	cols := min(max(d.intOr(p["Columns"], 1), 1), 1<<24)
	bpp := max(1, (colors*bpc+7)/8)
	rowLen := (colors*bpc*cols + 7) / 8
	rowLen = min(rowLen, len(data)+1)
	if pred == 2 {
		if bpc != 8 {
			return data, nil
		}
		out := slices.Clone(data)
		for r := 0; r < len(out); r += rowLen {
			row := out[r:min(r+rowLen, len(out))]
			for i := bpp; i < len(row); i++ {
				row[i] += row[i-bpp]
			}
		}
		return out, nil
	}
	out := make([]byte, 0, len(data))
	prev, cur := make([]byte, rowLen), make([]byte, rowLen)
	for i := 0; i < len(data); i += rowLen + 1 {
		ft := data[i]
		n := copy(cur, data[i+1:min(i+1+rowLen, len(data))])
		clear(cur[n:])
		for j := range cur {
			var left, upLeft byte
			if j >= bpp {
				left, upLeft = cur[j-bpp], prev[j-bpp]
			}
			switch ft {
			case 0:
			case 1:
				cur[j] += left
			case 2:
				cur[j] += prev[j]
			case 3:
				cur[j] += byte((int(left) + int(prev[j])) / 2) //nolint:gosec // the mean of two bytes is a byte
			case 4:
				cur[j] += paeth(left, prev[j], upLeft)
			default:
				return nil, fmt.Errorf("%w: PNG filter %d", ErrNotDocument, ft)
			}
		}
		out = append(out, cur[:n]...)
		prev, cur = cur, prev
	}
	return out, nil
}

func paeth(a, b, c byte) byte {
	p := int(a) + int(b) - int(c)
	pa, pb, pc := abs(p-int(a)), abs(p-int(b)), abs(p-int(c))
	switch {
	case pa <= pb && pa <= pc:
		return a
	case pb <= pc:
		return b
	}
	return c
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// lzwDecode unpacks an LZWDecode stream (codes of 9 to 12 bits, most significant bit first; early is EarlyChange).
func lzwDecode(src []byte, early int, limit int64) ([]byte, error) {
	type entry struct {
		prefix int32
		b      byte
		n      int32
	}
	var table [4096]entry
	for i := range 256 {
		table[i] = entry{prefix: -1, b: byte(i), n: 1}
	}
	next, width, prev := 258, 9, -1
	var (
		buf   uint32
		nbits int
		out   []byte
	)
	emit := func(code int) byte {
		n := int(table[code].n)
		start := len(out)
		out = slices.Grow(out, n)[:start+n]
		for c, i := code, start+n-1; c >= 0 && i >= start; c, i = int(table[c].prefix), i-1 {
			out[i] = table[c].b
		}
		return out[start]
	}
	pos := 0
	for {
		for nbits < width && pos < len(src) {
			buf = buf<<8 | uint32(src[pos])
			pos++
			nbits += 8
		}
		if nbits < width {
			return out, nil
		}
		code := int(buf>>(nbits-width)) & (1<<width - 1)
		nbits -= width
		switch {
		case code == 256:
			next, width, prev = 258, 9, -1
			continue
		case code == 257:
			return out, nil
		case prev < 0:
			if code > 255 {
				return nil, fmt.Errorf("%w: a broken LZW stream", ErrNotDocument)
			}
			emit(code)
		case code < next:
			first := emit(code)
			if next < len(table) {
				table[next] = entry{prefix: int32(prev), b: first, n: table[prev].n + 1} //nolint:gosec // prev < 4096
				next++
			}
		case code == next && next < len(table):
			first := emit(prev)
			out = append(out, first)
			table[next] = entry{prefix: int32(prev), b: first, n: table[prev].n + 1} //nolint:gosec // prev < 4096
			next++
		default:
			return nil, fmt.Errorf("%w: a broken LZW stream", ErrNotDocument)
		}
		prev = code
		if int64(len(out)) > limit {
			return nil, tooLargeStream()
		}
		if next+early >= 1<<width && width < 12 {
			width++
		}
	}
}

// ascii85Decode unpacks an ASCII85Decode stream; a broken one keeps what it gave.
func ascii85Decode(src []byte, limit int64) ([]byte, error) {
	s := make([]byte, 0, len(src))
	for _, c := range src {
		if !isPDFSpace(c) {
			s = append(s, c)
		}
	}
	s = bytes.TrimPrefix(s, []byte("<~"))
	if i := bytes.IndexByte(s, '~'); i >= 0 {
		s = s[:i]
	}
	z := bytes.Count(s, []byte("z"))
	size := int64(len(s)-z)*4/5 + int64(z)*4 + 4
	if size > limit {
		return nil, tooLargeStream()
	}
	dst := make([]byte, size)
	n, _, err := ascii85.Decode(dst, s, true)
	if err != nil && n == 0 {
		return nil, fmt.Errorf("%w: %w", ErrNotDocument, err)
	}
	return dst[:n], nil
}

// asciiHexDecode unpacks an ASCIIHexDecode stream up to its ">".
func asciiHexDecode(src []byte) []byte {
	l := &pdfLexer{b: append([]byte{'<'}, src...)}
	return l.hex()
}

// runLengthDecode unpacks a RunLengthDecode stream.
func runLengthDecode(src []byte, limit int64) ([]byte, error) {
	var out []byte
	for i := 0; i < len(src); {
		n := int(src[i])
		i++
		switch {
		case n == 128:
			return out, nil
		case n < 128:
			end := min(i+n+1, len(src))
			out = append(out, src[i:end]...)
			i = end
		default:
			if i >= len(src) {
				return out, nil
			}
			out = append(out, bytes.Repeat([]byte{src[i]}, 257-n)...)
			i++
		}
		if int64(len(out)) > limit {
			return nil, tooLargeStream()
		}
	}
	return out, nil
}
