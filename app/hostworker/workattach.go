package hostworker

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/attachment"
	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// The files of the messages of a person in a turn of a Work (IMPL-071 P7, stage 4): the work core says which files the layer of the
// turn shows and what state they are in, and this computer, which holds the bytes, copies the delivered ones into the session of the
// turn, hands the images of the incoming message to the model, and reads a file for a participant that asks for it by id.
const (
	// workImageBytes bounds an image handed to the model.
	workImageBytes = 5 << 20
	// workReadTextBytes bounds the text one read of a file returns; a longer file is cut and the cut is said.
	workReadTextBytes = 32 << 10
	// workReadSniffBytes is how much of a file is looked at to tell text from a binary.
	workReadSniffBytes = 8 << 10
)

// workAttachment is the record of one file as the work core lists it (work.NativeAttachmentRecord).
type workAttachment struct {
	VoiceDurationMs int  `json:",omitempty"`
	VoiceOwn        bool `json:",omitempty"`
	ID              string
	MessageID       string
	MessageSeq      int64
	Name            string
	ContentType     string
	Bytes           int64
	SHA256          string
	State           string
	Reason          string
	Path            string
	Incoming        bool
	// Outbound marks a file attached to a text of an agent; SourceID is the root file its bytes are stored under, when it was attached by id.
	Outbound bool
	SourceID string
}

// storeID is the id the bytes of the file are stored under on this computer: its own, or the root an alias was attached from.
func (f workAttachment) storeID() string {
	if f.SourceID != "" {
		return f.SourceID
	}
	return f.ID
}

// workAttachmentPage is the part of a native read page the files path reads.
type workAttachmentPage struct {
	Attachments []workAttachment
	Version     string
	NextCursor  string
}

// StagedWorkFiles is what the files of a turn became at its start.
type StagedWorkFiles struct {
	// Note is appended to the prompt of the turn: the files that have no copy in the session and how to read them.
	Note string
	// Prepared are the images of the incoming message, handed to the model like the images of an ordinary turn.
	Prepared []ports.PreparedAttachment
	// Release removes the copies of the turn; it is never nil.
	Release func()
}

// WorkTurnFiles serves the files of the messages of a Work to the turns of this computer: it copies them into the session of a turn, hands
// the images to the model and reads a file for a participant that asks for it by id. It is made of the transfer, which holds the store, and
// the callback of the work core, which says which files the layer of the turn shows and who may read them.
type WorkTurnFiles struct {
	noteWorkRead func(context.Context, string) error
	transfer     *WorkFileTransfer
	caller       ports.WorkParticipantCaller
	log          *slog.Logger

	// mu guards sessions: the pinned sessions of the turns that run, by the id of the attempt on this host. A read of a file by id
	// copies into the session the turn was staged with, so the copies stay within the one budget of the turn.
	mu       sync.Mutex
	sessions map[string]*turnSession
}

// turnSession is the pinned session of a running turn and the lock that keeps a copy and the release of the turn apart.
type turnSession struct {
	mu      sync.Mutex
	session WorkFileSession
	closed  bool
	// toolsOnly marks the session of a turn without a folder: its CLI cannot open the copies, only the tools of its role can.
	toolsOnly bool
	// dir is the absolute path of the session area; a participant with a folder is told whole paths, because its shell does not start there.
	dir string
}

// release removes the copies of the turn and lets go of the pinned directory, once.
func (s *turnSession) release() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.closed = true
	_ = s.session.Release()
	_ = s.session.Close()
}

// copyForRequest copies the stored file id into the session at the request of a participant, evicting the oldest copies of the turn
// within its budget. A session the turn already released copies nothing.
func (s *turnSession) copyForRequest(ctx context.Context, id, name string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return "", errors.New("the session of the turn is closed")
	}
	return s.session.CopyForRequest(ctx, id, name)
}

// sessionOf returns the pinned session of the running turn attemptID, nil when the turn has none.
func (t *WorkTurnFiles) sessionOf(attemptID string) *turnSession {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.sessions[attemptID]
}

func (t *WorkTurnFiles) allowRead(ctx context.Context, env ports.Envelope) bool {
	if t.noteWorkRead == nil {
		return true
	}
	ref := env.Payload.WorkAttempt
	return ref != nil && ref.ExecutionRequestID != "" && t.noteWorkRead(ctx, ref.ExecutionRequestID) == nil
}

// NewWorkTurnFiles wires the service of the files of a turn; without a transfer or a caller it stages nothing and reads nothing.
func NewWorkTurnFiles(transfer *WorkFileTransfer, caller ports.WorkParticipantCaller, log *slog.Logger) *WorkTurnFiles {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &WorkTurnFiles{transfer: transfer, caller: caller, log: log, sessions: make(map[string]*turnSession)}
}

// turnFiles is the service of the files of a turn of this worker; one for all the turns, because it keeps the sessions of the turns that run.
func (w *Worker) turnFiles() *WorkTurnFiles {
	w.turnFilesOnce.Do(func() {
		w.turnFilesSvc = NewWorkTurnFiles(w.cfg.WorkFiles, w.cfg.WorkParticipantCaller, w.log)
		w.turnFilesSvc.noteWorkRead = w.cfg.NoteWorkRead
	})
	return w.turnFilesSvc
}

// workListPages bounds the pages of the list of files one turn reads; workListRounds bounds the restarts after the list changed under it.
const (
	workListPages  = 64
	workListRounds = 3
)

// listWorkAttachments asks the work core for the files the data layer of this attempt shows, every page of them: the list is read
// page by page with the version and the cursor each page returned, and a list that changed between two pages is read again from its start.
// generation numbers the reads of one turn, because the work core answers a request id it has seen with the answer it gave.
func (t *WorkTurnFiles) listWorkAttachments(ctx context.Context, env ports.Envelope, generation int) ([]workAttachment, error) {
	for round := range workListRounds {
		files, stale, err := t.listAttachmentPages(ctx, env, generation*workListRounds+round)
		if err != nil {
			return nil, err
		}
		if !stale {
			return files, nil
		}
	}
	return nil, errors.New("the list of files kept changing while it was read")
}

// listAttachmentPages reads one pass over the pages of the list; stale is true when the work core says the list changed since the first page.
func (t *WorkTurnFiles) listAttachmentPages(ctx context.Context, env ports.Envelope, round int) (files []workAttachment, stale bool, err error) {
	version, cursor := "", ""
	for page := range workListPages {
		id := fmt.Sprintf("files-%s-%d-%d", env.AttemptID, round, page)
		args, err := json.Marshal(workskillv1.ReadArgs{RequestID: id, Operation: "list_attachments", Version: version, Cursor: cursor, MaxBytes: workskillv1.MaxReadPageBytes})
		if err != nil {
			return nil, false, err
		}
		resp, err := t.caller.ParticipantCall(ctx, workParticipantBinding(env), ports.WorkParticipantCall{RequestID: id, Operation: workskillv1.OperationRead, Args: args})
		if err != nil {
			return nil, false, err
		}
		if resp.Code == work.NativeReadStaleCode {
			return nil, true, nil
		}
		if resp.Status != string(workskillv1.StatusApplied) {
			return nil, false, fmt.Errorf("the work core refused the list of files: %s", resp.Code)
		}
		var got workAttachmentPage
		if err := json.Unmarshal(resp.Data, &got); err != nil {
			return nil, false, err
		}
		if page > 0 && got.Version != version {
			return nil, true, nil
		}
		files = append(files, got.Attachments...)
		if got.NextCursor == "" {
			return files, false, nil
		}
		version, cursor = got.Version, got.NextCursor
	}
	return nil, false, fmt.Errorf("the list of files is longer than %d pages", workListPages)
}

// Pauses between two passes of the delivery a turn waits on: a pass that ended with a temporary failure (the work core or Core not
// reachable for a moment) leaves the files pending, and the next pass in the window receives them.
const (
	workDeliveryPause    = 250 * time.Millisecond
	workDeliveryPauseMax = 2 * time.Second
)

// hasPendingFile reports whether the list has a file the computer has not received.
func hasPendingFile(files []workAttachment) bool {
	return slices.ContainsFunc(files, func(f workAttachment) bool { return f.State == workFilePending })
}

// awaitDelivery asks the inbox to receive the pending files of the work of this turn and waits for the outcome of each, no longer than
// the window of the transfer: the pass is repeated in the window while a file is still pending, because one pass may end with a temporary
// failure and leave a file that the next pass takes. It returns the list read after the last pass. A file that does not arrive in the
// window stays pending: the turn goes on with its text and names the file as not delivered yet.
func (t *WorkTurnFiles) awaitDelivery(ctx context.Context, env ports.Envelope, files []workAttachment) []workAttachment {
	delivery, wait := t.transfer.Delivery()
	if delivery == nil || wait <= 0 || !hasPendingFile(files) {
		return files
	}
	waitCtx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	pause := workDeliveryPause
	for pass := 1; ; pass++ {
		if err := delivery.DeliverWork(waitCtx, env.Payload.WorkAttempt.WorkID); err != nil && ctx.Err() == nil {
			t.log.InfoContext(ctx, "work files not all delivered before the turn", slog.String("attempt", env.AttemptID), slog.Any("error", err))
		}
		if again, err := t.listWorkAttachments(ctx, env, pass); err == nil {
			files = again
		}
		if !hasPendingFile(files) || waitCtx.Err() != nil {
			return files
		}
		timer := time.NewTimer(pause)
		select {
		case <-waitCtx.Done():
			timer.Stop()
			return files
		case <-timer.C:
		}
		pause = min(pause*2, workDeliveryPauseMax)
	}
}

// Stage copies the delivered files the layer shows into the session of the turn (newest first, within the budget of the turn;
// the rest are named by id) and prepares the delivered images of the incoming message for the model. A file still pending at the start
// is waited for in a short window (see awaitDelivery) and the list is read again. It never fails the turn: a file that cannot be
// staged stays readable by id, a file that is not delivered yet is named as such, and the reason is in the log. ws is the folder profile
// of the turn, nil or without a session for a turn that has no folder: such a turn gets no copies and reads by id. imageDir is where an
// image is written for the CLI, and remaining is how many input bytes the turn may still take.
func (t *WorkTurnFiles) Stage(ctx context.Context, env ports.Envelope, ws *orch.WorkspaceProfile, imageDir string, remaining int64) StagedWorkFiles {
	out := StagedWorkFiles{Release: func() {}}
	if env.Payload.WorkAttempt == nil || t.transfer == nil || t.caller == nil {
		return out
	}
	files, err := t.listWorkAttachments(ctx, env, 0)
	if err != nil {
		t.log.WarnContext(ctx, "work files of the turn not listed", slog.String("attempt", env.AttemptID), slog.Any("error", err))
		return out
	}
	files = t.awaitDelivery(ctx, env, files)
	var delivered []workAttachment
	var notYet []string
	for _, f := range files {
		switch f.State {
		case workFileDelivered:
			delivered = append(delivered, f)
		case workFilePending:
			notYet = append(notYet, f.ID)
		}
	}
	if len(files) == 0 {
		return out
	}
	slices.SortStableFunc(delivered, func(a, b workAttachment) int { return cmp.Compare(b.MessageSeq, a.MessageSeq) })
	var byID []string
	// A turn without a folder has a session too when the host made the area of its turn (workTurn): its copies are read by the tools
	// of its role, never by the CLI.
	copies := ws != nil && ws.Session != ""
	var session WorkFileSession
	if sessions := t.transfer.Sessions(); copies && sessions != nil {
		if session, err = sessions.OpenSession(ws.Session); err != nil {
			t.log.WarnContext(ctx, "work files: the session of the turn is not usable", slog.String("attempt", env.AttemptID), slog.Any("error", err))
			session = nil
		}
	}
	if session != nil {
		kept := &turnSession{session: session, toolsOnly: ws.Mode == workbridgev1.WorkspaceNone, dir: ws.Session}
		t.mu.Lock()
		t.sessions[env.AttemptID] = kept
		t.mu.Unlock()
		out.Release = func() {
			t.mu.Lock()
			if t.sessions[env.AttemptID] == kept {
				delete(t.sessions, env.AttemptID)
			}
			t.mu.Unlock()
			kept.release()
		}
	}
	// Reading by id later has its own check. Listing alone delivers no bytes.
	allowRead := sync.OnceValue(func() bool { return t.allowRead(ctx, env) })
	for _, f := range delivered {
		if session == nil || !allowRead() {
			byID = append(byID, f.ID)
			continue
		}
		if _, err := session.Copy(ctx, f.storeID(), f.Name); err != nil {
			byID = append(byID, f.ID)
			t.log.InfoContext(ctx, "work file not copied into the session of the turn", slog.String("attempt", env.AttemptID), slog.String("file", f.ID), slog.Any("error", err))
		}
	}
	var notes []string
	if len(byID) > 0 {
		notes = append(notes, "Files without a copy in the session folder of this turn (available by id: work_read operation read_attachment): "+strings.Join(byID, ", ")+".")
	}
	if len(notYet) > 0 {
		notes = append(notes, "Files not delivered to this computer yet (they may arrive while you work; try work_read operation read_attachment on them later): "+strings.Join(notYet, ", ")+".")
	}
	out.Note = strings.Join(notes, "\n\n")
	for _, f := range delivered {
		if !f.Incoming || f.Bytes > workImageBytes {
			continue
		}
		ext, ok := imageExtension(f.ContentType)
		if !ok || !allowRead() {
			continue
		}
		p, ok := t.prepareWorkImage(ctx, f, ext, imageDir)
		if !ok {
			continue
		}
		cost := preparedInputBytes(p)
		if cost > remaining {
			_ = os.Remove(p.ImagePath)
			continue
		}
		remaining -= cost
		out.Prepared = append(out.Prepared, p)
	}
	return out
}

// workFileDelivered is the state of a file whose bytes this computer holds.
const (
	workFileDelivered = "delivered"
	// workFilePending is the state of a file the computer has not received.
	workFilePending = "pending"
)

// prepareWorkImage writes the image from the store into the directory of the turn, as an image of an ordinary turn is, and describes it.
func (t *WorkTurnFiles) prepareWorkImage(ctx context.Context, f workAttachment, ext, dir string) (ports.PreparedAttachment, bool) {
	r, ok, err := t.transfer.Reader(f.ID)
	if err != nil || !ok {
		return ports.PreparedAttachment{}, false
	}
	defer r.Close() //nolint:errcheck // read only
	body, err := io.ReadAll(io.LimitReader(r, workImageBytes+1))
	if err != nil || int64(len(body)) != f.Bytes {
		return ports.PreparedAttachment{}, false
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return ports.PreparedAttachment{}, false
	}
	path := filepath.Join(dir, f.ID+"."+ext)
	if err := writeTurnFile(path, body); err != nil {
		t.log.WarnContext(ctx, "work image not written for the turn", slog.String("file", f.ID), slog.Any("error", err))
		return ports.PreparedAttachment{}, false
	}
	note := describeAttachment(ports.Attachment{Name: f.Name, MessageID: f.MessageID, Kind: "image", Status: "full"})
	return ports.PreparedAttachment{Name: f.Name, Note: note, ImagePath: path, ImageMIME: f.ContentType}, true
}

// appendWorkFilesNote adds the note of the files without a copy to the prompt of the turn.
func appendWorkFilesNote(prompt, note string) string {
	if note == "" {
		return prompt
	}
	if prompt == "" {
		return note
	}
	return prompt + "\n\n" + note
}

// readAttachmentOperation is the operation of work_read that reads one file of a message by id.
const readAttachmentOperation = "read_attachment"

// ReadBytes completes the answer of the work core to a read of a file: the work core says whether the participant may read
// the file and what it is, and this computer, which holds the bytes, adds bounded text, image or audio/video representations.
// A binary file may be copied into the turn's area for its admitted tools to open. Every other call and refusal passes unchanged.
func (t *WorkTurnFiles) ReadBytes(ctx context.Context, env ports.Envelope, call ports.WorkParticipantCall, resp ports.WorkParticipantResponse) ports.WorkParticipantResponse {
	return t.readBytes(ctx, ctx, env, call, resp)
}

func (t *WorkTurnFiles) readBytes(ctx, turn context.Context, env ports.Envelope, call ports.WorkParticipantCall, resp ports.WorkParticipantResponse) ports.WorkParticipantResponse {
	if call.Operation != workskillv1.OperationRead || resp.Status != string(workskillv1.StatusApplied) {
		return resp
	}
	var args workskillv1.ReadArgs
	if json.Unmarshal(call.Args, &args) != nil || (args.Operation != readAttachmentOperation && args.Operation != "transcribe_audio") {
		return resp
	}
	var page workAttachmentPage
	if json.Unmarshal(resp.Data, &page) != nil || len(page.Attachments) != 1 {
		return resp
	}
	f := page.Attachments[0]
	facts := fmt.Sprintf("file %q, type %s, %d bytes", f.Name, f.ContentType, f.Bytes)
	switch {
	case f.State == "pending":
		return refuseWorkAttachment(resp, "file_pending", facts+": the computer has not received it yet; read it later")
	case f.State != workFileDelivered:
		return refuseWorkAttachment(resp, "file_failed", facts+": the computer could not take it ("+f.Reason+")")
	case t.transfer == nil:
		return refuseWorkAttachment(resp, "file_unavailable", facts+": this computer keeps no files")
	case !t.allowRead(ctx, env):
		return refuseWorkAttachment(resp, "file_unavailable", "The private read history is unavailable.")
	}
	if args.Operation == "transcribe_audio" {
		if args.SourceID != f.ID || env.Payload.WorkAttempt == nil {
			return refuseWorkPreview(resp, "file_unavailable", "Check the attachment ID and try again.")
		}
		return t.transcribeFile(ctx, turn, env, f, resp)
	}
	r, ok, err := t.transfer.Reader(f.storeID())
	if err != nil || !ok {
		return refuseWorkAttachment(resp, "file_unavailable", facts+": the bytes are not in the store of this computer")
	}
	defer r.Close() //nolint:errcheck // read only
	limit := int64(workReadTextBytes)
	if args.MaxBytes > 0 && int64(args.MaxBytes) < limit {
		limit = int64(args.MaxBytes)
	}
	if attachment.IsAV(f.ContentType) {
		return t.readWorkAV(ctx, env, f, r, limit, resp)
	}
	if extracted, ok := t.readWorkOffice(ctx, env, f, r, limit, resp); ok {
		return extracted
	}
	head, err := io.ReadAll(io.LimitReader(r, max(limit, workReadSniffBytes)+utf8.UTFMax))
	if err != nil {
		return refuseWorkAttachment(resp, "file_unavailable", facts+": the bytes could not be read")
	}
	sniff := head[:min(len(head), workReadSniffBytes)]
	if !looksLikeText(f.ContentType, sniff) {
		return t.readWorkBinary(ctx, env, f, resp)
	}
	shown := head[:min(int64(len(head)), limit)]
	text, _ := clipUTF8(string(shown), int(limit))
	truncated := f.Bytes > int64(len(text))
	path := ""
	if truncated {
		// The rest of a long text is in the copy, when the turn has a folder to copy it into.
		if p, err := t.copyForRequest(ctx, env, f); err == nil {
			path, f.Path = p, p
		}
	}
	data, _ := json.Marshal(struct {
		Attachment workAttachment `json:"attachment"`
		Text       string         `json:"text"`
		Truncated  bool           `json:"truncated"`
		ShownBytes int            `json:"shown_bytes"`
		TotalBytes int64          `json:"total_bytes"`
		Path       string         `json:"path,omitempty"`
	}{f, text, truncated, len(text), f.Bytes, path})
	resp.Data = data
	return resp
}

// readWorkBinary is the fallback for an authorized file whose content has no
// text representation. Copies use the pinned session's existing budget and lifecycle.
func (t *WorkTurnFiles) readWorkBinary(ctx context.Context, env ports.Envelope, f workAttachment, resp ports.WorkParticipantResponse) ports.WorkParticipantResponse {
	session := t.sessionOf(env.AttemptID)
	toolsOnly := session != nil && session.toolsOnly
	image, isImage := t.readImage(f)
	if toolsOnly && isImage {
		return workImageResponse(resp, f, image, "")
	}
	path, err := t.copyForRequest(ctx, env, f)
	if isImage {
		// The picture itself is in the answer: a reviewer looks at it at once and does not hunt for the copy.
		return workImageResponse(resp, f, image, path)
	}
	if err == nil {
		f.Path = path
		note := "a binary file: it was copied into the session folder of this turn at the path above; open it there with your own tools"
		if toolsOnly {
			note = "a binary file: it was copied into the area of this turn at the path above, relative to the area; read it with the tools of your role (a Word or Excel file with doc_read), the path as it stands"
		}
		resp.Data, _ = json.Marshal(struct {
			Attachment workAttachment `json:"attachment"`
			Path       string         `json:"path"`
			Note       string         `json:"note"`
		}{f, path, note})
		return resp
	}
	facts := fmt.Sprintf("file %q, type %s, %d bytes", f.Name, f.ContentType, f.Bytes)
	if errors.Is(err, errNoTurnSession) {
		return refuseWorkAttachment(resp, "binary_not_readable", facts+": a binary file; only its name, type and size can be given here, because this turn has no folder to copy it into. The file is available to participants that work in a folder. An image of the incoming message is shown to the model with the message.")
	}
	t.log.InfoContext(ctx, "work file not copied at the request of the turn", slog.String("attempt", env.AttemptID), slog.String("file", f.ID), slog.Any("error", err))
	return refuseWorkAttachment(resp, "file_not_copied", facts+": a binary file that could not be copied into the session folder of this turn ("+err.Error()+")")
}

func refuseWorkAttachment(resp ports.WorkParticipantResponse, code, message string) ports.WorkParticipantResponse {
	resp.Status, resp.Effect, resp.Code, resp.Message = string(workskillv1.StatusRefused), string(workskillv1.EffectNone), code, message
	return resp
}

func workImageResponse(resp ports.WorkParticipantResponse, f workAttachment, image *ports.WorkParticipantImage, path string) ports.WorkParticipantResponse {
	resp.Image = image
	note := "an image: it is attached to this answer as an image block, look at it there"
	if path != "" {
		f.Path = path
		note += "; a copy for your own tools lies at the path"
	}
	resp.Data, _ = json.Marshal(struct {
		Attachment workAttachment `json:"attachment"`
		Path       string         `json:"path,omitempty"`
		Note       string         `json:"note"`
	}{f, path, note})
	return resp
}

// sniffImageType names the image type an answer of a tool carries by what the first bytes say (PNG, JPEG, GIF, WebP), "" for any other
// content: the declared type of a file is never trusted.
func sniffImageType(b []byte) string {
	switch {
	case bytes.HasPrefix(b, []byte("\x89PNG\r\n\x1a\n")):
		return "image/png"
	case bytes.HasPrefix(b, []byte("\xff\xd8\xff")):
		return "image/jpeg"
	case bytes.HasPrefix(b, []byte("GIF87a")), bytes.HasPrefix(b, []byte("GIF89a")):
		return "image/gif"
	case len(b) >= 12 && bytes.HasPrefix(b, []byte("RIFF")) && bytes.Equal(b[8:12], []byte("WEBP")):
		return "image/webp"
	}
	return ""
}

// readImage reads the stored file f as an image for the answer of a tool: at most workImageBytes, the type from its bytes and not from its
// declared type, and the size that was announced. A file that is not such an image is not one.
func (t *WorkTurnFiles) readImage(f workAttachment) (*ports.WorkParticipantImage, bool) {
	if t.transfer == nil || f.Bytes < 1 || f.Bytes > workImageBytes {
		return nil, false
	}
	r, ok, err := t.transfer.Reader(f.storeID())
	if err != nil || !ok {
		return nil, false
	}
	defer r.Close() //nolint:errcheck // read only
	body, err := io.ReadAll(io.LimitReader(r, workImageBytes+1))
	if err != nil || int64(len(body)) != f.Bytes {
		return nil, false
	}
	mime := sniffImageType(body)
	if mime == "" {
		return nil, false
	}
	return &ports.WorkParticipantImage{MIME: mime, Data: body}, true
}

// errNoTurnSession says the turn has no session folder to copy a file into.
var errNoTurnSession = errors.New("the turn has no session folder")

// copyForRequest copies the file f into the pinned session of the turn at the request of a participant, within the budget of the turn,
// and returns its whole path, or the path relative to the area for a turn that has only the tools of its role. A turn without a session
// gets errNoTurnSession.
func (t *WorkTurnFiles) copyForRequest(ctx context.Context, env ports.Envelope, f workAttachment) (string, error) {
	s := t.sessionOf(env.AttemptID)
	if s == nil {
		return "", errNoTurnSession
	}
	path, err := s.copyForRequest(ctx, f.storeID(), f.Name)
	if err != nil || s.toolsOnly || s.dir == "" {
		return path, err
	}
	return filepath.Join(s.dir, path), nil
}

// looksLikeText reports whether a file is text: a type of text, or bytes that are valid UTF-8 without NUL.
func looksLikeText(contentType string, head []byte) bool {
	if slices.Contains(head, 0) {
		return false
	}
	ct := strings.ToLower(strings.TrimSpace(strings.SplitN(contentType, ";", 2)[0]))
	if strings.HasPrefix(ct, "image/") || strings.HasPrefix(ct, "audio/") || strings.HasPrefix(ct, "video/") {
		return false
	}
	// A cut inside a multi-byte rune at the end of the sniffed part is not a binary.
	for i := 0; i < utf8.UTFMax && len(head) > 0 && !utf8.Valid(head); i++ {
		head = head[:len(head)-1]
	}
	return utf8.Valid(head)
}

// clipUTF8 cuts s to at most limit bytes at a rune boundary and reports whether it cut.
func clipUTF8(s string, limit int) (string, bool) {
	if len(s) <= limit {
		return s, false
	}
	for limit > 0 && !utf8.RuneStart(s[limit]) {
		limit--
	}
	return s[:limit], true
}
