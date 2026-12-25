package attachmentmedia

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/draw"
	"image/jpeg"
	"strconv"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/attachment"
)

const (
	frameSide = 320
	frameSize = 128 << 10
)

func (m mediaInput) video(ctx context.Context, budget int64) (sheetJPEG []byte, coverage string) {
	sheet := image.NewRGBA(image.Rect(0, 0, 3*frameSide, frameSide))
	var times []string
	for _, seconds := range []int{0, 5, 15} {
		if ctx.Err() != nil {
			break
		}
		at := strconv.Itoa(seconds)
		raw, err := m.decode(ctx, []string{"-ss", at}, []string{
			"-map", "0:V:0", "-frames:v", "1", "-an", "-sn", "-dn", "-threads", "1",
			"-vf", "scale=320:320:force_original_aspect_ratio=decrease", "-f", "image2pipe", "-c:v", "mjpeg", "-q:v", "4", "pipe:1",
		}, frameSize)
		if err != nil {
			continue
		}
		cfg, err := jpeg.DecodeConfig(bytes.NewReader(raw))
		if err != nil || cfg.Width < 1 || cfg.Height < 1 || cfg.Width > frameSide || cfg.Height > frameSide {
			continue
		}
		frame, err := jpeg.Decode(bytes.NewReader(raw))
		if err != nil {
			continue
		}
		pos := image.Pt(len(times)*frameSide+(frameSide-cfg.Width)/2, (frameSide-cfg.Height)/2)
		draw.Draw(sheet, frame.Bounds().Add(pos), frame, frame.Bounds().Min, draw.Src)
		times = append(times, at)
	}
	if len(times) == 0 {
		return nil, "no video frame could be decoded"
	}
	limit := min(budget, attachment.MaxVideoPreviewBytes)
	var out limitedOutput
	view := sheet.SubImage(image.Rect(0, 0, len(times)*frameSide, frameSide))
	for _, quality := range []int{76, 48, 24} {
		out.buffer.Reset()
		out.remaining = limit
		if err := jpeg.Encode(&out, view, &jpeg.Options{Quality: quality}); err == nil {
			return out.buffer.Bytes(), fmt.Sprintf("sampled still frames at %s seconds from the start, left to right; motion and unsampled portions were not reviewed", strings.Join(times, ", "))
		}
	}
	return nil, "the sampled video frames do not fit the remaining input budget"
}
