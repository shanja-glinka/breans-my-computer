package media

import (
	"fmt"
	"path"
	"strings"
	"time"
	"unicode/utf8"
)

// MaxFileNameLength bounds the stored file name in runes.
const MaxFileNameLength = 255

// Media is one uploaded file. Width and Height are 0 when unknown (documents,
// HEIC); a recording has them only as a round video message (D-278). CoverKey
// and ThumbnailKey are empty when no variant is stored.
// ThreadID and MessageID are empty until the file is attached to a message;
// an attached file inherits the access of its thread. IsAvatar is true while
// the file is the profile picture of a user (users.avatar_media_id points at
// it); such a file is readable by every admitted user and is not deleted on
// its own. The flag is derived from the users table when the row is read,
// never stored on the file.
type Media struct {
	// Voice holds the measured facts during publication only.
	Voice        *VoiceFacts
	ID           string
	OwnerID      string
	Kind         Kind
	MIMEType     string
	FileName     string
	SizeBytes    int64
	Width        int
	Height       int
	OriginalKey  string
	CoverKey     string
	ThumbnailKey string
	// Placeholder is the base64 ThumbHash of an image (at most 40 decoded
	// bytes); empty for documents, HEIC and files uploaded before the
	// placeholder existed. It is never backfilled.
	Placeholder string
	Icon        Icon
	ThreadID    string
	MessageID   string
	IsAvatar    bool
	CreatedAt   time.Time
	// Bound is true while a binding is prepared or confirmed (IMPL-044 §8; a
	// work file holds its object by a binding of the origin workfile, IMPL-071
	// P7): the file is then pinned like an attached one. Conversations are the
	// scopes of confirmed Messenger bindings only; readers outside the owner
	// are decided by Messenger for those conversations, and a work file binding
	// adds none.
	Bound         bool
	Conversations []string
	// WorkFilePrivate is the permanent privacy mark of an object that was the
	// root outbound file of a Work (IMPL-071 P7, D-144, table work_private_media).
	// It is an access rule, not a holder: set once and never removed while the
	// object lives, whatever happens to the work files that held it. The generic
	// media routes never serve a marked object by ownership; a conversation reads
	// it only through a confirmed Messenger binding (Conversations); the ordinary
	// attachment (Messenger, thread, profile picture) refuses it. It opens for the
	// work thread through the check of the concrete anchored text. The flag is
	// read with the bindings, never stored on the file.
	WorkFilePrivate bool
	// ConversationPrivate is the permanent mark of any binding to a private conversation; ownership never opens it.
	ConversationPrivate bool
}

// NewInput is what a constructor needs for a freshly uploaded file. Derived
// is nil when the type has no variants.
type NewInput struct {
	ID       string
	OwnerID  string
	Type     Type
	FileName string
	Size     int64
	Derived  *Derived
}

// Limits are the configurable bounds of uploads and attachments (D-44:
// limits live in one place on the backend). The pixel bound of image
// processing is configured on the image processor adapter.
type Limits struct {
	// MaxBytes is the largest accepted file size.
	MaxBytes int64

	// MaxAttachments is how many files one message may carry.
	MaxAttachments int
}

// CheckAttachments validates the attachment identifiers of one message:
// at most MaxAttachments, none blank, none repeated. It returns a
// validation error on the field attachmentIds. Whether each id names an
// unattached file of the author is checked by the repository at write time.
func (l Limits) CheckAttachments(ids []string) error {
	if len(ids) > l.MaxAttachments {
		return newValidationError("attachmentIds", fmt.Sprintf("at most %d attachments", l.MaxAttachments))
	}
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if strings.TrimSpace(id) == "" {
			return newValidationError("attachmentIds", "must not contain blank ids")
		}
		if _, dup := seen[id]; dup {
			return newValidationError("attachmentIds", "must not repeat an id")
		}
		seen[id] = struct{}{}
	}
	return nil
}

// CheckSize reports [ErrTooLarge] when size exceeds the limit and a
// validation error when it is not positive.
func (l Limits) CheckSize(size int64) error {
	if size <= 0 {
		return newValidationError("file", "is empty")
	}
	if size > l.MaxBytes {
		return ErrTooLarge
	}
	return nil
}

// New builds a Media for in with object keys derived from its id. It
// returns a validation error for empty identifiers or an unknown type and
// [ErrTooLarge] through limits. The file name is reduced to its base name,
// trimmed and bounded; an empty name becomes "file.<ext>".
func New(in NewInput, limits Limits, now time.Time) (Media, error) {
	if in.ID == "" {
		return Media{}, newValidationError("id", "must not be empty")
	}
	if in.OwnerID == "" {
		return Media{}, newValidationError("ownerId", "must not be empty")
	}
	if _, ok := StoredTypeOf(in.Type.MIME); !ok {
		return Media{}, newValidationError("type", fmt.Sprintf("unknown MIME %q", in.Type.MIME))
	}
	if err := limits.CheckSize(in.Size); err != nil {
		return Media{}, err
	}
	m := Media{
		ID:          in.ID,
		OwnerID:     in.OwnerID,
		Kind:        in.Type.Kind,
		MIMEType:    in.Type.MIME,
		FileName:    normaliseFileName(in.FileName, in.Type.Extension),
		SizeBytes:   in.Size,
		OriginalKey: ObjectKey(in.ID, VariantOriginal, in.Type.Extension),
		Icon:        in.Type.Icon,
		CreatedAt:   now,
	}
	if in.Derived != nil {
		m.Width, m.Height = in.Derived.Width, in.Derived.Height
		m.CoverKey = ObjectKey(in.ID, VariantCover, "jpg")
		m.ThumbnailKey = ObjectKey(in.ID, VariantThumbnail, "jpg")
		m.Placeholder = in.Derived.Placeholder
	}
	return m, nil
}

// ObjectKey is the storage key of one variant: media/<id>/<variant>.<ext>.
func ObjectKey(id string, v Variant, ext string) string {
	return "media/" + id + "/" + string(v) + "." + ext
}

// normaliseFileName keeps the base name of a client path, trims it, bounds
// it and falls back to "file.<ext>" when nothing usable remains.
func normaliseFileName(name, ext string) string {
	name = path.Base(strings.ReplaceAll(name, "\\", "/"))
	name = strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, name))
	if name == "" || name == "." || name == "/" {
		return "file." + ext
	}
	if utf8.RuneCountInString(name) > MaxFileNameLength {
		runes := []rune(name)
		name = string(runes[:MaxFileNameLength])
	}
	return name
}

// IsAttached reports whether the file belongs to a message or is a profile
// picture; an attached file is never deleted or attached again on its own.
func (m Media) IsAttached() bool {
	return m.IsInThread() || m.IsAvatar || m.Bound
}

// IsInThread reports whether the file belongs to a message of a thread, in
// which case reading it follows the access rule of that thread.
func (m Media) IsInThread() bool {
	return m.ThreadID != "" || m.MessageID != ""
}

// HasThumbnail reports whether a thumbnail is stored for the file: true for
// images the server could decode, false for documents and HEIC.
func (m Media) HasThumbnail() bool {
	return m.ThumbnailKey != ""
}

// IsOwner reports whether userID uploaded the file.
func (m Media) IsOwner(userID string) bool {
	return m.OwnerID == userID
}

// Key returns the storage key of v and false when that variant is not
// stored for the file.
func (m Media) Key(v Variant) (string, bool) {
	switch v {
	case VariantOriginal:
		return m.OriginalKey, m.OriginalKey != ""
	case VariantCover:
		return m.CoverKey, m.CoverKey != ""
	case VariantThumbnail:
		return m.ThumbnailKey, m.ThumbnailKey != ""
	default:
		return "", false
	}
}

// ContentType returns the MIME type served for v: the original type for
// the original bytes and [VariantMIME] for built variants. The cover of a
// round video message is a video, and the extension of its key names the type.
func (m Media) ContentType(v Variant) string {
	if v == VariantOriginal {
		return m.MIMEType
	}
	if v == VariantCover {
		switch path.Ext(m.CoverKey) {
		case ".mp4":
			return MIMEMP4
		case ".webm":
			return MIMEWebM
		}
	}
	return VariantMIME
}

// Keys lists every stored object key of the file, original first.
func (m Media) Keys() []string {
	keys := []string{m.OriginalKey}
	if m.CoverKey != "" {
		keys = append(keys, m.CoverKey)
	}
	if m.ThumbnailKey != "" {
		keys = append(keys, m.ThumbnailKey)
	}
	return keys
}

// VoiceFacts identifies a Breans recording. Peaks are on the absolute scale of D-270.
type VoiceFacts struct {
	DurationMs int    `json:"durationMs"`
	Peaks      []byte `json:"peaks"`
	LimitMs    int    `json:"limitMs"`
}
