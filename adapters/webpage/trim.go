package webpage

import (
	"bytes"
	"image"
	"image/draw"
	"image/png"
)

// What is kept around the content of a picture, and the least picture that is left.
const (
	trimMargin = 24
	trimWidth  = 320
	trimHeight = 200
)

// trimmed cuts the empty right and bottom of a picture: a preview shows the middle of it, and the middle of a short page is blank. A
// picture that cannot be read, or has nothing to cut, comes back as it was.
func trimmed(shot []byte) []byte {
	src, err := png.Decode(bytes.NewReader(shot))
	if err != nil {
		return shot
	}
	size := src.Bounds().Size()
	img := image.NewRGBA(image.Rectangle{Max: size})
	draw.Draw(img, img.Bounds(), src, src.Bounds().Min, draw.Src)
	empty := img.RGBAAt(size.X-1, size.Y-1)
	right, bottom := 0, 0
	for y := range size.Y {
		for x := size.X - 1; x >= right; x-- {
			if img.RGBAAt(x, y) != empty {
				right = x + 1
				break
			}
		}
		if row := img.Pix[y*img.Stride : y*img.Stride+4*size.X]; !uniform(row, [4]byte{empty.R, empty.G, empty.B, empty.A}) {
			bottom = y + 1
		}
	}
	width := min(size.X, max(right+trimMargin, trimWidth))
	height := min(size.Y, max(bottom+trimMargin, trimHeight))
	if width == size.X && height == size.Y {
		return shot
	}
	var out bytes.Buffer
	if png.Encode(&out, img.SubImage(image.Rect(0, 0, width, height))) != nil {
		return shot
	}
	return out.Bytes()
}

func uniform(row []byte, pixel [4]byte) bool {
	for i := 0; i+4 <= len(row); i += 4 {
		if [4]byte(row[i:i+4]) != pixel {
			return false
		}
	}
	return true
}
