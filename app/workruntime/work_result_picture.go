package workruntime

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"os"

	"golang.org/x/image/draw"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
)

const (
	shotFileMax   = 25 << 20
	shotPixelsMax = 40_000_000
	shotWidth     = 800
	shotHeight    = 1200
)

// reducedPicture reads a PNG picture and returns a JPEG of at most workbridgev1.MaxResultShotBytes: the top of the page, not wider than shotWidth.
func reducedPicture(path string) ([]byte, error) {
	f, err := os.Open(path) //nolint:gosec // a picture in the private store of the checks
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(io.LimitReader(f, shotFileMax+1))
	if err != nil {
		return nil, err
	}
	size, err := png.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	if len(raw) > shotFileMax || size.Width < 1 || size.Height < 1 || size.Width > shotPixelsMax/size.Height {
		return nil, errors.New("the picture is too large")
	}
	src, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	for width := min(size.Width, shotWidth); width >= 160; width = width * 3 / 4 {
		scale := float64(width) / float64(size.Width)
		height := min(max(int(float64(size.Height)*scale), 1), shotHeight)
		from := src.Bounds()
		from.Max.Y = min(from.Max.Y, from.Min.Y+int(float64(height)/scale)+1)
		dst := image.NewRGBA(image.Rect(0, 0, width, height))
		draw.Draw(dst, dst.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
		draw.ApproxBiLinear.Scale(dst, dst.Bounds(), src, from, draw.Over, nil)
		for _, quality := range []int{80, 60} {
			var out bytes.Buffer
			if err := jpeg.Encode(&out, dst, &jpeg.Options{Quality: quality}); err != nil {
				return nil, err
			}
			if out.Len() <= workbridgev1.MaxResultShotBytes {
				return out.Bytes(), nil
			}
		}
	}
	return nil, errors.New("the picture could not be reduced")
}
