package personalrelease

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
)

// Sizes of the documents this package reads. They bound the work done on bytes
// that have not been authenticated yet.
const (
	// MaxManifestBytes caps release.json; a larger document is rejected before it is decoded.
	MaxManifestBytes = 64 << 10
	// MaxTransitionBytes caps one keys/<n>.json document.
	MaxTransitionBytes = 4 << 10
	// MaxKeyFileBytes caps release-keys.json.
	MaxKeyFileBytes = 16 << 10
	// MaxSignatureBytes caps the text of a signature file after surrounding whitespace is removed.
	MaxSignatureBytes = 128
)

// SchemaVersion is the only schema number of the documents in this package.
const SchemaVersion = 1

// keyLength is the size of an ed25519 public key in bytes.
const keyLength = 32

// strictDecode decodes one JSON document into v. It rejects every member name that is not spelled exactly as
// the Go struct's json tag (encoding/json would match "Schema" to "schema"), duplicate object keys, unknown
// fields and bytes after the document. Callers check the size of raw before they call it.
func strictDecode(raw []byte, v any) error {
	if err := checkShape(raw, reflect.TypeOf(v)); err != nil {
		return fmt.Errorf("%w: %s", ErrInvalid, err.Error())
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("%w: %s", ErrInvalid, err.Error())
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return fmt.Errorf("%w: data after the document", ErrInvalid)
	}
	return nil
}

// checkShape walks the JSON tokens of raw against the Go type t that will receive them. An object must
// name only fields of the struct, each spelled as its json tag, and must not repeat a name; an array
// must hold the element type of a slice; a scalar is left to the decoder to type-check.
func checkShape(raw []byte, t reflect.Type) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	return checkValue(dec, t)
}

// checkValue checks one JSON value read from dec against t and consumes it.
func checkValue(dec *json.Decoder, t reflect.Type) error {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch {
	case delim == '{' && t.Kind() == reflect.Struct:
		return checkObject(dec, t)
	case delim == '[' && t.Kind() == reflect.Slice:
		for dec.More() {
			if err := checkValue(dec, t.Elem()); err != nil {
				return err
			}
		}
		_, err := dec.Token()
		return err
	default:
		return errors.New("value has the wrong JSON kind")
	}
}

// checkObject checks the members of one JSON object against the fields of struct type t.
func checkObject(dec *json.Decoder, t reflect.Type) error {
	seen := make(map[string]bool)
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return err
		}
		name, _ := keyTok.(string)
		if seen[name] {
			return errors.New("duplicate object key")
		}
		seen[name] = true
		field, ok := jsonField(t, name)
		if !ok {
			return errors.New("unknown field")
		}
		if err := checkValue(dec, field.Type); err != nil {
			return err
		}
	}
	_, err := dec.Token()
	return err
}

// jsonField returns the exported field of struct type t whose json name is exactly name.
func jsonField(t reflect.Type, name string) (reflect.StructField, bool) {
	for f := range t.Fields() {
		if !f.IsExported() {
			continue
		}
		tag, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if tag == "-" {
			continue
		}
		if tag == "" {
			tag = f.Name
		}
		if tag == name {
			return f, true
		}
	}
	return reflect.StructField{}, false
}

// encodeKey returns the standard base64 form of a public key.
func encodeKey(pub []byte) string {
	return base64.StdEncoding.EncodeToString(pub)
}

// decodeKey parses the standard base64 form of a 32-byte public key and rejects other lengths and
// non-canonical encodings.
func decodeKey(text string) ([]byte, error) {
	pub, err := decodeCanonical(text, keyLength)
	if err != nil {
		return nil, fmt.Errorf("%w: public key must be 32 bytes of base64", ErrInvalid)
	}
	return pub, nil
}

// decodeCanonical decodes standard base64 text into exactly want bytes. Strict mode alone ignores embedded CR and
// LF, so the decoded bytes are encoded again and must reproduce the text exactly; any other spelling is refused.
func decodeCanonical(text string, want int) ([]byte, error) {
	raw, err := base64.StdEncoding.Strict().DecodeString(text)
	if err != nil || len(raw) != want || base64.StdEncoding.EncodeToString(raw) != text {
		return nil, errors.New("not canonical base64 of the expected length")
	}
	return raw, nil
}
