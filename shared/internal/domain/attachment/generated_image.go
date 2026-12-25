package attachment

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"

	xdraw "golang.org/x/image/draw"
)

// GeneratedImageLimit keeps the JPEG and its base64 encoding inside the machine transport limit.
const GeneratedImageLimit = 2 << 20

const (
	generatedImageEdge      = 2048
	generatedJPEGQuality    = 82
	generatedJPEGMinQuality = 50
)

// NormalizeGeneratedImage decodes a bounded PNG or JPEG and returns a bounded JPEG for chat delivery.
func NormalizeGeneratedImage(data []byte, limit int) ([]byte, error) {
	if len(data) == 0 || len(data) > 12<<20 || limit <= 0 || limit > GeneratedImageLimit {
		return nil, errors.New("invalid generated image size")
	}
	isPNG := bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n"))
	img, err := decodeGeneratedImage(data, isPNG)
	if err != nil {
		return nil, err
	}
	if isPNG {
		background := image.NewRGBA(img.Bounds())
		draw.Draw(background, background.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
		draw.Draw(background, background.Bounds(), img, img.Bounds().Min, draw.Over)
		img = background
	}
	return encodeGeneratedJPEG(img, limit)
}

// FitGeneratedJPEG validates the provider JPEG and fits it to the conversation's frozen byte limit.
// A usable JPEG already within the limit is returned byte for byte.
func FitGeneratedJPEG(data []byte, limit int) ([]byte, error) {
	if len(data) == 0 || len(data) > GeneratedImageLimit || limit <= 0 || limit > GeneratedImageLimit {
		return nil, errors.New("invalid generated image size")
	}
	img, err := decodeGeneratedImage(data, false)
	if err != nil {
		return nil, err
	}
	if len(data) <= limit {
		return data, nil
	}
	return encodeGeneratedJPEG(img, limit)
}

// ValidGeneratedJPEG checks that the provider returned one decodable, bounded image.
func ValidGeneratedJPEG(data []byte, limit int) bool {
	if len(data) == 0 || len(data) > limit {
		return false
	}
	_, err := decodeGeneratedImage(data, false)
	return err == nil
}

func decodeGeneratedImage(data []byte, isPNG bool) (image.Image, error) {
	reader := bytes.NewReader(data)
	decodeConfig, decode := jpeg.DecodeConfig, jpeg.Decode
	if isPNG {
		decodeConfig, decode = png.DecodeConfig, png.Decode
	}
	cfg, err := decodeConfig(reader)
	if err != nil || cfg.Width < 1 || cfg.Height < 1 || cfg.Width > generatedImageEdge || cfg.Height > generatedImageEdge {
		return nil, errors.New("invalid generated image dimensions")
	}
	reader.Reset(data)
	img, err := decode(reader)
	if err != nil {
		return nil, errors.New("unusable generated image")
	}
	return img, nil
}

func encodeGeneratedJPEG(img image.Image, limit int) ([]byte, error) {
	width, height := img.Bounds().Dx(), img.Bounds().Dy()
	longest := max(width, height)
	buf := limitedJPEG{limit: limit}
	for edge := longest; edge > 0; edge = edge * 3 / 4 {
		candidate := img
		if edge != longest {
			// Always resample from the original, keeping its aspect ratio to the nearest pixel.
			w := max(1, (width*edge+longest/2)/longest)
			h := max(1, (height*edge+longest/2)/longest)
			scaled := image.NewRGBA(image.Rect(0, 0, w, h))
			xdraw.CatmullRom.Scale(scaled, scaled.Bounds(), img, img.Bounds(), draw.Src, nil)
			candidate = scaled
		}
		best, err := bestGeneratedJPEG(candidate, &buf)
		if err != nil || best != nil {
			return best, err
		}
	}
	return nil, errGeneratedImageTooLarge
}

var errGeneratedImageTooLarge = errors.New("generated image exceeds the delivery limit")

type limitedJPEG struct {
	buf   bytes.Buffer
	limit int
}

func (w *limitedJPEG) Write(p []byte) (int, error) {
	if len(p) > w.limit-w.buf.Len() {
		return 0, errGeneratedImageTooLarge
	}
	return w.buf.Write(p)
}

func bestGeneratedJPEG(img image.Image, w *limitedJPEG) ([]byte, error) {
	var best []byte
	// Retain the current dimensions whenever quality 50 or better fits. Try the normal quality first.
	low, high := generatedJPEGMinQuality, generatedJPEGQuality
	for quality := high; low <= high; quality = low + (high-low)/2 {
		w.buf.Reset()
		err := jpeg.Encode(w, img, &jpeg.Options{Quality: quality})
		switch {
		case err == nil:
			if quality == generatedJPEGQuality {
				return bytes.Clone(w.buf.Bytes()), nil
			}
			best = append(best[:0], w.buf.Bytes()...)
			low = quality + 1
		case errors.Is(err, errGeneratedImageTooLarge):
			high = quality - 1
		default:
			return nil, err
		}
	}
	return best, nil
}
