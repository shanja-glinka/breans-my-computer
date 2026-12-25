package attachment

import (
	"context"
	"io"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/media"
)

// AVReader is the local decoder contract shared by Core and the Work host.
// The caller owns source and has already checked its scope. A zero budget
// disables the corresponding representation.
type AVReader interface {
	ReadAV(ctx context.Context, source io.Reader, mime string, size, imageBudget, textBudget int64) AVPreview
}

// AVPreview is the result of reading audio, video, or both. Samples and automated
// transcripts are always partial. Unavailable representations contain no data.
type AVPreview struct {
	Status Status
	Reason string
	Text   string
	JPEG   []byte
}

// MaxVideoPreviewBytes bounds the JPEG contact sheet delivered with a live input.
const MaxVideoPreviewBytes int64 = 384 << 10

// IsVideo reports whether the canonical media type is an accepted video container.
func IsVideo(mime string) bool {
	return mime == media.MIMEMP4 || mime == media.MIMEQuickTime || mime == media.MIMEWebM
}

// IsAV reports whether the canonical media type is an accepted audio or video format.
func IsAV(mime string) bool {
	switch mime {
	case media.MIMEMP3, media.MIMEWAV, media.MIMEOgg, media.MIMEFLAC, media.MIMEM4A:
		return true
	default:
		return IsVideo(mime)
	}
}
