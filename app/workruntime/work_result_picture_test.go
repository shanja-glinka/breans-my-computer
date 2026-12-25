package workruntime

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
)

// TestThePictureOfAPageAlwaysFitsItsAnswer: a page of noise, the worst picture there is, still becomes a picture the exchange takes.
func TestThePictureOfAPageAlwaysFitsItsAnswer(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 1280, 2400))
	r := rand.New(rand.NewPCG(1, 2))
	for y := range 2400 {
		for x := range 1280 {
			img.Set(x, y, color.RGBA{R: uint8(r.IntN(256)), G: uint8(r.IntN(256)), B: uint8(r.IntN(256)), A: 255})
		}
	}
	var raw bytes.Buffer
	if err := png.Encode(&raw, img); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "page.png")
	if err := os.WriteFile(path, raw.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := reducedPicture(path)
	if err != nil {
		t.Fatal(err)
	}
	small, err := jpeg.Decode(bytes.NewReader(out))
	if err != nil || len(out) > workbridgev1.MaxResultShotBytes || small.Bounds().Dx() > shotWidth {
		t.Fatalf("%d bytes, %v", len(out), err)
	}
}
