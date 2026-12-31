package media

import "fmt"

// Variant names one stored rendition of a file.
type Variant string

// Variants of a file (D-44): the original bytes, a lightweight cover and
// a thumbnail. Documents and HEIC images have only the original. The cover of
// a round video message is its video and the thumbnail the still of it (D-278).
const (
	VariantOriginal  Variant = "original"
	VariantCover     Variant = "cover"
	VariantThumbnail Variant = "thumbnail"
)

// Longest side, in pixels, of the image variants the server builds.
const (
	CoverMaxSide     = 1280
	ThumbnailMaxSide = 320
)

// ParseVariant converts a path segment into a Variant and rejects unknown
// values with a validation error.
func ParseVariant(raw string) (Variant, error) {
	switch v := Variant(raw); v {
	case VariantOriginal, VariantCover, VariantThumbnail:
		return v, nil
	default:
		return "", newValidationError("variant", fmt.Sprintf("unknown value %q", raw))
	}
}

// Derived is what image processing yields for an image whose type has
// Variants: the pixel size of the original and the encoded cover and
// thumbnail in [VariantMIME].
type Derived struct {
	Width     int
	Height    int
	Cover     []byte
	Thumbnail []byte
	// Placeholder is the base64 ThumbHash of the image, empty when none was
	// computed. It is stored with the file and sent to clients as the
	// instant preview shown before the real variant arrives.
	Placeholder string
}
