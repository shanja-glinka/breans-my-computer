package orchestration

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
)

// maxJSONDepth bounds the nesting [SanitizeImageJSON] walks; a deeper document is refused, and the caller treats it as text.
const maxJSONDepth = 512

// isAnswerBase64Byte is a character of a base64 run in an answer value: both alphabets and the padding.
func isAnswerBase64Byte(c byte) bool {
	return isBase64Byte(c) || c == '-' || c == '_'
}

// SanitizeImageText returns one text value of an answer without the image data an accidental echo leaves in it, and whether it removed any (D-156
// point 6). Its percent escapes are undone first; then a data URL of an image (data:image/..., in any case) is removed with its data, and so is a
// run of base64 (standard or URL alphabet, with or without padding) that decodes to a PNG, JPEG, GIF or WebP signature. Every other value is
// kept as it is, a long hash or id included; a value that held image data comes back percent-decoded, with [ImageDataRemoved] in place of it.
func SanitizeImageText(s string) (string, bool) {
	d := percentDecode(s)
	var out strings.Builder
	changed := false
	for i := 0; i < len(d); {
		if len(d)-i >= 11 && strings.EqualFold(d[i:i+11], "data:image/") {
			out.WriteString(ImageDataRemoved)
			changed = true
			j := i + 11
			for j < len(d) && (isAnswerBase64Byte(d[j]) || strings.IndexByte(".;:,", d[j]) >= 0) {
				j++
			}
			i = j
			continue
		}
		if !isAnswerBase64Byte(d[i]) {
			out.WriteByte(d[i])
			i++
			continue
		}
		j := i
		for j < len(d) && isAnswerBase64Byte(d[j]) {
			j++
		}
		// A data URL glued to the word before it is found at its own start.
		if k := strings.LastIndex(strings.ToLower(d[i:j]), "data"); k > 0 && j < len(d) && d[j] == ':' && len(d)-(i+k) >= 11 && strings.EqualFold(d[i+k:i+k+11], "data:image/") {
			j = i + k
		}
		if decodesToImage(d[i:j]) {
			out.WriteString(ImageDataRemoved)
			changed = true
		} else {
			out.WriteString(d[i:j])
		}
		i = j
	}
	if !changed {
		return s, false
	}
	return out.String(), true
}

// SanitizeImageJSON returns a JSON document without image data in its decoded string values and keys ([SanitizeImageText] on each), and whether it
// changed it. Escapes of JSON (\u0061, \/) are undone by the decoding, so they hide nothing. Numbers, literals, the order of keys and every value
// without image data are kept; a changed document is written compact. An invalid or too deeply nested document is an error, and comes back as it was.
func SanitizeImageJSON(raw []byte) (clean []byte, changed bool, err error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var out bytes.Buffer
	if err := sanitizeJSONValue(dec, &out, &changed, 0); err != nil {
		return raw, false, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return raw, false, errors.New("orchestration: data after the JSON document")
	}
	if !changed {
		return raw, false, nil
	}
	return out.Bytes(), true, nil
}

func sanitizeJSONValue(dec *json.Decoder, out *bytes.Buffer, changed *bool, depth int) error {
	if depth > maxJSONDepth {
		return errors.New("orchestration: the JSON document is nested too deeply")
	}
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	switch t := tok.(type) {
	case json.Delim:
		closing := byte('}')
		if t == '[' {
			closing = ']'
		} else if t != '{' {
			return errors.New("orchestration: unexpected JSON delimiter")
		}
		out.WriteByte(byte(t))
		for first := true; dec.More(); first = false {
			if !first {
				out.WriteByte(',')
			}
			if closing == '}' {
				key, err := dec.Token()
				if err != nil {
					return err
				}
				name, ok := key.(string)
				if !ok {
					return errors.New("orchestration: a JSON key is no string")
				}
				writeJSONString(out, name, changed)
				out.WriteByte(':')
			}
			if err := sanitizeJSONValue(dec, out, changed, depth+1); err != nil {
				return err
			}
		}
		if _, err := dec.Token(); err != nil {
			return err
		}
		out.WriteByte(closing)
	case string:
		writeJSONString(out, t, changed)
	case json.Number:
		out.WriteString(t.String())
	case bool:
		if t {
			out.WriteString("true")
		} else {
			out.WriteString("false")
		}
	case nil:
		out.WriteString("null")
	}
	return nil
}

func writeJSONString(out *bytes.Buffer, s string, changed *bool) {
	clean, c := SanitizeImageText(s)
	*changed = *changed || c
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(clean)       // a string always encodes
	out.Truncate(out.Len() - 1) // the newline Encode writes
}
