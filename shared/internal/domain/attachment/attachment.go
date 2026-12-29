package attachment

import (
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/media"
)

// Kind tells an executor whether one attachment is an image, delivered as
// an image content block when the executor accepts one, or a document,
// delivered as extracted text.
type Kind string

// Kinds of attachment an executor is told about.
const (
	KindAudio    Kind = "audio"
	KindImage    Kind = "image"
	KindDocument Kind = "document"
)

// Status is how completely one attachment's content reached the executor.
// An executor must show a non-"full" status to the model explicitly (block
// C requirement: an agent must not act as though it studied a file it did
// not); [Deliver] and the callers of [ExtractText] are the only place that
// choose it.
type Status string

// Delivery statuses of an attachment.
const (
	// StatusNotRead is inventory metadata; no content has been opened or delivered.
	StatusNotRead Status = "not_read"
	// StatusFull reports that the whole attachment (the image bytes, or
	// every rune the extractor produced) reached the executor.
	StatusFull Status = "full"
	// StatusPartial reports that only part of the attachment reached the
	// executor: the extracted text was cut to [MaxExtractedRunes], or the
	// extractor is known to read only part of the format's content
	// (workbook and slide text, without numbers, formulas or notes).
	StatusPartial Status = "partial"
	// StatusUnsupported reports that the server never attempts to read
	// this attachment's content: an image type no content block accepts,
	// an oversized file, or a document format with no extractor (generic
	// archives, see [ExtractableFormat]).
	StatusUnsupported Status = "unsupported"
	// StatusUnreadable reports that the server attempted to read the
	// attachment and failed: the object is missing from storage, the
	// declared format's structure could not be parsed, or a PDF holds no
	// text it can read (a scan, an encrypted file; see [UnreadableReason]).
	StatusUnreadable Status = "unreadable"
)

// Fetch is the short-lived internal address the runner uses to pull one
// attachment's bytes (the original image, or the already-extracted
// document text) while a run is executing. It is present only for an
// attachment whose Status is [StatusFull] or [StatusPartial]; nothing is
// ever fetched for [StatusUnsupported] or [StatusUnreadable]. URL already
// carries the run, the media id, the expiry and the signed token as query
// parameters — the executor host calls it exactly as given, alongside the
// shared X-Attachment-Fetch-Key header.
type Fetch struct {
	URL       string    `json:"url"`
	ExpiresAt time.Time `json:"expiresAt"`
}

// Attachment is what a run request tells an executor about one file
// attached to a message the agent may see. It carries metadata only —
// never the bytes or the extracted text, which the runner fetches
// separately through Fetch while the run executes — so that durable job
// storage never holds attachment content. Reason explains a non-"full"
// Status in Russian, ready for the marking the runner adds to the prompt
// next to the file→message link (MessageID).
type Attachment struct {
	MediaID   string `json:"mediaId"`
	Name      string `json:"name"`
	MIME      string `json:"mime"`
	SizeBytes int64  `json:"sizeBytes"`
	MessageID string `json:"messageId"`
	Kind      Kind   `json:"kind"`
	Status    Status `json:"status"`
	Reason    string `json:"reason,omitempty"`
	Fetch     *Fetch `json:"fetch,omitempty"`
}

// Delivery bounds, chosen as constants rather than configuration: raising
// them changes prompt size and executor turnaround for every agent at
// once, which is a product decision to revisit deliberately, not a
// deployment knob.
const (
	// MaxImageBytes is the largest original image size embedded as an
	// image content block. Vision input is base64-encoded (roughly a
	// third larger than the original) and counts toward the model's
	// context on every turn; past this bound the attachment is marked
	// [StatusUnsupported] instead of silently growing prompt size and
	// turn latency for every agent that reads the message.
	MaxImageBytes int64 = 5 << 20 // 5 MiB

	// MaxDocumentSourceBytes is the largest original file size the server
	// attempts to extract text from. It is well under the default
	// MEDIA_MAX_BYTES (25 MiB) so extraction cost stays bounded even for
	// the largest attachment the upload path accepts; a bigger source is
	// marked [StatusUnsupported] without being opened.
	MaxDocumentSourceBytes int64 = 15 << 20 // 15 MiB

	// MaxExtractedRunes bounds the extracted text handed to an executor —
	// a conservative few-thousand-token budget so one attachment cannot
	// crowd the rest of the prompt out of the turn. A longer extraction is
	// cut to this length and marked [StatusPartial].
	MaxExtractedRunes = 20000

	// MaxAttachmentsPerRun bounds how many attachments may actually be
	// delivered (Status [StatusFull] or [StatusPartial]) to one executor
	// turn, regardless of kind. A run's history can span up to
	// AGENTS_HISTORY_MESSAGES messages, each carrying up to
	// media.Limits.MaxAttachments (10) files; without a per-run cap a
	// single file-heavy thread could still grow one turn's prompt to
	// dozens of content blocks. 12 comfortably covers a realistic
	// single question (an image or two plus a couple of supporting
	// documents) while staying far below that worst case. Attachments
	// past the cap — the oldest, lowest-priority ones once the newest
	// message's own files are counted first — are marked
	// [StatusUnsupported] with a reason naming the limit, never silently
	// dropped from the run request.
	MaxAttachmentsPerRun = 12

	// MaxImageBytesPerRunTotal bounds the summed original size of every
	// image actually delivered ([StatusFull]) in one turn. It is
	// independent from the per-image [MaxImageBytes]: several images each
	// just under that bound could otherwise still accumulate into a
	// multi-megabyte, mostly-base64 turn, which grows every request's
	// size and inference latency once per turn rather than once per
	// file. 20 MiB admits about four full-size images — a practical
	// ceiling for one question — before later (older) images are marked
	// [StatusUnsupported] by the run-level limit instead of the model's
	// own bound.
	MaxImageBytesPerRunTotal int64 = 20 << 20 // 20 MiB

	// MaxDocumentRunesPerRunTotal bounds the summed length of every
	// document's delivered text ([StatusFull] or [StatusPartial]) in one
	// turn, independent from the per-document [MaxExtractedRunes] for the
	// same reason: several documents just under that bound must not still
	// exceed the turn's overall context budget. Five times
	// MaxExtractedRunes admits about five full-size documents.
	MaxDocumentRunesPerRunTotal = 5 * MaxExtractedRunes
)

// RunLimitReason explains, in Russian and ready for the agent-facing
// marking, that an attachment was not delivered only because a run-level
// cap ([MaxAttachmentsPerRun], [MaxImageBytesPerRunTotal] or
// [MaxDocumentRunesPerRunTotal]) was already spent by higher-priority
// (more recent) attachments of the same turn — never because the
// attachment itself is unreadable or unsupported. what names the
// exhausted resource, e.g. "number of attachments", "size of images" or
// "size of document text".
func RunLimitReason(what string) string {
	return "не передано: лимит за один ответ (" + what + ")"
}

// IsImageBlockMIME reports whether mime is one of the image content types
// an executor's native image content block accepts (Claude's
// Base64ImageSource; Codex's local_image reads common raster formats from
// disk). A type outside this set — notably HEIC, allowed for upload but
// not for vision input — is marked [StatusUnsupported] for [KindImage]
// rather than guessed at.
func IsImageBlockMIME(mime string) bool {
	switch mime {
	case media.MIMEJPEG, media.MIMEPNG, media.MIMEWebP, media.MIMEGIF:
		return true
	default:
		return false
	}
}
