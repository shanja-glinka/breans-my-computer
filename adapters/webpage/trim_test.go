package webpage

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"testing"
)

// TestAShortPageLeavesNoBlankPicture: the preview of a picture is its middle, which was white for a page in the corner of the window.
func TestAShortPageLeavesNoBlankPicture(t *testing.T) {
	shot := func(content image.Rectangle) image.Point {
		img := image.NewRGBA(image.Rect(0, 0, 1280, 800))
		draw.Draw(img, img.Bounds(), image.White, image.Point{}, draw.Src)
		draw.Draw(img, content, image.NewUniform(color.Black), image.Point{}, draw.Src)
		var raw bytes.Buffer
		if err := png.Encode(&raw, img); err != nil {
			t.Fatal(err)
		}
		out, err := png.Decode(bytes.NewReader(trimmed(raw.Bytes())))
		if err != nil {
			t.Fatal(err)
		}
		return out.Bounds().Size()
	}
	for name, c := range map[string]struct {
		content image.Rectangle
		want    image.Point
	}{
		"a corner":     {image.Rect(8, 20, 500, 314), image.Pt(524, 338)},
		"almost empty": {image.Rect(0, 0, 10, 10), image.Pt(trimWidth, trimHeight)},
		"a whole page": {image.Rect(0, 0, 1280, 790), image.Pt(1280, 800)},
	} {
		if got := shot(c.content); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
	if got := trimmed([]byte("not a picture")); string(got) != "not a picture" {
		t.Error("an unreadable picture was changed")
	}
}
