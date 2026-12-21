// This file finds raw image payloads in text and removes them (D-156 point 6: a snapshot goes only to the local CLI process and the provider, never
// into a journal, receipt, result or log). It guards against an accidental echo of image data, not against a model that re-encodes pixels in a
// form of its own. The functions are pure.

package orchestration

import (
	"encoding/base64"
	"strings"
)

const (
	// ImageDataRemoved replaces image data in a text.
	ImageDataRemoved = "[image data removed]"
	// minRun is the shortest run of base64 characters a diagnostic takes for image data without anything else that marks it: a payload cut in
	// the middle has lost its data URL and its signature. Hashes and ids are shorter. Answers do not use this rule (see image_answer.go).
	minRun = 128
	// signatureChars is how much base64 is decoded to read the signature of an image: 12 bytes, enough for the WebP RIFF/WEBP header.
	signatureChars = 16
)

func isBase64Byte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '+' || c == '/' || c == '='
}

func isHex(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

// percentAt reports whether s[i:] starts with a percent escape (%XX).
func percentAt(s string, i int) bool {
	return i+2 < len(s) && s[i] == '%' && isHex(s[i+1]) && isHex(s[i+2])
}

// percentDecode decodes the valid %XX escapes of s and leaves anything else as it is.
func percentDecode(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	var out strings.Builder
	for i := 0; i < len(s); i++ {
		if percentAt(s, i) {
			out.WriteByte(unhex(s[i+1])<<4 | unhex(s[i+2]))
			i += 2
			continue
		}
		out.WriteByte(s[i])
	}
	return out.String()
}

func unhex(c byte) byte {
	switch {
	case c >= '0' && c <= '9':
		return c - '0'
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10
	default:
		return c - 'A' + 10
	}
}

// isImageSignature reports whether b starts as a PNG, JPEG, GIF or WebP file does.
func isImageSignature(b []byte) bool {
	s := string(b)
	return strings.HasPrefix(s, "\x89PNG\r\n\x1a\n") || strings.HasPrefix(s, "\xff\xd8\xff") || strings.HasPrefix(s, "GIF87a") || strings.HasPrefix(s, "GIF89a") ||
		len(s) >= 12 && strings.HasPrefix(s, "RIFF") && s[8:12] == "WEBP"
}

// decodesToImage reports whether the run of base64 (standard or URL alphabet, with or without padding) decodes to bytes that start with an image
// signature. Only the first [signatureChars] characters are decoded.
func decodesToImage(run string) bool {
	head := strings.TrimRight(run[:min(len(run), signatureChars)], "=")
	head = head[:len(head)/4*4]
	if head == "" {
		// A run shorter than four characters is a JPEG at most cut in its signature: "/9j" is no image.
		return false
	}
	for _, enc := range []*base64.Encoding{base64.RawStdEncoding, base64.RawURLEncoding} {
		if b, err := enc.DecodeString(head); err == nil && isImageSignature(b) {
			return true
		}
	}
	return false
}

// ImagePayloadBytes is how many bytes of a CLI stream the data of one image block takes when it is an image: standard base64 (with its padding
// only at the end) whose first bytes are a PNG, JPEG, GIF or WebP signature. Anything else — an empty or missing data, text, a run of "A" or "="
// characters — is 0, so it stays charged as text. The process host charges these bytes, and only these, to the image allowance of a turn
// (Turn.ImageAllowance of ports/orchestration). The check reads the whole alphabet once and decodes only the signature.
func ImagePayloadBytes(data string) int {
	body := strings.TrimRight(data, "=")
	if pad := len(data) - len(body); pad > 2 || pad > 0 && len(data)%4 != 0 || len(body)%4 == 1 {
		return 0
	}
	for i := 0; i < len(body); i++ {
		if c := body[i]; c == '=' || !isBase64Byte(c) {
			return 0
		}
	}
	head := body[:min(len(body), signatureChars)]
	head = head[:len(head)/4*4]
	if head == "" {
		return 0
	}
	b, err := base64.RawStdEncoding.DecodeString(head)
	if err != nil || !isImageSignature(b) {
		return 0
	}
	return len(data)
}

// base64Run is the end of the run of base64 characters of s that starts at i; an escaped slash of JSON ("\/") and a percent escape belong to it.
func base64Run(s string, i int) int {
	for i < len(s) {
		switch {
		case isBase64Byte(s[i]):
			i++
		case s[i] == '\\' && i+1 < len(s) && s[i+1] == '/':
			i += 2
		case percentAt(s, i):
			i += 3
		default:
			return i
		}
	}
	return i
}

// isDataURL reports whether s starts with the data URL of an image in any spelling a diagnostic carries it: data:image/ in any case, with its
// slash escaped for JSON, or with any of its characters percent-encoded.
func isDataURL(s string) bool {
	if len(s) < 4 || !strings.EqualFold(s[:4], "data") {
		return false
	}
	head := percentDecode(s[:min(len(s), 40)])
	head = strings.ReplaceAll(head, "\\/", "/")
	return len(head) >= 11 && strings.EqualFold(head[:11], "data:image/")
}

// dataURLEnd is the end of the data URL of an image that starts at i: its type, parameters, comma and data, however short, cut, escaped or
// percent-encoded. It runs over every character a media type, its parameters, base64 (both alphabets) and a percent escape use.
func dataURLEnd(s string, i int) int {
	j := i + 4
	for j < len(s) {
		c := s[j]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte(".+-_;=:/%\\,", c) >= 0 {
			j++
			continue
		}
		break
	}
	return j
}

// hasImageMagic reports whether a run of base64 of a diagnostic starts as an image does: its first characters, with JSON slash escapes and percent
// escapes undone, decode to a PNG, JPEG, GIF or WebP signature. Such a run is an image whatever its length, a one-pixel image included.
func hasImageMagic(run string) bool {
	return decodesToImage(percentDecode(strings.ReplaceAll(run, "\\/", "/")))
}

// RedactImageData returns a diagnostic without image data, each piece replaced by [ImageDataRemoved]: a data URL of an image whatever its length
// or spelling (cut, slash-escaped, percent-encoded); a run of base64 that decodes to an image signature, whatever its length; and any other run of
// at least 128 base64 characters (a payload cut in the middle). It is the broad guard of a text before an operator log; an answer is cleaned by
// [SanitizeImageText] and [SanitizeImageJSON] instead, which keep long ordinary values.
func RedactImageData(s string) string {
	if s == "" {
		return s
	}
	var out strings.Builder
	for i := 0; i < len(s); {
		if isDataURL(s[i:]) {
			out.WriteString(ImageDataRemoved)
			i = dataURLEnd(s, i)
			continue
		}
		j := base64Run(s, i)
		if j == i {
			out.WriteByte(s[i])
			i++
			continue
		}
		// A data URL glued to a word before it ("metadata:image/...") is found at its own start: the run stops before it.
		if k := strings.LastIndex(strings.ToLower(s[i:j]), "data"); k > 0 && isDataURL(s[i+k:]) {
			j = i + k
		}
		if run := s[i:j]; j-i >= minRun || hasImageMagic(run) {
			out.WriteString(ImageDataRemoved)
		} else {
			out.WriteString(run)
		}
		i = j
	}
	return out.String()
}
