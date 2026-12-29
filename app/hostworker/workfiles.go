package hostworker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/attachment"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workfilesv1"
)

// ErrWorkFileMismatch reports bytes that are not the size and sha256 the caller was told the file has. A download that
// mismatched publishes nothing into the store.
var ErrWorkFileMismatch = errors.New("work file does not have the announced size or sha256")

// ErrWorkFileFacts reports the facts of a file (its id, size or sha256) that no file can have; nothing is sent or fetched for them.
var ErrWorkFileFacts = errors.New("the facts of the work file are not valid")

// ErrWorkFileRefused wraps a refusal of Core that repeating cannot change (the file is unknown, failed, of another work or
// computer, or over a limit); the wire error is inside it.
var ErrWorkFileRefused = errors.New("core refused the work file")

// WorkFilePut is what the store reports of the bytes it published.
type WorkFilePut struct {
	// Size is the number of bytes stored.
	Size int64
	// SHA256 is the lower-case hex digest of those bytes.
	SHA256 string
}

// WorkFileStore is the one canonical place of the bytes of the files of a Work on this computer (adapters/hostfiles). Put
// publishes the bytes of r under id once, atomically, and refuses another content under the same id; an id that already
// holds the same bytes is reused.
type WorkFileStore interface {
	// Put stores at most limit bytes of r under id.
	Put(ctx context.Context, id string, r io.Reader, limit int64) (WorkFilePut, error)
	// Open opens the stored bytes of id; the descriptor stays valid whatever the sweeper does.
	Open(id string) (*os.File, error)
	// Size returns the size of the stored bytes of id and whether there are any.
	Size(id string) (int64, bool, error)
}

// WorkFileClient moves the bytes over the host route of the Orchestrator (adapters/hostclient.WorkFiles).
type WorkFileClient interface {
	// Download writes the bytes of the file to w, at most maxBytes, and returns the sha256 the answer named.
	Download(ctx context.Context, fileID string, w io.Writer, maxBytes int64) (sha string, err error)
	// Upload sends size bytes of body as the bytes of the announced file whose sha256 is sha.
	Upload(ctx context.Context, fileID string, body io.Reader, size int64, sha string) (workfilesv1.PutResponse, error)
	// Confirm tells Core that the inbound file is in the store (delivered) or could not be taken (failed, with a reason of the closed
	// list of domain/workfile); a repeat and a late update are answered, not refused.
	Confirm(ctx context.Context, fileID string, delivered bool, reason string) (workfilesv1.ConfirmResponse, error)
}

// WorkFileRetry is the policy of the repeat of a transfer that failed for a reason that may pass.
type WorkFileRetry struct {
	// Attempts is how many times a transfer is tried in all; zero is five.
	Attempts int
	// Backoff is the wait after the first failure, doubled after each next one; zero is half a second.
	Backoff time.Duration
	// MaxBackoff bounds the wait; zero is thirty seconds.
	MaxBackoff time.Duration
	// Sleep waits d or until ctx ends; nil waits on the clock.
	Sleep func(ctx context.Context, d time.Duration) error
}

func (p WorkFileRetry) attempts() int {
	if p.Attempts <= 0 {
		return 5
	}
	return p.Attempts
}

func (p WorkFileRetry) wait(ctx context.Context, failures int) error {
	d, limit := p.Backoff, p.MaxBackoff
	if d <= 0 {
		d = 500 * time.Millisecond
	}
	if limit <= 0 {
		limit = 30 * time.Second
	}
	for range failures - 1 {
		d = min(d*2, limit)
	}
	if p.Sleep != nil {
		return p.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// WorkFileTransfer moves the files of a Work between the store of this computer and Core (IMPL-071 P7, stage 3). Both
// directions are idempotent by the id of the file and resumable by its state: a file the store already holds is not fetched
// again, an upload that was stored by an earlier attempt answers the same media id, and a transfer cut in the middle is
// repeated from its start, because a download publishes nothing before its last byte matched the announced size and sha256 and
// an upload of the same bytes is the same call. A refusal that repeating cannot change ends the transfer at once. The
// calls of a turn are not wired to it yet.
type WorkFileTransfer struct {
	transcripts FileTranscripts
	voice       VoiceRecognizer
	store       WorkFileStore
	client      WorkFileClient
	retry       WorkFileRetry
	// delivery and deliveryWait are set once at the start of the program (SetDelivery) and only read afterwards.
	delivery     WorkFileDelivery
	deliveryWait time.Duration
	preview      attachment.AVReader
	// keptDir is where a copy of a failed outbound file is kept for the owner; empty keeps none.
	keptDir string
	// pageShot finds the picture of the page a turn looked at; nil attaches none.
	pageShot PageShot
}

// SetKeptDir names the folder of the kept copies, under the state directory of this computer; it is called once, before any
// transfer. The same age and size bounds as for the files of helpers apply there (D-221 item 5).
func (t *WorkFileTransfer) SetKeptDir(stateRoot string) {
	t.keptDir = filepath.Join(stateRoot, helperKeptDir)
}

// SetAttachmentReader wires the computer's local attachment decoder before any turn.
func (t *WorkFileTransfer) SetAttachmentReader(reader attachment.AVReader) { t.preview = reader }

// WorkFileDelivery receives the pending files of one work at once, for the turn that is about to start (the inbox of the computer).
type WorkFileDelivery interface {
	// DeliverWork receives every file of the work workID that is still pending and settles each, until ctx ends; a file that did not arrive
	// stays pending for the next pass. A ctx that ended is not an error.
	DeliverWork(ctx context.Context, workID string) error
}

// SetDelivery wires the delivery a turn waits on for its pending files, and the longest it waits; zero wait waits for nothing. It is
// called once, before any turn.
func (t *WorkFileTransfer) SetDelivery(d WorkFileDelivery, wait time.Duration) {
	t.delivery, t.deliveryWait = d, wait
}

// Delivery returns the delivery a turn waits on and the window it waits in; nil when no inbox runs on this computer.
func (t *WorkFileTransfer) Delivery() (WorkFileDelivery, time.Duration) {
	return t.delivery, t.deliveryWait
}

// NewWorkFileTransfer wires the transfer; both ports are required.
func NewWorkFileTransfer(store WorkFileStore, client WorkFileClient, retry WorkFileRetry) (*WorkFileTransfer, error) {
	if store == nil || client == nil {
		return nil, errors.New("work file transfer needs a store and a client")
	}
	return &WorkFileTransfer{store: store, client: client, retry: retry}, nil
}

// WorkFileFailer is the optional part of the client that tells Core an outbound file will never be uploaded (adapters/hostclient.WorkFiles).
type WorkFileFailer interface {
	// FailOutbound fails the outbound file with a reason of the closed list and the place of the computer's copy, if any; a repeat
	// answers the state the file is in. A Core that does not serve the report answers an error with a NotSupported() bool method
	// that is true.
	FailOutbound(ctx context.Context, fileID, reason, keptPath string) (workfilesv1.ConfirmResponse, error)
}

// ErrWorkFileFailUnsupported reports that Core cannot be told about a failed outbound file: the client has no such call or Core does not
// serve it. The file stays announced until Core expires it.
var ErrWorkFileFailUnsupported = errors.New("core does not take the report of a failed outbound file")

// FailOutbound tells Core that the outbound file fileID will never be uploaded, so Core releases its reservation and ends the files
// attached from it. It repeats a failure that may pass like the other transfers. A client or a Core without the report is
// [ErrWorkFileFailUnsupported].
func (t *WorkFileTransfer) FailOutbound(ctx context.Context, fileID, reason, keptPath string) error {
	failer, ok := t.client.(WorkFileFailer)
	if !ok {
		return ErrWorkFileFailUnsupported
	}
	err := t.retrying(ctx, func() error {
		_, err := failer.FailOutbound(ctx, fileID, reason, keptPath)
		return err
	})
	var ns interface{ NotSupported() bool }
	if errors.As(err, &ns) && ns.NotSupported() {
		return ErrWorkFileFailUnsupported
	}
	return err
}

// Fetch brings the bytes of the inbound file fileID, which the message announced with size and sha (64 lower-case hex digits),
// into the store. It is done at once when the store already holds those bytes. Bytes that are not those announced are
// [ErrWorkFileMismatch] and are never published; another content under the same id in the store is the store's refusal.
func (t *WorkFileTransfer) Fetch(ctx context.Context, fileID string, size int64, sha string) error {
	if !workfilesv1.ValidFileID(fileID) || size < 1 || size > workfilesv1.MaxFileBytes || len(sha) != 64 {
		return ErrWorkFileFacts
	}
	if have, ok, err := t.store.Size(fileID); err != nil {
		return err
	} else if ok {
		if have != size {
			return ErrWorkFileMismatch
		}
		return t.verifyStored(fileID, sha)
	}
	return t.retrying(ctx, func() error { return t.fetchOnce(ctx, fileID, size, sha) })
}

// verifyStored hashes the stored bytes of id and compares them with sha.
func (t *WorkFileTransfer) verifyStored(id, sha string) error {
	f, err := t.store.Open(id)
	if err != nil {
		return err
	}
	defer f.Close() //nolint:errcheck // read-only descriptor
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return fmt.Errorf("hash stored work file: %w", err)
	}
	if hex.EncodeToString(h.Sum(nil)) != sha {
		return ErrWorkFileMismatch
	}
	return nil
}

// fetchOnce is one attempt: the download is piped into the store, which publishes only if the checking reader reached the
// end of exactly the announced bytes. A failure of the download itself is the cause returned; a failure of the store alone
// (full, a conflicting id) closes the pipe, and the download that stops because of it is not reported as a failure of Core.
func (t *WorkFileTransfer) fetchOnce(ctx context.Context, fileID string, size int64, sha string) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	pr, pw := io.Pipe()
	var abandoned atomic.Bool
	var failure atomic.Pointer[error]
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, err := t.client.Download(ctx, fileID, pw, size)
		if err != nil && !abandoned.Load() {
			failure.Store(&err)
		}
		pw.CloseWithError(err) // a nil error ends the stream normally
	}()
	checked := &checkedReader{r: pr, want: size, sha: sha, hash: sha256.New()}
	_, putErr := t.store.Put(ctx, fileID, checked, size)
	abandoned.Store(true)
	cancel()
	_ = pr.CloseWithError(errors.New("work file download abandoned"))
	<-done
	if cause := failure.Load(); cause != nil {
		return *cause
	}
	if errors.Is(putErr, ErrWorkFileMismatch) {
		return ErrWorkFileMismatch
	}
	return putErr
}

// checkedReader passes the bytes of a download and, at its end, refuses a stream that is not exactly the announced size and
// sha256 with [ErrWorkFileMismatch] instead of an end, so the store never publishes it.
type checkedReader struct {
	r    io.Reader
	want int64
	sha  string
	hash hash.Hash
	n    int64
}

// Read implements io.Reader.
func (c *checkedReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	_, _ = c.hash.Write(p[:n])
	if c.n > c.want {
		return n, ErrWorkFileMismatch
	}
	if errors.Is(err, io.EOF) && (c.n != c.want || hex.EncodeToString(c.hash.Sum(nil)) != c.sha) {
		return n, ErrWorkFileMismatch
	}
	return n, err
}

// Send uploads the bytes of the outbound file fileID from the store; size and sha are the facts the file was announced with.
// The answer is the stored file: a repeat after a lost answer, or after another attempt stored it, answers the same media id.
// A computer that must wait for the announcement to arrive (Core does not know the file yet) repeats on its own.
func (t *WorkFileTransfer) Send(ctx context.Context, fileID string, size int64, sha string) (workfilesv1.PutResponse, error) {
	if !workfilesv1.ValidFileID(fileID) || size < 1 || size > workfilesv1.MaxFileBytes || len(sha) != 64 {
		return workfilesv1.PutResponse{}, ErrWorkFileFacts
	}
	have, ok, err := t.store.Size(fileID)
	if err != nil {
		return workfilesv1.PutResponse{}, err
	}
	if !ok || have != size {
		return workfilesv1.PutResponse{}, ErrWorkFileMismatch
	}
	var out workfilesv1.PutResponse
	err = t.retrying(ctx, func() error {
		f, err := t.store.Open(fileID)
		if err != nil {
			return err
		}
		defer f.Close() //nolint:errcheck // read-only descriptor
		out, err = t.client.Upload(ctx, fileID, f, size, sha)
		return err
	})
	return out, err
}

// Sessions returns the maker of the copies of a turn when the store makes them, nil when it does not.
func (t *WorkFileTransfer) Sessions() WorkFileSessions {
	s, _ := t.store.(WorkFileSessions)
	return s
}

// Reader opens the stored bytes of a file for reading; ok is false when the store holds none.
func (t *WorkFileTransfer) Reader(id string) (f *os.File, ok bool, err error) {
	if _, have, err := t.store.Size(id); err != nil || !have {
		return nil, false, err
	}
	f, err = t.store.Open(id)
	if err != nil {
		return nil, false, err
	}
	return f, true, nil
}

// InboundFile is the facts of one inbound file as the message announced them.
type InboundFile struct {
	ID     string
	Bytes  int64
	SHA256 string
}

// InboundOutcome is what became of one inbound file. Settled is true when Core was told the final state (Delivered, or failed with
// Reason); Err is set when it was not: the transfer or the confirmation failed in a way that may pass, so nothing is told and the
// file is received again later (a temporary error changes no state, IMPL-071 P7 "Records and states").
type InboundOutcome struct {
	ID        string
	Delivered bool
	Reason    string
	Settled   bool
	Err       error
}

// Reasons the host names when it cannot take an inbound file; each is a word of the closed list of domain/workfile ([a-z0-9_]).
const (
	// ReasonBytesMismatch: the bytes are not the size and sha256 the message announced.
	ReasonBytesMismatch = "bytes_mismatch"
	// ReasonCoreRefused: Core refused the bytes for good (the file is unknown, failed, of another work or computer).
	ReasonCoreRefused = "core_refused"
	// ReasonBadFacts: the facts of the file are not those any file can have.
	ReasonBadFacts = "bad_facts"
	// ReasonStoreFailed: the store of the computer refused the file and named no reason.
	ReasonStoreFailed = "store_failed"
)

// ReceiveInbound brings the bytes of each inbound file of a message into the store, one after another, and tells Core the outcome
// of each: delivered when the store holds exactly the announced bytes (a file already stored is verified, not fetched again, so a
// repeat of the same message costs nothing), failed with a reason when this computer cannot ever take it (wrong bytes, a refusal of
// Core that repeating cannot change, a full or conflicting store). One file that fails never stops the others and never touches the
// text of the message, which is accepted apart from its files. A failure that may pass (the stream broke, Core is unavailable) tells
// Core nothing and is returned in [InboundOutcome.Err] for the caller to receive again.
func (t *WorkFileTransfer) ReceiveInbound(ctx context.Context, files []InboundFile) []InboundOutcome {
	out := make([]InboundOutcome, 0, len(files))
	for _, f := range files {
		o := InboundOutcome{ID: f.ID}
		err := t.Fetch(ctx, f.ID, f.Bytes, f.SHA256)
		switch {
		case err == nil:
			o.Delivered = true
		case ctx.Err() != nil:
			o.Err = err
		default:
			if reason, final := inboundReason(err); final {
				o.Reason = reason
			} else {
				o.Err = err
			}
		}
		if o.Err == nil {
			if _, err := t.client.Confirm(ctx, f.ID, o.Delivered, o.Reason); err != nil {
				o.Err = err
			} else {
				o.Settled = true
			}
		}
		out = append(out, o)
	}
	return out
}

// inboundReason maps a failed fetch to the reason Core is told and whether the failure is final for this computer. A refusal of Core
// that repeating cannot change, wrong bytes, the facts that no file has and a refusal of the store that names its reason are final;
// a transport failure is not.
func inboundReason(err error) (string, bool) {
	var coded interface{ ReasonCode() string }
	switch {
	case errors.Is(err, ErrWorkFileMismatch):
		return ReasonBytesMismatch, true
	case errors.Is(err, ErrWorkFileFacts):
		return ReasonBadFacts, true
	case errors.Is(err, ErrWorkFileRefused):
		return ReasonCoreRefused, true
	case errors.As(err, &coded) && validReasonWord(coded.ReasonCode()):
		return coded.ReasonCode(), true
	}
	return "", false
}

// validReasonWord reports a reason Core takes: 1 to 64 characters of a-z, 0-9 and underscore.
func validReasonWord(r string) bool {
	if r == "" || len(r) > 64 {
		return false
	}
	for _, c := range r {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' {
			return false
		}
	}
	return true
}

// retrying runs attempt until it succeeds, fails for good or the attempts are used. A failure may pass when the transport
// could not complete the call (the outcome is unknown) or Core said the file is not known yet; every other refusal of Core is
// final and comes back wrapped in [ErrWorkFileRefused].
func (t *WorkFileTransfer) retrying(ctx context.Context, attempt func() error) error {
	var err error
	for i := 1; i <= t.retry.attempts(); i++ {
		if err = attempt(); err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return err
		}
		if final(err) {
			return fmt.Errorf("%w: %w", ErrWorkFileRefused, err)
		}
		if !transient(err) {
			return err
		}
		if i == t.retry.attempts() {
			break
		}
		if werr := t.retry.wait(ctx, i); werr != nil {
			return err
		}
	}
	return err
}

// transient reports a failure that may pass: no answer was got, Core had a failure of its own, or the announcement of the file
// did not arrive yet.
func transient(err error) bool {
	switch wire.CodeOf(err) {
	case wire.CodeUnavailable, wire.CodeInternal, workfilesv1.CodeNotYet, workfilesv1.CodeBusy, wire.CodeAdmissionUnavailable:
		return true
	}
	return errors.Is(err, io.ErrUnexpectedEOF)
}

// final reports a refusal of Core that repeating cannot change.
func final(err error) bool {
	switch wire.CodeOf(err) {
	case "", wire.CodeUnavailable, wire.CodeInternal, workfilesv1.CodeNotYet, workfilesv1.CodeBusy, wire.CodeAdmissionUnavailable:
		return false
	case wire.CodeNotFound, wire.CodeInvalidState, wire.CodeInvalidRequest, wire.CodeForbidden, wire.CodeUnauthenticated,
		workfilesv1.CodeConflict, workfilesv1.CodeMismatch, workfilesv1.CodeTooLarge, workfilesv1.CodeLimit, workfilesv1.CodeUnsupportedType,
		workbridgev1.CodeBindingMismatch, workbridgev1.CodeBoundElsewhere:
		return true
	}
	return false
}
