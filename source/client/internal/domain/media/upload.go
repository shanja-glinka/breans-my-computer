package media

import "path"

// ForUploadAttempt returns metadata with an isolated namespace for one attempt.
// The logical media ID stays stable; an earlier failed attempt cannot delete the
// bytes later accepted for that ID. Both identifiers are server-owned segments.
func (m Media) ForUploadAttempt(attemptID string) (Media, error) {
	if !objectSegment(m.ID) || !objectSegment(attemptID) {
		return Media{}, newValidationError("id", "invalid upload attempt identity")
	}
	base := "media/" + m.ID + "/attempts/" + attemptID + "/"
	m.OriginalKey = base + string(VariantOriginal) + path.Ext(m.OriginalKey)
	if m.CoverKey != "" {
		m.CoverKey = base + "cover.jpg"
	}
	if m.ThumbnailKey != "" {
		m.ThumbnailKey = base + "thumbnail.jpg"
	}
	return m, nil
}

func objectSegment(s string) bool {
	if s == "" || len(s) > 128 {
		return false
	}
	for _, r := range s {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '_' {
			return false
		}
	}
	return true
}

// UploadCleanup contains the durable keys of a claimed failed upload attempt.
// It is internal accounting, never a ready file or a browser projection.
type UploadCleanup struct {
	AttemptID    string
	MediaID      string
	OwnerID      string
	OriginalKey  string
	CoverKey     string
	ThumbnailKey string
	Attempts     int
}

// Keys returns every rendition owned by this exact upload attempt.
func (c UploadCleanup) Keys() []string {
	return (Media{OriginalKey: c.OriginalKey, CoverKey: c.CoverKey, ThumbnailKey: c.ThumbnailKey}).Keys()
}
