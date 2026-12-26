package hostworker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/attachment"
	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workfilesv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// The files an agent attaches to its own text (IMPL-071 P7, stage 5). The agent names a source by a path inside the folder of the work
// or the session of its turn, or an existing file by its id; this computer, which alone holds the file store, reads the source (a pinned
// root, no link followed, the export filter on every component, the open descriptor checked), copies it into the store in one pass that
// measures its size and sha256, and only then lets the work core record the files in the journal, so nothing is announced that this
// computer cannot upload. Core learns the files from the projection of the text; this computer uploads the bytes after that.

// WorkFileSources pins a directory of a turn as the root a source file is read from. The store of the computer implements it beside
// [WorkFileStore] (adapters/hostfiles); a store that does not, takes no files from agents.
type WorkFileSources interface {
	// OpenSource pins dir: every source is read relative to the pinned directory without following a link.
	OpenSource(dir string) (WorkFileSource, error)
}

// WorkFileSource is a pinned root of sources.
type WorkFileSource interface {
	// Capture reads the file at the relative path rel, refuses a protected name (the export policy and the protected paths of the
	// profile, relative to this root), and stores it under id in one pass; it returns the size and sha256 of the bytes stored.
	Capture(ctx context.Context, rel, id string, protected []string) (WorkFilePut, error)
	// Close lets go of the pinned directory.
	Close() error
}

// Sources returns the reader of sources when the store has one, nil when it does not.
func (t *WorkFileTransfer) Sources() WorkFileSources {
	s, _ := t.store.(WorkFileSources)
	return s
}

// PageShot returns the reduced picture (JPEG) of the page the attempt looked at last, false when it looked at none.
type PageShot func(workID, executionRequestID string) ([]byte, bool)

// SetPageShot wires the pictures the work core keeps of the pages the turns looked at. It is called once, before any turn.
func (t *WorkFileTransfer) SetPageShot(shot PageShot) { t.pageShot = shot }

// pageShotName is the name of the picture the program attaches for a participant that checked a page.
const pageShotName = "Снимок страницы.jpg"

// refuseFiles is the answer to a prepare whose files this computer cannot take: nothing was staged.
func refuseFiles(call ports.WorkParticipantCall, code, message string) ports.WorkParticipantResponse {
	return ports.WorkParticipantResponse{
		RequestID: call.RequestID, Status: string(workskillv1.StatusRefused), Effect: string(workskillv1.EffectNone),
		Code: code, Message: message, Field: "action.files",
		Recovery: []string{"prepare again with a new request_id and without the file that is refused, or with another file"},
	}
}

// ResolveFiles makes the files of a prepare call host files: each entry the agent named becomes the host form (the id derived from the
// request and the ordinal, and the facts of the copy the store made), so the work core never takes a fact from the agent. A participant that
// only reads the project and attached no picture gets the one of the page it looked at in this attempt (D-246). Any other call that names no
// file, or is no prepare, goes on as it is. A refusal says why, in the words of the export policy, and stages nothing. ws is the
// profile of the turn (its folder and session are the roots of the paths); enabled says whether this computer takes files from agents.
func (t *WorkTurnFiles) ResolveFiles(ctx context.Context, env ports.Envelope, ws *orch.WorkspaceProfile, enabled bool, call ports.WorkParticipantCall) (ports.WorkParticipantCall, *ports.WorkParticipantResponse) {
	if call.Operation != workskillv1.OperationPrepare || env.Payload.WorkAttempt == nil {
		return call, nil
	}
	var args map[string]json.RawMessage
	if json.Unmarshal(call.Args, &args) != nil {
		return call, nil
	}
	var action map[string]json.RawMessage
	if json.Unmarshal(args["action"], &action) != nil {
		return call, nil
	}
	named := len(action["files"]) != 0 && string(action["files"]) != "null"
	if !named && (!enabled || !t.checksPage(action, ws)) {
		return call, nil
	}
	refuse := func(code, message string) (ports.WorkParticipantCall, *ports.WorkParticipantResponse) {
		r := refuseFiles(call, code, message)
		return call, &r
	}
	var wanted []workbridgev1.ActionFile
	if named && json.Unmarshal(action["files"], &wanted) != nil || len(wanted) > workbridgev1.MaxActionFiles {
		return refuse("invalid_files", fmt.Sprintf("files is a list of at most %d entries, each with a path or an id", workbridgev1.MaxActionFiles))
	}
	if len(wanted) == 0 {
		delete(action, "files")
		if !enabled || !t.checksPage(action, ws) {
			return withAction(call, args, action), nil
		}
	}
	if !enabled || t == nil || t.transfer == nil {
		return refuse("files_unsupported", "this computer does not take files from agents")
	}
	resolved := make([]workbridgev1.ActionFile, 0, len(wanted))
	roots := &sourceRoots{ctx: ctx, transfer: t.transfer, ws: ws}
	defer roots.close()
	for i, w := range wanted {
		fileID := work.OutFileID(env.Payload.WorkAttempt.ExecutionRequestID, call.RequestID, i)
		switch {
		case (w.Path == "") == (w.ID == "") || w.FileID != "" || w.SHA256 != "" || w.Bytes != 0 || w.ContentType != "":
			return refuse("invalid_files", fmt.Sprintf("file %d names a path or an id, and nothing else but a name", i))
		case w.ID != "":
			if !work.ValidFileID(w.ID) {
				return refuse("invalid_files", fmt.Sprintf("file %d: the id is not a file id of this work", i))
			}
			resolved = append(resolved, workbridgev1.ActionFile{FileID: fileID, ID: w.ID, Name: w.Name})
		default:
			facts, err := roots.capture(w.Path, fileID)
			if err != nil {
				t.log.InfoContext(ctx, "work file not captured", slog.String("attempt", env.AttemptID), slog.Int("file", i), slog.Any("error", err))
				return refuse(captureCode(err), fmt.Sprintf("file %d (%s) is not attached: %s", i, shownPath(w.Path), captureWords(err)))
			}
			name := w.Name
			sourceName := path.Base(filepath.ToSlash(w.Path))
			if name == "" || attachment.IsDesktopSelection(sourceName) {
				name = sourceName
			}
			resolved = append(resolved, workbridgev1.ActionFile{FileID: fileID, Name: name, ContentType: t.contentType(name, fileID), Bytes: facts.Size, SHA256: facts.SHA256})
		}
	}
	if t.checksPage(action, ws) && !slices.ContainsFunc(resolved, t.isPicture) {
		if shot, ok := t.attachPageShot(ctx, env, call.RequestID, len(resolved)); ok {
			resolved = append(resolved, shot)
		}
	}
	if len(resolved) == 0 {
		return withAction(call, args, action), nil
	}
	raw, err := json.Marshal(resolved)
	if err != nil {
		return refuse("invalid_files", "the files could not be read")
	}
	action["files"] = raw
	return withAction(call, args, action), nil
}

// checksPage reports whether the action hands in the word of a participant that only reads the project: a result or a verdict. The picture of
// the page it looked at goes with it, so whoever judges the result sees the page and not only a retelling (D-246).
func (t *WorkTurnFiles) checksPage(action map[string]json.RawMessage, ws *orch.WorkspaceProfile) bool {
	if t == nil || t.transfer == nil || t.transfer.pageShot == nil || ws == nil || ws.Mode != workbridgev1.WorkspaceRead {
		return false
	}
	var name string
	return json.Unmarshal(action["action"], &name) == nil && (name == workbridgev1.ActionSubmit || name == workbridgev1.ActionReviewVerdict)
}

// isPicture reports whether an attached file is a picture, by its type, its name or, for a file named by its id alone, its first bytes.
func (t *WorkTurnFiles) isPicture(f workbridgev1.ActionFile) bool {
	if strings.HasPrefix(f.ContentType, "image/") || strings.HasPrefix(mime.TypeByExtension(strings.ToLower(path.Ext(f.Name))), "image/") {
		return true
	}
	if f.ID == "" {
		return false
	}
	src, ok, err := t.transfer.Reader(f.ID)
	if err != nil || !ok {
		return false
	}
	defer src.Close() //nolint:errcheck // read-only descriptor
	head := make([]byte, 16)
	n, _ := io.ReadFull(src, head)
	return slices.Contains([]string{".png", ".jpg"}, extensionOf(head[:n]))
}

// attachPageShot stores the picture of the page this very attempt looked at as file ordinal of the request. Nothing about the picture holds the
// hand-in up: without one, or when it cannot be stored, the action goes on as the agent wrote it.
func (t *WorkTurnFiles) attachPageShot(ctx context.Context, env ports.Envelope, requestID string, ordinal int) (workbridgev1.ActionFile, bool) {
	at := env.Payload.WorkAttempt
	if ordinal >= workbridgev1.MaxActionFiles {
		return workbridgev1.ActionFile{}, false
	}
	picture, ok := t.transfer.pageShot(at.WorkID, at.ExecutionRequestID)
	if !ok {
		return workbridgev1.ActionFile{}, false
	}
	fileID := work.OutFileID(at.ExecutionRequestID, requestID, ordinal)
	facts, err := t.transfer.store.Put(ctx, fileID, bytes.NewReader(picture), int64(len(picture)))
	if err != nil {
		t.log.InfoContext(ctx, "the picture of the checked page is not attached", slog.String("attempt", env.AttemptID), slog.Any("error", err))
		return workbridgev1.ActionFile{}, false
	}
	return workbridgev1.ActionFile{FileID: fileID, Name: pageShotName, ContentType: "image/jpeg", Bytes: facts.Size, SHA256: facts.SHA256}, true
}

// withAction returns the call with action put back into its arguments.
func withAction(call ports.WorkParticipantCall, args, action map[string]json.RawMessage) ports.WorkParticipantCall {
	a, _ := json.Marshal(action)
	args["action"] = a
	raw, _ := json.Marshal(args)
	call.Args = raw
	return call
}

// shownPath is the path as the agent wrote it, bounded, for a message back to it.
func shownPath(p string) string {
	if len(p) > 120 {
		return p[:120] + "..."
	}
	return p
}

// sourceRoots opens the folder and the session of a turn once, when a path needs them, and reads sources relative to them.
type sourceRoots struct {
	ctx      context.Context
	transfer *WorkFileTransfer
	ws       *orch.WorkspaceProfile
	open     []rootEntry
	tried    bool
}

type rootEntry struct {
	dir       string
	source    WorkFileSource
	protected []string
}

func (r *sourceRoots) close() {
	for _, e := range r.open {
		_ = e.source.Close()
	}
}

// roots opens the roots the profile names; a turn without a folder has none.
func (r *sourceRoots) roots() error {
	if r.tried {
		return nil
	}
	r.tried = true
	sources := r.transfer.Sources()
	// A turn without a folder has only its session, when the host made one: Folder is empty then and is skipped.
	if sources == nil || r.ws == nil {
		return nil
	}
	for _, dir := range []string{r.ws.Folder, r.ws.Session} {
		if dir == "" {
			continue
		}
		s, err := sources.OpenSource(dir)
		if err != nil {
			return err
		}
		r.open = append(r.open, rootEntry{dir: dir, source: s, protected: protectedUnder(dir, r.ws)})
	}
	return nil
}

// protectedUnder lists the paths of the profile that lie inside root, relative to it: what the tools may not read, and what they may
// read and not write (hooks, git and editor configuration). None of them is exported.
func protectedUnder(root string, ws *orch.WorkspaceProfile) []string {
	var out []string
	for _, p := range append(append([]string{}, ws.DenyPaths...), ws.ReadOnly...) {
		if rel, ok := within(root, p); ok && rel != "" {
			out = append(out, rel)
		}
	}
	return out
}

// within returns p relative to root when p is root or lies under it (both lexically clean), and whether it does.
func within(root, p string) (string, bool) {
	root, p = filepath.Clean(root), filepath.Clean(p)
	if p == root {
		return "", true
	}
	if rel, ok := strings.CutPrefix(p, root+string(filepath.Separator)); ok {
		return filepath.ToSlash(rel), true
	}
	return "", false
}

// capture reads the source named by p and stores it under id. An absolute path must lie inside the folder or the session of the turn; a
// relative one is looked for in the folder, then in the session. The path never leaves the pinned root: that is checked again on every
// component by the store.
func (r *sourceRoots) capture(p, id string) (WorkFilePut, error) {
	if err := r.roots(); err != nil {
		return WorkFilePut{}, err
	}
	if len(r.open) == 0 {
		return WorkFilePut{}, errNoSourceRoot
	}
	if filepath.IsAbs(p) {
		for _, e := range r.open {
			if rel, ok := within(e.dir, p); ok {
				return e.source.Capture(r.ctx, rel, id, e.protected)
			}
		}
		return WorkFilePut{}, errOutsideRoots
	}
	var last error
	for _, e := range r.open {
		put, err := e.source.Capture(r.ctx, p, id, e.protected)
		if err == nil {
			return put, nil
		}
		last = err
		if coded, ok := err.(interface{ ReasonCode() string }); !ok || coded.ReasonCode() != "not_found" {
			return WorkFilePut{}, err
		}
	}
	return WorkFilePut{}, last
}

var (
	errNoSourceRoot = errors.New("this turn has no folder or session to read a file from")
	errOutsideRoots = errors.New("outside_root")
)

// captureCode is the code of a refusal: the reason word of the store, or a word of this host.
func captureCode(err error) string {
	var coded interface{ ReasonCode() string }
	switch {
	case errors.Is(err, errNoSourceRoot):
		return "no_source_root"
	case errors.Is(err, errOutsideRoots):
		return "outside_root"
	case errors.As(err, &coded) && validReasonWord(coded.ReasonCode()):
		return coded.ReasonCode()
	}
	return "io_error"
}

// captureWords tells an agent why a source was refused, without a path of this computer.
func captureWords(err error) string {
	switch captureCode(err) {
	case "refused_name":
		return "a name in the path is protected (secrets, credentials, .git and the files of the profile are never exported)"
	case "symlink_in_path":
		return "the path goes through a symbolic link"
	case "not_regular_file":
		return "it is not a plain file with a single link"
	case "too_large":
		return "it is larger than 25 MiB"
	case "outside_root", "no_source_root":
		return "the path is not inside the folder of the work or the session of the turn"
	case "not_found":
		return "there is no such file"
	case "source_changed":
		return "the file changed while it was read; try again"
	case "store_full":
		return "the file store of this computer is full"
	case "id_conflict":
		return "this request already attached a different file; use a new request_id"
	}
	return "the computer could not read it"
}

// contentType is the type of the file the agent named, from its extension, else from the first bytes of the copy in the store.
func (t *WorkTurnFiles) contentType(name, fileID string) string {
	if ct := mime.TypeByExtension(strings.ToLower(path.Ext(name))); ct != "" {
		ct, _, _ = strings.Cut(ct, ";")
		return ct
	}
	f, ok, err := t.transfer.Reader(fileID)
	if err != nil || !ok {
		return "application/octet-stream"
	}
	defer f.Close() //nolint:errcheck // read-only descriptor
	buf := make([]byte, 512)
	n, _ := f.Read(buf)
	if n > 0 && utf8.Valid(buf[:n]) && !bytes.ContainsRune(buf[:n], 0) {
		return "text/plain"
	}
	return "application/octet-stream"
}

// workFilesOut reports whether this computer takes files from agents now: the file store reads sources, and the live work core names
// work_files_v1, so it keeps the files in its journal. Without either, the tool schema of a turn offers no files.
func (w *Worker) workFilesOut() bool {
	return w.cfg.WorkFiles != nil && w.cfg.WorkFiles.Sources() != nil && w.workCoreState().Files
}

// WorkFileOutCore is the work core as the outbound path of the files sees it (adapters/workapi.Client).
type WorkFileOutCore interface {
	// PendingOutFiles lists the files of the texts of agents Core has not confirmed yet.
	PendingOutFiles(ctx context.Context) ([]workv1.PendingOutFile, error)
	// SettleOutFile records the outcome of a file; commandID names the call, so a repeat answers the receipt of the first.
	SettleOutFile(ctx context.Context, workID, commandID, fileID string, stored bool, reason string) error
}

// settleOutCommandID names the call that settles an outbound file.
func settleOutCommandID(fileID string, stored bool) string {
	if stored {
		return "outfile-" + fileID + "-stored"
	}
	return "outfile-" + fileID + "-failed"
}

// outboundReason maps a failed upload to the reason the work core keeps and whether the failure is final. Core's own words come first:
// a conflict, a mismatch, a file or a quota over its limit, a type the media store does not keep.
func outboundReason(err error) (string, bool) {
	switch wire.CodeOf(err) {
	case workfilesv1.CodeConflict:
		return "conflict", true
	case workfilesv1.CodeMismatch:
		return ReasonBytesMismatch, true
	case workfilesv1.CodeTooLarge:
		return "too_large", true
	case workfilesv1.CodeLimit:
		return "limit", true
	case workfilesv1.CodeUnsupportedType:
		return "unsupported_type", true
	}
	return inboundReason(err)
}

// PassOut uploads every file of the texts of agents Core has not confirmed and settles each in the work core. A file whose
// announcement has not reached Core yet answers "not yet" and stays for the next pass. A refusal that repeating cannot change is told to
// Core first (it releases the reservation of the file and ends the files attached from it), and only then settles the file as failed in
// the work core with its reason; a Core that cannot take that report leaves the file announced until Core expires it, and it is not
// uploaded again by this process. A file attached by the id of another follows its source and never uploads bytes of its own. It returns
// how many were settled and how many are left.
func (i *WorkFileInbox) PassOut(ctx context.Context, core WorkFileOutCore) (settled, left int, err error) {
	pending, err := core.PendingOutFiles(ctx)
	if err != nil {
		return 0, 0, err
	}
	for _, p := range pending {
		if ctx.Err() != nil {
			return settled, left, ctx.Err()
		}
		if i.parkedOut(p.FileID) {
			continue
		}
		stored, reason, ready := true, "", true
		if p.SourceID != "" {
			stored, reason, ready = i.followSource(p)
		} else {
			stored, reason, ready = i.uploadOut(ctx, p)
		}
		if !ready {
			left++
			continue
		}
		if err := core.SettleOutFile(ctx, p.WorkID, settleOutCommandID(p.FileID, stored), p.FileID, stored, reason); err != nil {
			left++
			i.log.WarnContext(ctx, "work file not settled in the work core", slog.String("file", p.FileID), slog.Any("error", err))
			continue
		}
		settled++
	}
	return settled, left, nil
}

// followSource is the outcome of a file attached by id: it is what became of its source, no bytes are sent. ready is false while the
// source is not settled.
func (i *WorkFileInbox) followSource(p workv1.PendingOutFile) (stored bool, reason string, ready bool) {
	switch p.SourceState {
	case workv1.SourceStored:
		return true, "", true
	case workv1.SourceFailed:
		return false, "source_failed", true
	}
	return false, "", false
}

// uploadOut sends the bytes of a file of its own and returns its outcome: stored; failed for good, after Core was told; or not ready, when
// the failure may pass or Core could not be told.
func (i *WorkFileInbox) uploadOut(ctx context.Context, p workv1.PendingOutFile) (stored bool, reason string, ready bool) {
	_, sendErr := i.transfer.Send(ctx, p.FileID, p.Bytes, p.SHA256)
	if sendErr == nil {
		return true, "", true
	}
	reason, final := outboundReason(sendErr)
	if !final {
		i.log.WarnContext(ctx, "work file not uploaded yet", slog.String("file", p.FileID), slog.Any("error", sendErr))
		return false, "", false
	}
	switch err := i.transfer.FailOutbound(ctx, p.FileID, reason, i.transfer.keepFailed(p.FileID)); {
	case err == nil:
		return false, reason, true
	case errors.Is(err, ErrWorkFileFailUnsupported):
		i.parkOut(p.FileID)
		i.log.WarnContext(ctx, "work file failed but Core cannot be told; it stays announced until Core expires it", slog.String("file", p.FileID), slog.String("reason", reason))
	default:
		i.log.WarnContext(ctx, "work file failure not reported to Core yet", slog.String("file", p.FileID), slog.Any("error", err))
	}
	return false, "", false
}

// keepFailed copies the stored bytes of a file that will never reach Core under the kept folder, where the owner can open it, and
// returns the place of the copy, "" when there is none. The name carries the extension the bytes suggest; the owner sees the
// file's own name beside the place.
func (t *WorkFileTransfer) keepFailed(fileID string) string {
	if t.keptDir == "" {
		return ""
	}
	src, ok, err := t.Reader(fileID)
	if err != nil || !ok {
		return ""
	}
	defer src.Close() //nolint:errcheck // read-only descriptor
	head := make([]byte, 512)
	n, err := io.ReadFull(src, head)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return ""
	}
	dir := filepath.Join(t.keptDir, "work-"+filepath.Base(fileID))
	if os.MkdirAll(dir, 0o700) != nil {
		return ""
	}
	at := filepath.Join(dir, filepath.Base(fileID)+extensionOf(head[:n]))
	dst, err := os.OpenFile(at, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600) //nolint:gosec // a validated file id under the state directory
	if err != nil {
		return ""
	}
	_, err = io.Copy(dst, io.MultiReader(bytes.NewReader(head[:n]), src))
	if cerr := dst.Close(); err == nil {
		err = cerr
	}
	if err != nil || !workfilesv1.ValidKeptPath(at) {
		_ = os.Remove(at)
		return ""
	}
	return at
}

// extensionOf is the extension the first bytes of a file suggest, "" for none it knows.
func extensionOf(head []byte) string {
	switch {
	case bytes.HasPrefix(head, []byte("%PDF-")):
		return ".pdf"
	case bytes.HasPrefix(head, []byte("PK\x03\x04")):
		return ".zip"
	case bytes.HasPrefix(head, []byte("\x89PNG\r\n\x1a\n")):
		return ".png"
	case bytes.HasPrefix(head, []byte("\xff\xd8\xff")):
		return ".jpg"
	case startsAsHTML(head):
		return ".html"
	case len(head) > 0 && !bytes.ContainsRune(head, 0) && utf8.Valid(head[:len(head)-partialRune(head)]):
		return ".txt"
	}
	return ""
}

// startsAsHTML reports whether head begins with a tag browsers read a page by (the list of the WHATWG MIME sniffing standard), so a
// fragment without a doctype opens as a page too.
func startsAsHTML(head []byte) bool {
	text := bytes.ToLower(bytes.TrimLeft(head, "\t\n\f\r "))
	for _, tag := range []string{
		"<!doctype html", "<html", "<head", "<script", "<iframe", "<h1", "<div", "<font", "<table", "<a", "<style", "<title", "<b", "<body", "<br", "<p", "<!--",
	} {
		if rest, ok := bytes.CutPrefix(text, []byte(tag)); ok && len(rest) > 0 && (rest[0] == ' ' || rest[0] == '>') {
			return true
		}
	}
	return false
}

// partialRune is the number of bytes at the end of head that only begin a character: head was cut at a fixed size.
func partialRune(head []byte) int {
	for n := 1; n < utf8.UTFMax && n <= len(head); n++ {
		if tail := head[len(head)-n:]; utf8.RuneStart(tail[0]) {
			if utf8.FullRune(tail) {
				return 0
			}
			return n
		}
	}
	return 0
}

// parkOut remembers that a file failed for good and Core cannot be told, so it is not uploaded again until this process restarts.
func (i *WorkFileInbox) parkOut(id string) {
	i.parkMu.Lock()
	defer i.parkMu.Unlock()
	if i.parked == nil {
		i.parked = make(map[string]struct{})
	}
	i.parked[id] = struct{}{}
}

// parkedOut reports whether the file is parked.
func (i *WorkFileInbox) parkedOut(id string) bool {
	i.parkMu.Lock()
	defer i.parkMu.Unlock()
	_, ok := i.parked[id]
	return ok
}
