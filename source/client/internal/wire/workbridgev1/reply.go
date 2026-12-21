package workbridgev1

import (
	"strings"
	"unicode/utf8"
)

// The reply block of a message of a person (IMPL-071 П8, D-145): the message the person replied to and the chain above it, as the
// Messenger of the conversation froze it when it accepted the message. Core keeps the bytes it was given and hands them to the
// computer in AcceptMessageArgs.Reply; the computer shows them to the agent as quoted data of their authors, never as instructions.

// CapabilityWorkReplyV1 is announced by a computer whose local core takes AcceptMessageArgs.Reply and shows it in the data layer of the
// turn. Core hands a command that carries a reply block only to a computer announcing it (an older computer refuses an unknown field
// for good), and does not re-encode the block into the text of the message.
const CapabilityWorkReplyV1 = "work_reply_v1"

// Bounds of a reply block. They equal the bounds Messenger packs the block into (domain/conversation.ReplyBlockBytes and its
// siblings); a block that exceeds them did not come from Messenger.
const (
	// MaxReplyEntries is the depth of the chain shown, the replied message included.
	MaxReplyEntries = 3
	// MaxReplyBlockBytes bounds the encoded block of one command.
	MaxReplyBlockBytes = 12 << 10
	// MaxReplyParentRunes and MaxReplyAncestorRunes bound the excerpt of the replied message and of every ancestor above it.
	MaxReplyParentRunes   = 2000
	MaxReplyAncestorRunes = 400
	// MaxReplyFiles bounds the files listed for one quoted message, and the reply resources of one command.
	MaxReplyFiles = 10
)

// States of a quoted message. A tombstone carries an id and its state only, and ends the chain.
const (
	ReplyStateLive        = "live"
	ReplyStateDeleted     = "deleted"
	ReplyStateUnavailable = "unavailable"
)

// ReplyFile is one file of a quoted message as Messenger bound it to that revision. BindingKey is the exact binding of the file to
// the message. ID and SHA256 are set by Core for the files of the replied message it holds as reply resources (the computer fetches
// them by that id, as the files of the message); the files of an ancestor, and the ones beyond the limit, have neither and are only named.
type ReplyFile struct {
	Name        string `json:"name"`
	ContentType string `json:"contentType,omitempty"`
	Bytes       int64  `json:"bytes"`
	BindingKey  string `json:"bindingKey"`
	Ordinal     int    `json:"ordinal"`
	ID          string `json:"id,omitempty"`
	SHA256      string `json:"sha256,omitempty"`
}

// ReplyEntry is one quoted message of the chain. Revision and Digest bind a live entry to the exact text the block was cut from.
type ReplyEntry struct {
	ID          string      `json:"id"`
	State       string      `json:"state"`
	Revision    int64       `json:"revision,omitempty"`
	Digest      string      `json:"digest,omitempty"`
	AuthorKind  string      `json:"authorKind,omitempty"`
	AuthorLabel string      `json:"authorLabel,omitempty"`
	Own         bool        `json:"own,omitempty"`
	Format      string      `json:"format,omitempty"`
	Excerpt     string      `json:"excerpt,omitempty"`
	Truncated   bool        `json:"truncated,omitempty"`
	Files       []ReplyFile `json:"files,omitempty"`
	FilesMore   int         `json:"filesMore,omitempty"`
}

// ReplyBlock is the chain of the quoted messages: Entries[0] is the replied message, each next entry the message the previous one
// replied to. More says that the chain goes on above the last entry. FileCounts shows "N files" in place of the lists, and HeaderOnly
// only the mandatory header (what packing leaves when the room is short).
type ReplyBlock struct {
	Entries    []ReplyEntry `json:"entries"`
	More       bool         `json:"more,omitempty"`
	FileCounts bool         `json:"fileCounts,omitempty"`
	HeaderOnly bool         `json:"headerOnly,omitempty"`
}

// Valid reports whether the block is within its contract: one to MaxReplyEntries entries, only the last of them a tombstone, a live
// entry with its revision, digest and excerpt within the bound of its place, and the files within their limits.
func (b ReplyBlock) Valid() bool {
	if len(b.Entries) == 0 || len(b.Entries) > MaxReplyEntries {
		return false
	}
	for i, e := range b.Entries {
		if e.ID == "" || len(e.ID) > MaxIDBytes || !utf8.ValidString(e.ID) {
			return false
		}
		switch e.State {
		case ReplyStateLive:
			limit := MaxReplyAncestorRunes
			if i == 0 {
				limit = MaxReplyParentRunes
			}
			if e.Revision < 1 || e.Digest == "" || len(e.Digest) > 128 || utf8.RuneCountInString(e.Excerpt) > limit || !replyText(e.Excerpt) ||
				len(e.AuthorKind) > 16 || utf8.RuneCountInString(e.AuthorLabel) > 40 || !replyText(e.AuthorLabel) || len(e.Format) > 16 ||
				len(e.Files) > MaxReplyFiles || e.FilesMore < 0 || e.FilesMore > 1<<16 {
				return false
			}
			for _, f := range e.Files {
				if f.Name == "" || len(f.Name) > 1020 || !replyText(f.Name) || len(f.ContentType) > 255 || !replyText(f.ContentType) ||
					f.Bytes < 0 || f.BindingKey == "" || len(f.BindingKey) > 200 || f.Ordinal < 0 || len(f.ID) > 36 || len(f.SHA256) > 64 {
					return false
				}
			}
		case ReplyStateDeleted, ReplyStateUnavailable:
			if i != len(b.Entries)-1 || e.Excerpt != "" || len(e.Files) > 0 {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// replyText requires valid UTF-8 without NUL.
func replyText(s string) bool { return utf8.ValidString(s) && !strings.ContainsRune(s, 0) }
