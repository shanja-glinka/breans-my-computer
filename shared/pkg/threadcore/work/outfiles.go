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

// The files an agent attaches to a text of its own (IMPL-071 P7, stage 5). A text is the result an attempt hands in or the question
// an item asks. The bytes are in the file store of the computer, under the id of the file; this state keeps the facts the file was
// announced with and where the transfer to Core stands, which only moves forward (announced, then stored or failed).

// The kinds of text a file can be attached to.
const (
	// OutTextResult is the result an attempt delivered; its text id is the id of the attempt.
	OutTextResult OutTextKind = "result"
	// OutTextQuestion is a question an item asked; its text id is the id of the question.
	OutTextQuestion OutTextKind = "question"
)

// OutTextKind says what kind of text an outbound file is attached to.
type OutTextKind string

// OutFileState is where the transfer of an outbound file to Core stands.
type OutFileState string

// States of an outbound file.
const (
	// OutFileAnnounced: the computer holds the bytes and the projection of the text announces the file; Core does not hold them yet.
	OutFileAnnounced OutFileState = "announced"
	// OutFileStored: Core holds exactly the announced bytes.
	OutFileStored OutFileState = "stored"
	// OutFileFailed: the file did not reach Core; Reason says why.
	OutFileFailed OutFileState = "failed"
)

// MaxTextFileBytes bounds the files of one text together: 50 MiB.
const MaxTextFileBytes int64 = 50 << 20

// OutFile is one file attached to a result or a question. Ordinal numbers the files of the text from zero. SourceID is the root file
// this one was attached from by its id (an inbound file or an earlier outbound one); it is empty for a file that carries its own bytes.
type OutFile struct {
	ID          string
	TextKind    OutTextKind
	TextID      string
	Ordinal     int
	Name        string
	ContentType string
	Bytes       int64
	SHA256      string
	SourceID    string `json:",omitempty"`
	State       OutFileState
	// Reason is a word of the closed list of the platform, set for a failed file.
	Reason string `json:",omitempty"`
}

// OutFileInput is one file an action attaches. A file with its own bytes names its id (derived from the request, so a replay names the
// same one), its facts, as the computer measured them while it copied the source into its store. A file attached by the id of another
// file names that id in SourceID and no facts: they are the source's.
type OutFileInput struct {
	ID          string
	Name        string
	ContentType string
	Bytes       int64
	SHA256      string
	SourceID    string
}

// AttachFilesInput attaches files to the text an action wrote: the result of the attempt the execution request names, or the question
// QuestionID. The text must be in the state already, so the command follows the operation that wrote it.
type AttachFilesInput struct {
	CommandRef         string
	Origin             threadcore.Origin
	ExecutionRequestID string
	TextKind           OutTextKind
	QuestionID         string
	Files              []OutFileInput
}

// SettleOutFileInput is the command by which the computer tells the core that Core holds the bytes of an announced file (Stored) or
// that the file cannot reach it (Reason names why). A file that is not announced any more is left as it is.
type SettleOutFileInput struct {
	CommandRef string
	Origin     threadcore.Origin
	FileID     string
	Stored     bool
	Reason     string
}

// Events of the outbound files.
const (
	// EventOutFilesAttached records that files were attached to a text.
	EventOutFilesAttached EventKind = "out_files_attached"
	// EventOutFileSettled records that an announced file became stored or failed.
	EventOutFileSettled EventKind = "out_file_settled"
)

// validFileName reports whether name is a name of a file: not empty, valid UTF-8 without control characters, at most MaxFileNameRunes
// characters (and so at most MaxFileNameBytes bytes).
func validFileName(name string) bool {
	return name != "" && len(name) <= MaxFileNameBytes && utf8.RuneCountInString(name) <= MaxFileNameRunes && utf8.ValidString(name) && !strings.ContainsFunc(name, unicode.IsControl)
}

// ValidFileName reports whether name can be the name of a file of a message: the rule of validFileName for the callers that check a name
// before they hand it to the core.
func ValidFileName(name string) bool { return validFileName(name) }

// outTextOf finds the text an attach names and returns its id and the item it belongs to.
func (s State) outTextOf(cmd AttachFilesInput) (textID, itemID string, err error) {
	switch cmd.TextKind {
	case OutTextResult:
		ai := s.attemptIndex(cmd.ExecutionRequestID)
		if ai < 0 || s.Attempts[ai].Result == nil {
			return "", "", fmt.Errorf("%w: no result of attempt %q to attach files to", ErrNotFound, cmd.ExecutionRequestID)
		}
		return s.Attempts[ai].ID, s.Attempts[ai].ItemID, nil
	case OutTextQuestion:
		qi := s.questionIndex(cmd.QuestionID)
		if qi < 0 {
			return "", "", fmt.Errorf("%w: question %q", ErrNotFound, cmd.QuestionID)
		}
		return s.Questions[qi].ID, s.Questions[qi].ItemID, nil
	}
	return "", "", fmt.Errorf("%w: files go only to a result or a question", ErrInvalid)
}

func (s State) outFileIndex(id string) int {
	return slices.IndexFunc(s.OutFiles, func(f OutFile) bool { return f.ID == id })
}

// OutFile returns the outbound file with the id.
func (s State) OutFile(id string) (OutFile, bool) {
	if i := s.outFileIndex(id); i >= 0 {
		return s.OutFiles[i], true
	}
	return OutFile{}, false
}

// OutFilesOf returns the files attached to the text of the kind and id, in their order.
func (s State) OutFilesOf(kind OutTextKind, textID string) []OutFile {
	var out []OutFile
	for _, f := range s.OutFiles {
		if f.TextKind == kind && f.TextID == textID {
			out = append(out, f)
		}
	}
	return out
}

// PendingOutFiles returns the files whose transfer to Core is not settled, oldest first.
func (s State) PendingOutFiles() []OutFile {
	var out []OutFile
	for _, f := range s.OutFiles {
		if f.State == OutFileAnnounced {
			out = append(out, f)
		}
	}
	return out
}

// shownTexts returns the ids of the attempts whose results, and of the questions whose texts, the data layer of the item at position ii
// shows: the one owner of "what text is shown" for the files too. They are the texts of the item and of its parents (their results and
// questions), the results of what the item follows and depends on, the result a fix revises and the result a review judges, and the
// parts waiting for the acceptance of the participant of the item with the review of each. The files of exactly these texts are listed,
// read and attached by id.
func (s State) shownTexts(ii int) (results, questions map[string]bool) {
	results, questions = map[string]bool{}, map[string]bool{}
	it := s.Items[ii]
	cur := it
	for n := 0; n <= contextParentDepth; n++ {
		for _, a := range s.Attempts {
			if a.ItemID == cur.ID && a.Result != nil {
				results[a.ID] = true
			}
		}
		for _, q := range s.Questions {
			if q.ItemID == cur.ID {
				questions[q.ID] = true
			}
		}
		pi := s.itemIndex(cur.ParentID)
		if cur.ParentID == "" || pi < 0 {
			break
		}
		cur = s.Items[pi]
	}
	standing := func(di int) {
		if ai := s.standingAttempt(di); di >= 0 && ai >= 0 && s.Attempts[ai].Result != nil {
			results[s.Attempts[ai].ID] = true
		}
	}
	latest := func(itemID string) {
		if r := s.lastResult(itemID); r != nil {
			results[r.AttemptID] = true
		}
	}
	for _, id := range slices.Concat(s.stageAfter(it), it.DependsOn) {
		standing(s.itemIndex(id))
	}
	if it.FixOf != "" {
		latest(it.FixOf)
	}
	if it.ReviewOf != "" {
		latest(it.ReviewOf)
	}
	for _, pi := range s.awaitingAcceptance(it.AssigneeID) {
		standing(pi)
		if ri := s.latestReview(pi); ri >= 0 {
			latest(s.Items[ri].ID)
		}
	}
	for id := range s.leadBoardTexts(it) {
		results[id] = true
	}
	return results, questions
}

// leadBoardTexts includes the submitted work of the boards whose results this representative can judge.
func (s State) leadBoardTexts(it Item) map[string]bool {
	if it.AssigneeID == "" || it.AssigneeID != s.Work.RepresentativeID {
		return nil
	}
	parts := make(map[int]bool)
	for _, id := range it.DependsOn {
		if i := s.itemIndex(id); i >= 0 && (s.Items[i].State == ItemSubmitted || s.Items[i].State == ItemDone) {
			parts[i] = true
		}
	}
	for _, i := range s.awaitingAcceptance(it.AssigneeID) {
		parts[i] = true
	}
	boards := make(map[string]bool)
	if coop := s.cooperator(); coop != "" {
		for i := range parts {
			if s.Items[i].AssigneeID == coop {
				boards[s.Items[i].ID] = true
			}
		}
	}
	for i, part := range s.Items {
		if boards[part.ParentID] && part.internalPart() && part.State == ItemDone {
			parts[i] = true
		}
	}
	results := make(map[string]bool)
	for i := range parts {
		if r := s.standingResult(i); r != nil {
			results[r.AttemptID] = true
		}
		if ri := s.latestReview(i); ri >= 0 && s.Items[ri].State == ItemDone {
			if r := s.lastResult(s.Items[ri].ID); r != nil {
				results[r.AttemptID] = true
			}
		}
	}
	return results
}

// shownOutFiles returns the outbound files of the texts the data layer of the item at position ii shows (shownTexts), in the order they
// were attached, whatever their state: the one set the layer lists, a participant reads and an action attaches again by id.
func (s State) shownOutFiles(ii int) []OutFile {
	results, questions := s.shownTexts(ii)
	var out []OutFile
	for _, f := range s.OutFiles {
		if f.TextKind == OutTextResult && results[f.TextID] || f.TextKind == OutTextQuestion && questions[f.TextID] {
			out = append(out, f)
		}
	}
	return out
}

// outFileSeq is the order of the text of an outbound file among the others: the sequence of a question, zero for a result.
func (s State) outFileSeq(f OutFile) int64 {
	if f.TextKind == OutTextQuestion {
		if qi := s.questionIndex(f.TextID); qi >= 0 {
			return s.Questions[qi].Seq
		}
	}
	return 0
}

// OutFileSourceState says where the source of an outbound file attached by id stands: the state of the outbound file it was attached
// from, or for a file of a message of a person, stored while the bytes exist (pending or delivered) and failed when the message file
// failed. An unknown source is failed. A file with its own bytes has no source: the state is its own.
func (s State) OutFileSourceState(f OutFile) OutFileState {
	if f.SourceID == "" {
		return f.State
	}
	if i := s.outFileIndex(f.SourceID); i >= 0 {
		return s.OutFiles[i].State
	}
	if i := s.fileIndex(f.SourceID); i >= 0 {
		if s.Files[i].State == FileFailed {
			return OutFileFailed
		}
		return OutFileStored
	}
	return OutFileFailed
}

// outFileState maps where the transfer of an outbound file stands to what a reader of the files needs: the bytes are on the computer,
// until the file failed.
func outFileState(f OutFile) FileState {
	if f.State == OutFileFailed {
		return FileFailed
	}
	return FileDelivered
}

// outFileRoot is the id the bytes of an outbound file are stored under on the computer: its own, or the root it was attached from.
func outFileRoot(f OutFile) string {
	if f.SourceID != "" {
		return f.SourceID
	}
	return f.ID
}

// nativeOutAttachments lists the outbound files of the texts the data layer of the item at position ii shows, as the records of the
// files a participant may read.
func (s State) nativeOutAttachments(ii int) []NativeAttachmentRecord {
	var out []NativeAttachmentRecord
	files := s.shownOutFiles(ii)
	boardTexts := s.leadBoardTexts(s.Items[ii])
	var pictures []string
	for _, f := range slices.Backward(files) {
		if f.TextKind == OutTextResult && boardTexts[f.TextID] && f.State != OutFileFailed && strings.HasPrefix(f.ContentType, "image/") {
			pictures = append(pictures, f.ID)
			if len(pictures) == 2 {
				break
			}
		}
	}
	for _, f := range files {
		r := NativeAttachmentRecord{
			ID: f.ID, MessageID: f.TextID, Name: f.Name, ContentType: f.ContentType, Bytes: f.Bytes, SHA256: f.SHA256,
			State: outFileState(f), Reason: f.Reason, MessageSeq: s.outFileSeq(f), Outbound: true, TextKind: string(f.TextKind), SourceID: f.SourceID, Incoming: slices.Contains(pictures, f.ID),
		}
		if r.State == FileDelivered {
			r.Path = AttachmentPath(outFileRoot(f), f.Name)
		}
		out = append(out, r)
	}
	return out
}

// titleOutFiles is the title of the section of the layer that lists the files of the texts of the work.
const titleOutFiles = "Files attached to the texts shown above (results and questions; facts only, the bytes are not part of this text)"

// outFilesSection writes the files of the results and questions the layer shows: id, name, type, size, the text they are attached to and
// the state of their transfer. They are read with read_attachment and attached to a text of your own again by their id, like the files
// of the messages. A name is data of an agent and is written as a token.
func (c *contextBuilder) outFilesSection(s State, ii int) {
	files := s.shownOutFiles(ii)
	if len(files) == 0 {
		return
	}
	header := "## " + titleOutFiles + "\n"
	if c.room() < len(header)+64 {
		c.omitted = append(c.omitted, "Files of the texts")
		return
	}
	var b strings.Builder
	b.WriteString(header)
	b.WriteString("Read a file with the work_read operation read_attachment and its id; attach it to your own text by its id.\n")
	used := b.Len()
	for i, f := range files {
		line := fmt.Sprintf("- [%s] name %s | type %s | %d bytes | %s %s | state %s", f.ID, frameToken(f.Name), frameToken(f.ContentType), f.Bytes, f.TextKind, frameToken(f.TextID), f.State)
		switch f.State {
		case OutFileFailed:
			line += " | reason " + frameToken(f.Reason)
		default:
			line += " | path " + frameToken(AttachmentPath(outFileRoot(f), f.Name))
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

// attachSource resolves the root a file named by SourceID is attached from: a file the turn of the item at position ii is shown (the
// files of the messages in its data layer, or the files of its own texts and its parents'), and nothing else.
func (s State) attachSource(ii int, id string) (OutFileInput, string, error) {
	for _, f := range s.ShownFiles(ii) {
		if f.ID == id {
			if f.State == FileFailed {
				return OutFileInput{}, "", fmt.Errorf("%w: file %s did not arrive and cannot be attached", ErrInvalid, id)
			}
			return OutFileInput{ContentType: f.ContentType, Bytes: f.Bytes, SHA256: f.SHA256, Name: f.Name}, f.ID, nil
		}
	}
	for _, f := range s.shownOutFiles(ii) {
		if f.ID == id && f.State != OutFileFailed {
			root := f.ID
			if f.SourceID != "" {
				root = f.SourceID
			}
			return OutFileInput{ContentType: f.ContentType, Bytes: f.Bytes, SHA256: f.SHA256, Name: f.Name}, root, nil
		}
	}
	return OutFileInput{}, "", fmt.Errorf("%w: file %s is not among the files shown to this turn", ErrNotFound, id)
}

// AttachFiles attaches the files of an action to the text the action wrote. At most MaxMessageFiles files of at most MaxFileBytes
// each and MaxTextFileBytes together; a file attached by id must be one the turn is shown, and takes its facts from it. A repeat with
// the very same files changes nothing; a file id the work uses for anything else, or a text that already has other files, is a conflict.
func (s State) AttachFiles(cmd AttachFilesInput) (State, []Event, []Outgoing, error) {
	if s.Trial.Active() {
		return s, nil, nil, fmt.Errorf("%w: %s", ErrForbidden, TrialRefusal)
	}
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	if len(cmd.Files) == 0 {
		return s, nil, nil, nil
	}
	if !s.Work.FilesOut {
		return s, nil, nil, coded(ErrForbidden, CodeFilesUnsupported, "the server of this work does not support files of agents")
	}
	if len(cmd.Files) > MaxMessageFiles {
		return s, nil, nil, fmt.Errorf("%w: a text carries at most %d files", ErrInvalid, MaxMessageFiles)
	}
	textID, itemID, err := s.outTextOf(cmd)
	if err != nil {
		return s, nil, nil, err
	}
	ii := s.itemIndex(itemID)
	if ii < 0 {
		return s, nil, nil, fmt.Errorf("%w: item %q", ErrNotFound, itemID)
	}
	files := make([]OutFile, 0, len(cmd.Files))
	var total int64
	seen := map[string]bool{}
	for ord, in := range cmd.Files {
		if !ValidFileID(in.ID) || seen[in.ID] {
			return s, nil, nil, fmt.Errorf("%w: the id of file %d is not a lower-case uuid or is listed twice", ErrInvalid, ord)
		}
		seen[in.ID] = true
		f := OutFile{ID: in.ID, TextKind: cmd.TextKind, TextID: textID, Ordinal: ord, Name: in.Name, ContentType: in.ContentType, Bytes: in.Bytes, SHA256: in.SHA256, State: OutFileAnnounced}
		if in.SourceID != "" {
			if !ValidFileID(in.SourceID) {
				return s, nil, nil, fmt.Errorf("%w: the id of the source of file %d is not a lower-case uuid", ErrInvalid, ord)
			}
			src, root, err := s.attachSource(ii, in.SourceID)
			if err != nil {
				return s, nil, nil, err
			}
			f.SourceID, f.ContentType, f.Bytes, f.SHA256 = root, src.ContentType, src.Bytes, src.SHA256
			if f.Name == "" {
				f.Name = src.Name
			}
		}
		switch {
		case !validFileName(f.Name):
			return s, nil, nil, fmt.Errorf("%w: the name of file %d is not valid", ErrInvalid, ord)
		case len(f.ContentType) > MaxContentTypeBytes || !utf8.ValidString(f.ContentType) || strings.ContainsFunc(f.ContentType, unicode.IsControl):
			return s, nil, nil, fmt.Errorf("%w: the type of file %d is not valid", ErrInvalid, ord)
		case f.Bytes < 1 || f.Bytes > MaxFileBytes:
			return s, nil, nil, fmt.Errorf("%w: the size of file %d is not valid", ErrInvalid, ord)
		case !validSHA256(f.SHA256):
			return s, nil, nil, fmt.Errorf("%w: the sha256 of file %d is not valid", ErrInvalid, ord)
		}
		if total += f.Bytes; total > MaxTextFileBytes {
			return s, nil, nil, fmt.Errorf("%w: the files of a text are at most %d bytes together", ErrInvalid, MaxTextFileBytes)
		}
		files = append(files, f)
	}
	have := s.OutFilesOf(cmd.TextKind, textID)
	if len(have) > 0 {
		if len(have) != len(files) {
			return s, nil, nil, fmt.Errorf("%w: the text already has other files", ErrConflict)
		}
		for i, f := range files {
			h := have[i]
			h.State, h.Reason = OutFileAnnounced, ""
			if h != f {
				return s, nil, nil, fmt.Errorf("%w: file %d of the text differs from the one attached before", ErrConflict, i)
			}
		}
		return s, nil, nil, nil
	}
	for _, f := range files {
		if s.outFileIndex(f.ID) >= 0 || s.fileIndex(f.ID) >= 0 {
			return s, nil, nil, fmt.Errorf("%w: file id %s is already used", ErrConflict, f.ID)
		}
	}
	next := s.clone()
	next.OutFiles = append(next.OutFiles, files...)
	return next, []Event{newEvent(&next, EventOutFilesAttached, itemID, cmd.CommandRef, cmd.Origin)}, nil, nil
}

// SettleOutFile records that Core holds the bytes of an announced file, or that it cannot. Only an announced file changes, once; a
// settled file and a repeat are answered with no change and no event. An unknown file is refused.
func (s State) SettleOutFile(cmd SettleOutFileInput) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	if !ValidFileID(cmd.FileID) {
		return s, nil, nil, fmt.Errorf("%w: the id of a file is not a lower-case uuid", ErrInvalid)
	}
	if !cmd.Stored && !ValidFileReason(cmd.Reason) {
		return s, nil, nil, fmt.Errorf("%w: a failed file needs a reason of 1 to %d characters of a-z, 0-9 and underscore", ErrInvalid, MaxFileReasonBytes)
	}
	fi := s.outFileIndex(cmd.FileID)
	if fi < 0 {
		return s, nil, nil, fmt.Errorf("%w: file %q", ErrNotFound, cmd.FileID)
	}
	if s.OutFiles[fi].State != OutFileAnnounced {
		return s, nil, nil, nil
	}
	next := s.clone()
	itemID := ""
	if f := next.OutFiles[fi]; f.TextKind == OutTextResult {
		if ai := slices.IndexFunc(next.Attempts, func(a Attempt) bool { return a.ID == f.TextID }); ai >= 0 {
			itemID = next.Attempts[ai].ItemID
		}
	} else if qi := next.questionIndex(f.TextID); qi >= 0 {
		itemID = next.Questions[qi].ItemID
	}
	ev := newEvent(&next, EventOutFileSettled, itemID, cmd.CommandRef, cmd.Origin)
	if cmd.Stored {
		next.OutFiles[fi].State = OutFileStored
	} else {
		next.OutFiles[fi].State, next.OutFiles[fi].Reason = OutFileFailed, cmd.Reason
	}
	return next, []Event{ev}, nil, nil
}

// deriveFileID makes a lower-case uuid from the first 16 bytes of the sha-256 of key, with the version and variant bits set.
func deriveFileID(key string) string {
	sum := sha256.Sum256([]byte(key))
	b := sum[:16]
	b[6] = b[6]&0x0f | 0x80
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b)
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// OutFileID derives the id of the file of the request whose action attached it: the same request and ordinal always name the same id, so
// a replay of the action finds the file it stored. It is a lower-case uuid (version 8 layout over a sha-256).
func OutFileID(executionRequestID, requestID string, ordinal int) string {
	return deriveFileID(fmt.Sprintf("outfile\x00%s\x00%s\x00%d", executionRequestID, requestID, ordinal))
}
