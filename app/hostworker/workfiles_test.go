package hostworker_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workfilesv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

const (
	wfFile1 = "00000000-0000-4000-8000-0000000000f1"
	wfFile2 = "00000000-0000-4000-8000-0000000000f2"
)

// dirStore is a store of files in a directory that publishes a file only when its reader ended without an error, as the
// store of the computer does.
type dirStore struct {
	dir    string
	mu     sync.Mutex
	puts   int
	failed int
}

func (s *dirStore) path(id string) string { return filepath.Join(s.dir, id) }

func (s *dirStore) Put(_ context.Context, id string, r io.Reader, limit int64) (hostworker.WorkFilePut, error) {
	s.mu.Lock()
	s.puts++
	s.mu.Unlock()
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil || int64(len(b)) > limit {
		s.mu.Lock()
		s.failed++
		s.mu.Unlock()
		if err == nil {
			err = errors.New("too large")
		}
		return hostworker.WorkFilePut{}, err
	}
	if err := os.WriteFile(s.path(id), b, 0o600); err != nil {
		return hostworker.WorkFilePut{}, err
	}
	h := sha256.Sum256(b)
	return hostworker.WorkFilePut{Size: int64(len(b)), SHA256: hex.EncodeToString(h[:])}, nil
}

func (s *dirStore) Open(id string) (*os.File, error) { return os.Open(s.path(id)) }

func (s *dirStore) Size(id string) (size int64, ok bool, err error) {
	info, err := os.Stat(s.path(id))
	if errors.Is(err, os.ErrNotExist) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return info.Size(), true, nil
}

func (s *dirStore) has(id string) bool { _, ok, _ := s.Size(id); return ok }

// scriptedClient plays one scripted behavior per call and then the last one again.
type scriptedClient struct {
	mu        sync.Mutex
	downloads []func(w io.Writer) (string, error)
	uploads   []func(body io.Reader) (workfilesv1.PutResponse, error)
	nDown     int
	nUp       int
	// confirmed lists the confirmations Core took, as "<id> <state> <reason>"; confirmErr fails the next one.
	confirmed  []string
	confirmErr error
	// failedOut lists the outbound files Core was told will never be uploaded, as "<id> <reason>"; failOutErr is returned by every report.
	failedOut  []string
	failOutErr error
}

// FailOutbound records the report of a failed outbound file.
func (c *scriptedClient) FailOutbound(_ context.Context, id, reason, _ string) (workfilesv1.ConfirmResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.failOutErr != nil {
		return workfilesv1.ConfirmResponse{}, c.failOutErr
	}
	c.failedOut = append(c.failedOut, id+" "+reason)
	return workfilesv1.ConfirmResponse{FileID: id, State: "failed", Applied: true}, nil
}

func (c *scriptedClient) Download(_ context.Context, _ string, w io.Writer, _ int64) (string, error) {
	c.mu.Lock()
	step := c.downloads[min(c.nDown, len(c.downloads)-1)]
	c.nDown++
	c.mu.Unlock()
	return step(w)
}

func (c *scriptedClient) Upload(_ context.Context, _ string, body io.Reader, _ int64, _ string) (workfilesv1.PutResponse, error) {
	c.mu.Lock()
	step := c.uploads[min(c.nUp, len(c.uploads)-1)]
	c.nUp++
	c.mu.Unlock()
	return step(body)
}

// Confirm records the confirmations a test sent; a failure scripted in confirmErr is returned once.
func (c *scriptedClient) Confirm(_ context.Context, id string, delivered bool, reason string) (workfilesv1.ConfirmResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.confirmErr != nil {
		err := c.confirmErr
		c.confirmErr = nil
		return workfilesv1.ConfirmResponse{}, err
	}
	state := "delivered"
	if !delivered {
		state = "failed"
	}
	c.confirmed = append(c.confirmed, id+" "+state+" "+reason)
	return workfilesv1.ConfirmResponse{FileID: id, State: state, Applied: true}, nil
}

func sha(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func newTransfer(t *testing.T, c *scriptedClient) (*hostworker.WorkFileTransfer, *dirStore) {
	t.Helper()
	store := &dirStore{dir: t.TempDir()}
	tr, err := hostworker.NewWorkFileTransfer(store, c, hostworker.WorkFileRetry{Attempts: 4, Sleep: func(context.Context, time.Duration) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	return tr, store
}

func writes(b []byte) func(io.Writer) (string, error) {
	return func(w io.Writer) (string, error) {
		_, err := w.Write(b)
		return sha(b), err
	}
}

func fails(err error) func(io.Writer) (string, error) {
	return func(io.Writer) (string, error) { return "", err }
}

func unavailable() error { return wire.NewError(wire.CodeUnavailable, "the stream broke") }

// TestFetchIsIdempotentByTheIDOfTheFile: the bytes come once; a file the store already holds is not fetched again.
func TestFetchIsIdempotentByTheIDOfTheFile(t *testing.T) {
	content := bytes.Repeat([]byte("data"), 1000)
	c := &scriptedClient{downloads: []func(io.Writer) (string, error){writes(content)}}
	tr, store := newTransfer(t, c)
	if err := tr.Fetch(context.Background(), wfFile1, int64(len(content)), sha(content)); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(store.path(wfFile1)); !bytes.Equal(got, content) {
		t.Fatal("the store holds other bytes")
	}
	if err := tr.Fetch(context.Background(), wfFile1, int64(len(content)), sha(content)); err != nil || c.nDown != 1 {
		t.Fatalf("a second fetch: %v after %d downloads", err, c.nDown)
	}
	// The same id with other facts is a mismatch, never a second download that could replace the stored bytes.
	if err := tr.Fetch(context.Background(), wfFile1, int64(len(content)), sha([]byte("other"))); !errors.Is(err, hostworker.ErrWorkFileMismatch) || c.nDown != 1 {
		t.Fatalf("another sha: %v", err)
	}
}

// TestFetchCutInTheMiddleIsRepeatedFromTheStart: a stream that breaks publishes nothing, and the repeat brings the whole file.
func TestFetchCutInTheMiddleIsRepeatedFromTheStart(t *testing.T) {
	content := bytes.Repeat([]byte("0123456789"), 5000)
	cut := func(w io.Writer) (string, error) {
		_, _ = w.Write(content[:len(content)/2])
		return "", unavailable()
	}
	c := &scriptedClient{downloads: []func(io.Writer) (string, error){cut, cut, writes(content)}}
	tr, store := newTransfer(t, c)
	if err := tr.Fetch(context.Background(), wfFile1, int64(len(content)), sha(content)); err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if c.nDown != 3 || store.failed != 2 {
		t.Fatalf("downloads %d, failed stores %d", c.nDown, store.failed)
	}
	if got, _ := os.ReadFile(store.path(wfFile1)); !bytes.Equal(got, content) {
		t.Fatal("the store holds a partial file")
	}
}

// TestFetchNeverPublishesWrongBytes: bytes of another size or sha256 than announced are refused once, not repeated.
func TestFetchNeverPublishesWrongBytes(t *testing.T) {
	content := []byte("the announced bytes")
	for name, served := range map[string][]byte{"another sha256": []byte("another bytes!!!!!!"), "fewer bytes": content[:5], "more bytes": append(append([]byte{}, content...), '!')} {
		c := &scriptedClient{downloads: []func(io.Writer) (string, error){writes(served)}}
		tr, store := newTransfer(t, c)
		err := tr.Fetch(context.Background(), wfFile1, int64(len(content)), sha(content))
		if !errors.Is(err, hostworker.ErrWorkFileMismatch) || store.has(wfFile1) || c.nDown != 1 {
			t.Errorf("%s: err %v published %v downloads %d", name, err, store.has(wfFile1), c.nDown)
		}
	}
}

// TestFetchRepeatsWhatMayPassAndStopsAtARefusal: not-yet and an unavailable Core are repeated; a refusal is final.
func TestFetchRepeatsWhatMayPassAndStopsAtARefusal(t *testing.T) {
	content := []byte("bytes")
	c := &scriptedClient{downloads: []func(io.Writer) (string, error){fails(wire.NewError(workfilesv1.CodeNotYet, "")), fails(wire.NewError(workfilesv1.CodeBusy, "")), fails(unavailable()), writes(content)}}
	tr, _ := newTransfer(t, c)
	if err := tr.Fetch(context.Background(), wfFile1, int64(len(content)), sha(content)); err != nil || c.nDown != 4 {
		t.Fatalf("transient: %v after %d", err, c.nDown)
	}
	for _, code := range []wire.Code{wire.CodeNotFound, wire.CodeInvalidState, workfilesv1.CodeConflict} {
		c := &scriptedClient{downloads: []func(io.Writer) (string, error){fails(wire.NewError(code, "")), writes(content)}}
		tr, store := newTransfer(t, c)
		err := tr.Fetch(context.Background(), wfFile2, int64(len(content)), sha(content))
		if !errors.Is(err, hostworker.ErrWorkFileRefused) || wire.CodeOf(err) != code || c.nDown != 1 || store.has(wfFile2) {
			t.Errorf("%s: %v after %d downloads", code, err, c.nDown)
		}
	}
	// The attempts are bounded: a Core that never answers ends the transfer with the last failure.
	down := &scriptedClient{downloads: []func(io.Writer) (string, error){fails(unavailable())}}
	tr, _ = newTransfer(t, down)
	if err := tr.Fetch(context.Background(), wfFile1, int64(len(content)), sha(content)); wire.CodeOf(err) != wire.CodeUnavailable || down.nDown != 4 {
		t.Fatalf("exhausted: %v after %d", err, down.nDown)
	}
}

func TestFetchRefusesBadFacts(t *testing.T) {
	tr, _ := newTransfer(t, &scriptedClient{downloads: []func(io.Writer) (string, error){fails(unavailable())}})
	for name, args := range map[string]struct {
		id   string
		size int64
		sha  string
	}{"an id that is not a uuid": {"../x", 1, sha(nil)}, "an empty file": {wfFile1, 0, sha(nil)}, "a file over the limit": {wfFile1, 26 << 20, sha(nil)}, "no sha256": {wfFile1, 1, ""}} {
		if err := tr.Fetch(context.Background(), args.id, args.size, args.sha); err == nil {
			t.Errorf("%s was fetched", name)
		}
	}
}

// TestSendUploadsFromTheStoreAndRepeatsAfterACut: an upload cut in the middle is repeated whole from a fresh descriptor, and a
// repeat of one that was stored answers the same media id.
func TestSendUploadsFromTheStoreAndRepeatsAfterACut(t *testing.T) {
	content := bytes.Repeat([]byte("out"), 4000)
	var seen [][]byte
	var mu sync.Mutex
	record := func(body io.Reader, cutAt int) ([]byte, error) {
		b, err := io.ReadAll(body)
		mu.Lock()
		seen = append(seen, b)
		mu.Unlock()
		if cutAt >= 0 {
			return b[:cutAt], unavailable()
		}
		return b, err
	}
	answer := workfilesv1.PutResponse{Header: wire.V1(), FileID: wfFile1, MediaID: "media-1", State: "stored"}
	c := &scriptedClient{uploads: []func(io.Reader) (workfilesv1.PutResponse, error){
		func(body io.Reader) (workfilesv1.PutResponse, error) {
			_, err := record(body, 100)
			return workfilesv1.PutResponse{}, err
		},
		func(body io.Reader) (workfilesv1.PutResponse, error) {
			if _, err := record(body, -1); err != nil {
				return workfilesv1.PutResponse{}, err
			}
			return answer, nil
		},
	}}
	tr, store := newTransfer(t, c)
	if err := os.WriteFile(store.path(wfFile1), content, 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := tr.Send(context.Background(), wfFile1, int64(len(content)), sha(content))
	if err != nil || out.MediaID != "media-1" || c.nUp != 2 {
		t.Fatalf("send: %+v %v after %d uploads", out, err, c.nUp)
	}
	for i, b := range seen {
		if !bytes.Equal(b, content) {
			t.Fatalf("attempt %d sent %d bytes that are not the file", i, len(b))
		}
	}
}

func TestSendWaitsForTheAnnouncementAndStopsAtAConflict(t *testing.T) {
	content := []byte("out bytes")
	ok := func(io.Reader) (workfilesv1.PutResponse, error) {
		return workfilesv1.PutResponse{Header: wire.V1(), FileID: wfFile1, MediaID: "m", State: "stored", Replayed: true}, nil
	}
	notYet := func(io.Reader) (workfilesv1.PutResponse, error) {
		return workfilesv1.PutResponse{}, wire.NewError(workfilesv1.CodeNotYet, "")
	}
	busy := func(io.Reader) (workfilesv1.PutResponse, error) {
		return workfilesv1.PutResponse{}, wire.NewError(workfilesv1.CodeBusy, "")
	}
	c := &scriptedClient{uploads: []func(io.Reader) (workfilesv1.PutResponse, error){notYet, busy, notYet, ok}}
	tr, store := newTransfer(t, c)
	_ = os.WriteFile(store.path(wfFile1), content, 0o600)
	if out, err := tr.Send(context.Background(), wfFile1, int64(len(content)), sha(content)); err != nil || !out.Replayed || c.nUp != 4 {
		t.Fatalf("not yet: %+v %v after %d", out, err, c.nUp)
	}
	conflict := &scriptedClient{uploads: []func(io.Reader) (workfilesv1.PutResponse, error){
		func(io.Reader) (workfilesv1.PutResponse, error) {
			return workfilesv1.PutResponse{}, wire.NewError(workfilesv1.CodeConflict, "")
		}, ok,
	}}
	tr, store = newTransfer(t, conflict)
	_ = os.WriteFile(store.path(wfFile1), content, 0o600)
	if _, err := tr.Send(context.Background(), wfFile1, int64(len(content)), sha(content)); !errors.Is(err, hostworker.ErrWorkFileRefused) || conflict.nUp != 1 {
		t.Fatalf("conflict: %v after %d", err, conflict.nUp)
	}
	// A file the store does not hold, or holds with another size, is never uploaded.
	if _, err := tr.Send(context.Background(), wfFile2, 3, sha([]byte("abc"))); !errors.Is(err, hostworker.ErrWorkFileMismatch) {
		t.Fatalf("missing: %v", err)
	}
	if _, err := tr.Send(context.Background(), wfFile1, int64(len(content))+1, sha(content)); !errors.Is(err, hostworker.ErrWorkFileMismatch) {
		t.Fatalf("another size: %v", err)
	}
}

func TestTransferStopsWhenTheContextEnds(t *testing.T) {
	c := &scriptedClient{downloads: []func(io.Writer) (string, error){fails(unavailable())}}
	store := &dirStore{dir: t.TempDir()}
	ctx, cancel := context.WithCancel(context.Background())
	tr, err := hostworker.NewWorkFileTransfer(store, c, hostworker.WorkFileRetry{Attempts: 10, Sleep: func(context.Context, time.Duration) error { cancel(); return ctx.Err() }})
	if err != nil {
		t.Fatal(err)
	}
	if err := tr.Fetch(ctx, wfFile1, 5, sha([]byte("12345"))); err == nil || c.nDown != 1 {
		t.Fatalf("after cancel: %v, %d downloads", err, c.nDown)
	}
	if _, err := hostworker.NewWorkFileTransfer(nil, c, hostworker.WorkFileRetry{}); err == nil {
		t.Fatal("a transfer without a store")
	}
}

// codedError is a refusal of the store that names its reason, as the store of the computer does.
type codedError struct{ reason string }

func (e codedError) Error() string      { return "store refused: " + e.reason }
func (e codedError) ReasonCode() string { return e.reason }

// TestReceiveInboundDeliversEachFileAndOneFailureLosesNothingElse: every file of a message is fetched into the store and confirmed
// delivered; a file whose bytes are wrong is confirmed failed with its reason and the others still arrive; a file already in the store
// is verified, not fetched, and a repeat of the whole message confirms the same again.
func TestReceiveInboundDeliversEachFileAndOneFailureLosesNothingElse(t *testing.T) {
	good := bytes.Repeat([]byte("good"), 100)
	other := bytes.Repeat([]byte("other"), 100)
	c := &scriptedClient{downloads: []func(io.Writer) (string, error){writes(good), writes([]byte("not what was announced"))}}
	tr, store := newTransfer(t, c)
	files := []hostworker.InboundFile{{ID: wfFile1, Bytes: int64(len(good)), SHA256: sha(good)}, {ID: wfFile2, Bytes: int64(len(other)), SHA256: sha(other)}}

	out := tr.ReceiveInbound(context.Background(), files)
	if len(out) != 2 || !out[0].Delivered || !out[0].Settled || out[1].Delivered || !out[1].Settled || out[1].Reason != hostworker.ReasonBytesMismatch {
		t.Fatalf("outcomes: %+v", out)
	}
	if !store.has(wfFile1) || store.has(wfFile2) {
		t.Fatalf("store holds: first %v, second %v", store.has(wfFile1), store.has(wfFile2))
	}
	if want := []string{wfFile1 + " delivered ", wfFile2 + " failed " + hostworker.ReasonBytesMismatch}; !slices.Equal(c.confirmed, want) {
		t.Fatalf("confirmed %v, want %v", c.confirmed, want)
	}
	downloads := c.nDown
	if out = tr.ReceiveInbound(context.Background(), files[:1]); !out[0].Delivered || !out[0].Settled || c.nDown != downloads {
		t.Fatalf("a repeat: %+v after %d downloads (was %d)", out, c.nDown, downloads)
	}
}

// TestReceiveInboundTellsCoreNothingOfATemporaryFailure: a stream that keeps breaking, an unavailable Core on the confirmation and a
// cancelled context leave the file unsettled with their error, so the file is received again; a refusal of Core that repeating cannot
// change, and a refusal of the store that names its reason, are final and name theirs.
func TestReceiveInboundTellsCoreNothingOfATemporaryFailure(t *testing.T) {
	content := []byte("bytes")
	file := []hostworker.InboundFile{{ID: wfFile1, Bytes: int64(len(content)), SHA256: sha(content)}}

	c := &scriptedClient{downloads: []func(io.Writer) (string, error){fails(unavailable())}}
	tr, _ := newTransfer(t, c)
	if out := tr.ReceiveInbound(context.Background(), file); out[0].Settled || out[0].Err == nil || len(c.confirmed) != 0 {
		t.Fatalf("a broken stream: %+v, confirmed %v", out, c.confirmed)
	}

	c = &scriptedClient{downloads: []func(io.Writer) (string, error){writes(content)}, confirmErr: unavailable()}
	tr, store := newTransfer(t, c)
	if out := tr.ReceiveInbound(context.Background(), file); out[0].Settled || out[0].Err == nil || !store.has(wfFile1) {
		t.Fatalf("an unavailable core on the confirmation: %+v", out)
	}
	if out := tr.ReceiveInbound(context.Background(), file); !out[0].Settled || !out[0].Delivered || c.nDown != 1 {
		t.Fatalf("the repeat settles the stored file without a second download: %+v after %d downloads", out, c.nDown)
	}

	c = &scriptedClient{downloads: []func(io.Writer) (string, error){fails(wire.NewError(wire.CodeNotFound, ""))}}
	tr, _ = newTransfer(t, c)
	if out := tr.ReceiveInbound(context.Background(), file); !out[0].Settled || out[0].Delivered || out[0].Reason != hostworker.ReasonCoreRefused {
		t.Fatalf("a refusal of Core: %+v", out)
	}

	c = &scriptedClient{downloads: []func(io.Writer) (string, error){fails(codedError{"store_full"})}}
	tr, _ = newTransfer(t, c)
	if out := tr.ReceiveInbound(context.Background(), file); !out[0].Settled || out[0].Reason != "store_full" {
		t.Fatalf("a full store: %+v", out)
	}

	c = &scriptedClient{downloads: []func(io.Writer) (string, error){writes(content)}}
	tr, _ = newTransfer(t, c)
	if out := tr.ReceiveInbound(context.Background(), []hostworker.InboundFile{{ID: "../x", Bytes: 1, SHA256: "x"}}); !out[0].Settled || out[0].Reason != hostworker.ReasonBadFacts {
		t.Fatalf("facts no file has: %+v", out)
	}
}
