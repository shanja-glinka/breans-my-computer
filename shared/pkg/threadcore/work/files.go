package work

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
)

// The files a message of a person carries (IMPL-071 P7, stage 4). Core issues their ids and the facts; the bytes live in the file store
// of the computer, apart from this state, which keeps only what the turn needs to say about them: the facts and whether the computer
// holds the bytes yet.

// Bounds of the files of one message. They equal the bounds Core enforces (domain/workfile); a command that exceeds them did not come
// from Core.
const (
	// MaxMessageFiles bounds the files of one message.
	MaxMessageFiles = 10
	// MaxFileBytes bounds one file.
	MaxFileBytes = 25 << 20
	// MaxFileNameRunes bounds the name of a file in characters, as Media and Core bound it.
	MaxFileNameRunes = 255
	// MaxFileNameBytes bounds the name of a file in bytes: the longest name of MaxFileNameRunes characters (four bytes each).
	// A name that Media and Core accept is never refused here for the width of its letters.
	MaxFileNameBytes = 4 * MaxFileNameRunes
	// MaxContentTypeBytes bounds the media type of a file.
	MaxContentTypeBytes = 255
	// MaxFileReasonBytes bounds the reason of a failed file; it is a word of the closed list of the platform ([a-z0-9_]).
	MaxFileReasonBytes = 64
	// FileIDBytes is the length of the id of a file: a lower-case uuid.
	FileIDBytes = 36
)

// FileState is where the bytes of one file of a message are. It only moves forward: a pending file is delivered or failed, and
// neither of those changes again.
type FileState string

// States of a file of a message.
const (
	// FilePending: Core announced the file, the computer does not hold its bytes yet.
	FilePending FileState = "pending"
	// FileDelivered: the store of the computer holds exactly the announced bytes.
	FileDelivered FileState = "delivered"
	// FileFailed: the computer could not take the file; Reason says why.
	FileFailed FileState = "failed"
)

// MessageFileFacts are the facts of one file as the message announced them.
type MessageFileFacts struct {
	VoiceDurationMs int  `json:",omitempty"`
	VoiceOwn        bool `json:",omitempty"`
	ID              string
	Name            string
	ContentType     string
	Bytes           int64
	SHA256          string
}

// MessageFile is one file of a message of a person, with its state on this computer.
type MessageFile struct {
	VoiceDurationMs int  `json:",omitempty"`
	VoiceOwn        bool `json:",omitempty"`
	ID              string
	MessageID       string
	Name            string
	ContentType     string
	Bytes           int64
	SHA256          string
	State           FileState
	// Of is the id of the quoted message when the file is a reply resource: a file of the message the person replied to, which the
	// computer holds for this message. It is empty for a file the message itself carries (IMPL-071 P8).
	Of string `json:",omitempty"`
	// Reason is a word of the closed list of the platform, set for a failed file.
	Reason string `json:",omitempty"`
}

// SettleFileInput is the command by which the computer tells the core that it holds the bytes of a pending file (Delivered) or
// cannot take it (Reason names why). A file that is not pending any more is left as it is: a repeated and a late update change
// nothing and are not refused.
type SettleFileInput struct {
	CommandRef string
	Origin     threadcore.Origin
	FileID     string
	Delivered  bool
	Reason     string
}

// EventFileSettled records that a pending file became delivered or failed. ItemID is the item of its message, empty for a message
// that waits for a clarification.
const EventFileSettled EventKind = "file_settled"

// ValidFileID reports whether id is a canonical lower-case uuid, the form of the ids of the files.
func ValidFileID(id string) bool {
	if len(id) != FileIDBytes {
		return false
	}
	for i := range len(id) {
		c := id[i]
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
				return false
			}
		}
	}
	return true
}

// ValidFileReason reports whether r is a word of the closed list of the platform: 1 to MaxFileReasonBytes of a-z, 0-9 and underscore.
func ValidFileReason(r string) bool {
	if r == "" || len(r) > MaxFileReasonBytes {
		return false
	}
	for i := range len(r) {
		c := r[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' {
			return false
		}
	}
	return true
}

func validSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := range len(s) {
		if (s[i] < '0' || s[i] > '9') && (s[i] < 'a' || s[i] > 'f') {
			return false
		}
	}
	return true
}

// checkFileFacts refuses the facts of the files of a message that no message of Core can carry, and a file id this work already uses.
func (s State) checkFileFacts(files []MessageFileFacts) error {
	if len(files) > MaxMessageFiles {
		return fmt.Errorf("%w: a message carries at most %d files", ErrInvalid, MaxMessageFiles)
	}
	seen := make(map[string]bool, len(files))
	for _, f := range files {
		switch {
		case !ValidFileID(f.ID):
			return fmt.Errorf("%w: the id of a file is not a lower-case uuid", ErrInvalid)
		case !validFileName(f.Name):
			return fmt.Errorf("%w: the name of file %s is not valid", ErrInvalid, f.ID)
		case len(f.ContentType) > MaxContentTypeBytes || !utf8.ValidString(f.ContentType) || strings.ContainsFunc(f.ContentType, unicode.IsControl):
			return fmt.Errorf("%w: the type of file %s is not valid", ErrInvalid, f.ID)
		case f.Bytes < 1 || f.Bytes > MaxFileBytes:
			return fmt.Errorf("%w: the size of file %s is not valid", ErrInvalid, f.ID)
		case !validSHA256(f.SHA256):
			return fmt.Errorf("%w: the sha256 of file %s is not valid", ErrInvalid, f.ID)
		case seen[f.ID]:
			return fmt.Errorf("%w: file %s is listed twice", ErrInvalid, f.ID)
		case s.fileIndex(f.ID) >= 0:
			return fmt.Errorf("%w: file %s is already attached to a message", ErrConflict, f.ID)
		}
		seen[f.ID] = true
	}
	return nil
}

// withReplyFiles adds the reply resources of the message messageID, files of the quoted message of, to next as pending.
func withReplyFiles(next *State, messageID, of string, files []MessageFileFacts) {
	for _, f := range files {
		next.Files = append(next.Files, MessageFile{
			VoiceDurationMs: f.VoiceDurationMs, VoiceOwn: f.VoiceOwn, ID: f.ID, MessageID: messageID, Name: f.Name, ContentType: f.ContentType, Bytes: f.Bytes, SHA256: f.SHA256, State: FilePending, Of: of,
		})
	}
}

// checkReplyInput checks the reply context of a message and its resources: the context within its contract, and the resources
// valid files of the replied message, apart from the files of the message, at most MaxReplyFiles, and only with a live replied message.
func (s State) checkReplyInput(cmd AcceptMessageInput) error {
	if err := checkReply(cmd.Reply); err != nil {
		return err
	}
	if len(cmd.ReplyFiles) == 0 {
		return nil
	}
	if cmd.Reply == nil || cmd.Reply.Entries[0].State != ReplyLive || len(cmd.ReplyFiles) > MaxReplyFiles {
		return fmt.Errorf("%w: reply files need a reply to a live message, at most %d", ErrInvalid, MaxReplyFiles)
	}
	for _, f := range cmd.Files {
		for _, r := range cmd.ReplyFiles {
			if f.ID == r.ID {
				return fmt.Errorf("%w: file %s is both a file of the message and a reply file", ErrInvalid, f.ID)
			}
		}
	}
	// The same checks as the files of the message (ids, names, sizes, no repeat), without the limit of the message.
	return s.checkFileFacts(cmd.ReplyFiles)
}

// withFiles adds the files of the message messageID to next as pending.
func withFiles(next *State, messageID string, files []MessageFileFacts) {
	for _, f := range files {
		next.Files = append(next.Files, MessageFile{
			VoiceDurationMs: f.VoiceDurationMs, VoiceOwn: f.VoiceOwn, ID: f.ID, MessageID: messageID, Name: f.Name, ContentType: f.ContentType, Bytes: f.Bytes, SHA256: f.SHA256, State: FilePending,
		})
	}
}

func (s State) fileIndex(id string) int {
	return slices.IndexFunc(s.Files, func(f MessageFile) bool { return f.ID == id })
}

// FilesOf returns the files of the message messageID in the order the message carried them.
func (s State) FilesOf(messageID string) []MessageFile {
	var out []MessageFile
	for _, f := range s.Files {
		if f.MessageID == messageID {
			out = append(out, f)
		}
	}
	return out
}

// PendingFiles returns the files whose bytes the computer has not confirmed yet, oldest first.
func (s State) PendingFiles() []MessageFile {
	var out []MessageFile
	for _, f := range s.Files {
		if f.State == FilePending {
			out = append(out, f)
		}
	}
	return out
}

// SettleFile records the outcome of the transfer of a file the computer was told of. Only a pending file changes, once; a file that
// is delivered or failed already, and a repeat, are answered with no change and no event. An unknown file is refused.
func (s State) SettleFile(cmd SettleFileInput) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	if !ValidFileID(cmd.FileID) {
		return s, nil, nil, fmt.Errorf("%w: the id of a file is not a lower-case uuid", ErrInvalid)
	}
	if !cmd.Delivered && !ValidFileReason(cmd.Reason) {
		return s, nil, nil, fmt.Errorf("%w: a failed file needs a reason of 1 to %d characters of a-z, 0-9 and underscore", ErrInvalid, MaxFileReasonBytes)
	}
	fi := s.fileIndex(cmd.FileID)
	if fi < 0 {
		return s, nil, nil, fmt.Errorf("%w: file %q", ErrNotFound, cmd.FileID)
	}
	if s.Files[fi].State != FilePending {
		return s, nil, nil, nil
	}
	next := s.clone()
	itemID := ""
	if mi := next.messageIndex(next.Files[fi].MessageID); mi >= 0 {
		itemID = next.Messages[mi].ItemID
	}
	ev := newEvent(&next, EventFileSettled, itemID, cmd.CommandRef, cmd.Origin)
	if cmd.Delivered {
		next.Files[fi].State = FileDelivered
	} else {
		next.Files[fi].State, next.Files[fi].Reason = FileFailed, cmd.Reason
	}
	return next, []Event{ev}, nil, nil
}

// SafeFileName derives the file name of a copy in the session of a turn from the name of the file: no separators, no leading dot, a
// bounded length, the extension kept. Letters, digits and marks of any script, '-', '_' and '.' stay; the rest becomes '_'; a name
// that leaves nothing becomes "file". The file store of the computer makes the copies with this name, and the data layer names the
// path with it, so the two never differ.
func SafeFileName(original string) string {
	const maxStem, maxExt, hashHexLen = 96, 16, 8
	base := original
	if i := strings.LastIndexAny(base, "/\\"); i >= 0 {
		base = base[i+1:]
	}
	base = strings.ToValidUTF8(base, "_")
	ext := ""
	if i := strings.LastIndexByte(base, '.'); i > 0 {
		ext, base = base[i:], base[:i]
	}
	stem := strings.TrimLeft(cleanFileName(base), ".")
	if len(stem) > maxStem {
		// A cut name keeps its first letters and a short hash of the whole original, so two long names that begin alike stay apart
		// and the copy always fits the 255 bytes of a name of the file system with the id before it.
		sum := sha256.Sum256([]byte(original))
		stem = truncateUTF8(stem, maxStem-1-hashHexLen) + "-" + hex.EncodeToString(sum[:])[:hashHexLen]
	}
	if stem == "" {
		stem = "file"
	}
	ext = truncateUTF8(cleanFileName(ext), maxExt)
	if ext == "." {
		ext = ""
	}
	return stem + ext
}

func cleanFileName(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r) || r == '-' || r == '_' || r == '.' {
			return r
		}
		return '_'
	}, s)
}

func truncateUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// AttachmentsDir is the directory of the session of a turn the computer copies the delivered files into.
const AttachmentsDir = "attachments"

// AttachmentPath is the path, relative to the session of a turn, of the copy of a file the computer makes at the start of the turn.
func AttachmentPath(id, name string) string {
	return AttachmentsDir + "/" + id + "-" + SafeFileName(name)
}

// shownFileMessages returns the ids of the messages of a person whose text the data layer of the item at position ii shows, in the
// order it shows them: the message the goal of the item came from, the messages of the parents' goals, the answers to its questions,
// the answers of the person to questions of other items the layer lists (shownPersonAnswers) and the messages of the standing
// conditions. The files listed in the layer, and the files the participant may read, are the files
// of exactly these messages.
func (s State) shownFileMessages(ii int) []string {
	var ids []string
	add := func(id string) {
		if id != "" && !slices.Contains(ids, id) && s.messageIndex(id) >= 0 {
			ids = append(ids, id)
		}
	}
	it := s.Items[ii]
	add(it.SourceMessageID)
	for cur, n := it, 0; cur.ParentID != "" && n < contextParentDepth; n++ {
		pi := s.itemIndex(cur.ParentID)
		if pi < 0 {
			break
		}
		cur = s.Items[pi]
		add(cur.SourceMessageID)
	}
	for _, q := range s.Questions {
		if q.ItemID == it.ID {
			add(q.AnswerMessageID)
		}
	}
	for _, qi := range s.shownPersonAnswers(it) {
		add(s.Questions[qi].AnswerMessageID)
	}
	for _, c := range s.rootConditions(ii) {
		add(c.MessageID)
	}
	return ids
}

// incomingMessage returns the message the turn of the item at position ii answers: the message of its goal, or the newest answer to
// one of its questions when that one is newer. Empty when the item has none.
func (s State) incomingMessage(ii int) string {
	it := s.Items[ii]
	best, seq := "", int64(-1)
	consider := func(id string) {
		if mi := s.messageIndex(id); id != "" && mi >= 0 && s.Messages[mi].Seq > seq {
			best, seq = id, s.Messages[mi].Seq
		}
	}
	consider(it.SourceMessageID)
	for _, q := range s.Questions {
		if q.ItemID == it.ID {
			consider(q.AnswerMessageID)
		}
	}
	return best
}

// ShownFiles returns the files of the messages the data layer of the item at position ii shows, with their current state.
func (s State) ShownFiles(ii int) []MessageFile {
	var out []MessageFile
	for _, id := range s.shownFileMessages(ii) {
		out = append(out, s.FilesOf(id)...)
	}
	return out
}

// Caps of the section of the files in the data layer.
const (
	titleFiles = "Files attached to the messages shown above (facts only; the bytes are not part of this text)"
	// contextFilesCap bounds the section.
	contextFilesCap = 6 << 10
)

// filesSection writes the files of the messages the layer shows: id, name, type, size and state, and for a delivered file the path of
// the copy the computer makes in the session of the turn. A name is data of a person and is written as a token.
func (c *contextBuilder) filesSection(s State, ii int) {
	files := s.ShownFiles(ii)
	if len(files) == 0 {
		return
	}
	header := "## " + titleFiles + "\n"
	if c.room() < len(header)+64 {
		c.omitted = append(c.omitted, "Files of the messages")
		return
	}
	var b strings.Builder
	b.WriteString(header)
	b.WriteString("Read a file with the work_read operation read_attachment and its id; a delivered file may also lie in the session folder of a turn that has one, at the path shown (the newest first, within 50 MiB; the rest are read by id).\n")
	used := b.Len()
	for i, f := range files {
		line := fmt.Sprintf("- [%s] name %s | type %s | %d bytes | message %s | state %s", f.ID, frameToken(f.Name), frameToken(f.ContentType), f.Bytes, frameToken(f.MessageID), f.State)
		if f.Of != "" {
			line += " | file of the quoted message " + frameToken(f.Of)
		}
		switch f.State {
		case FileDelivered:
			line += " | path " + frameToken(AttachmentPath(f.ID, f.Name))
		case FileFailed:
			line += " | reason " + frameToken(f.Reason)
		case FilePending:
			line += " | the computer has not received it yet"
		}
		line += "\n"
		if used+len(line) > min(contextFilesCap, c.room()) {
			fmt.Fprintf(&b, "[not shown: %d more files; list them with work_read list_attachments]\n", len(files)-i)
			break
		}
		b.WriteString(line)
		used += len(line)
	}
	c.out.WriteString(b.String())
	c.out.WriteString("\n")
}
