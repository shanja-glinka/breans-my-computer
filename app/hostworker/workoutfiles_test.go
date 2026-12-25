package hostworker_test

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"sync"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workfilesv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// outCore is the work core of the outbound path: it lists the files of the texts of agents and records how each was settled.
type outCore struct {
	mu      sync.Mutex
	pending []workv1.PendingOutFile
	settled []string
}

func (c *outCore) PendingFiles(context.Context) ([]workv1.PendingFile, error) { return nil, nil }
func (c *outCore) SettleFile(context.Context, string, string, string, bool, string) error {
	return nil
}

func (c *outCore) PendingOutFiles(context.Context) ([]workv1.PendingOutFile, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]workv1.PendingOutFile(nil), c.pending...), nil
}

func (c *outCore) SettleOutFile(_ context.Context, _, _, fileID string, stored bool, reason string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	state := "stored"
	if !stored {
		state = "failed " + reason
	}
	c.settled = append(c.settled, fileID+" "+state)
	return nil
}

func TestAnAnnouncedFileIsUploadedThenSettledAndAFinalRefusalFailsIt(t *testing.T) {
	body := []byte("the report")
	steps := []func(io.Reader) (workfilesv1.PutResponse, error){
		// 1: stored. 2: Core says it does not know the file yet (a pass later it does). 3: conflict. 4: type refused.
		func(r io.Reader) (workfilesv1.PutResponse, error) {
			_, _ = io.Copy(io.Discard, r)
			return workfilesv1.PutResponse{FileID: wfFile1, MediaID: "m", State: "stored"}, nil
		},
		func(io.Reader) (workfilesv1.PutResponse, error) {
			return workfilesv1.PutResponse{}, wire.NewError(workfilesv1.CodeNotYet, "")
		},
		func(io.Reader) (workfilesv1.PutResponse, error) {
			return workfilesv1.PutResponse{}, wire.NewError(workfilesv1.CodeConflict, "")
		},
		func(io.Reader) (workfilesv1.PutResponse, error) {
			return workfilesv1.PutResponse{}, wire.NewError(workfilesv1.CodeUnsupportedType, "")
		},
	}
	c := &scriptedClient{uploads: steps}
	tr, store := newTransfer(t, c)
	ids := []string{wfFile1, wfFile2, "00000000-0000-4000-8000-0000000000f3", "00000000-0000-4000-8000-0000000000f4"}
	core := &outCore{}
	for _, id := range ids {
		if _, err := store.Put(context.Background(), id, bytes.NewReader(body), 1<<20); err != nil {
			t.Fatal(err)
		}
		core.pending = append(core.pending, workv1.PendingOutFile{WorkID: "w", FileID: id, Bytes: int64(len(body)), SHA256: sha(body)})
	}
	inbox, err := hostworker.NewWorkFileInbox(core, tr, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	// The upload of the second file retries its "not yet" a few times inside the transfer and then leaves the file for the next pass.
	c.uploads = []func(io.Reader) (workfilesv1.PutResponse, error){steps[0], steps[1], steps[1], steps[1], steps[1], steps[2], steps[3]}
	settled, left, err := inbox.PassOut(context.Background(), core)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{wfFile1 + " stored", "00000000-0000-4000-8000-0000000000f3 failed conflict", "00000000-0000-4000-8000-0000000000f4 failed unsupported_type"}
	if settled != 3 || left != 1 || len(core.settled) != 3 {
		t.Fatalf("settled %d left %d: %v", settled, left, core.settled)
	}
	for i, w := range want {
		if core.settled[i] != w {
			t.Errorf("settled[%d] = %q, want %q", i, core.settled[i], w)
		}
	}
	// A final refusal is told to Core before the work core hears of it, so Core releases the reservation and ends the dependants.
	if len(c.failedOut) != 2 || c.failedOut[0] != "00000000-0000-4000-8000-0000000000f3 conflict" || c.failedOut[1] != "00000000-0000-4000-8000-0000000000f4 unsupported_type" {
		t.Fatalf("Core was told: %v", c.failedOut)
	}
}

type unsupportedReportError struct{}

func (unsupportedReportError) Error() string      { return "core does not take the report" }
func (unsupportedReportError) NotSupported() bool { return true }

// A Core that cannot be told of a failed file leaves it announced, as does a report that failed in a way that may pass; the file that
// Core could not be told about is not uploaded again by this process, the other is reported again on the next pass.
func TestAFailedFileStaysAnnouncedWhenCoreCannotBeTold(t *testing.T) {
	body := []byte("the report")
	refuse := func(io.Reader) (workfilesv1.PutResponse, error) {
		return workfilesv1.PutResponse{}, wire.NewError(workfilesv1.CodeUnsupportedType, "")
	}
	c := &scriptedClient{uploads: []func(io.Reader) (workfilesv1.PutResponse, error){refuse}, failOutErr: unsupportedReportError{}}
	tr, store := newTransfer(t, c)
	core := &outCore{}
	if _, err := store.Put(context.Background(), wfFile1, bytes.NewReader(body), 1<<20); err != nil {
		t.Fatal(err)
	}
	core.pending = []workv1.PendingOutFile{{WorkID: "w", FileID: wfFile1, Bytes: int64(len(body)), SHA256: sha(body)}}
	inbox, err := hostworker.NewWorkFileInbox(core, tr, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if settled, left, err := inbox.PassOut(context.Background(), core); err != nil || settled != 0 || left != 1 || len(core.settled) != 0 {
		t.Fatalf("an old Core: settled %d left %d %v %v", settled, left, core.settled, err)
	}
	uploads := c.nUp
	if _, left, _ := inbox.PassOut(context.Background(), core); left != 0 || c.nUp != uploads {
		t.Fatalf("the file that Core cannot be told about was uploaded again: %d uploads, left %d", c.nUp-uploads, left)
	}
	// A report that failed for a moment is repeated on the next pass and then settles.
	c2 := &scriptedClient{uploads: []func(io.Reader) (workfilesv1.PutResponse, error){refuse}, failOutErr: wire.NewError(wire.CodeUnavailable, "")}
	tr2, store2 := newTransfer(t, c2)
	if _, err := store2.Put(context.Background(), wfFile1, bytes.NewReader(body), 1<<20); err != nil {
		t.Fatal(err)
	}
	inbox2, _ := hostworker.NewWorkFileInbox(core, tr2, slog.New(slog.DiscardHandler))
	if settled, left, _ := inbox2.PassOut(context.Background(), core); settled != 0 || left != 1 || len(core.settled) != 0 {
		t.Fatalf("a report that failed for a moment: settled %d left %d %v", settled, left, core.settled)
	}
	c2.failOutErr = nil
	if settled, _, _ := inbox2.PassOut(context.Background(), core); settled != 1 || len(core.settled) != 1 || core.settled[0] != wfFile1+" failed unsupported_type" {
		t.Fatalf("after the report went through: %d %v", settled, core.settled)
	}
}

// A file attached by the id of another carries no bytes: it is settled by what became of its source, uploads nothing, and waits while the
// source is announced.
func TestAFileAttachedByIDFollowsItsSourceAndUploadsNothing(t *testing.T) {
	c := &scriptedClient{uploads: []func(io.Reader) (workfilesv1.PutResponse, error){func(io.Reader) (workfilesv1.PutResponse, error) {
		t.Error("an alias was uploaded")
		return workfilesv1.PutResponse{}, nil
	}}}
	tr, _ := newTransfer(t, c)
	alias := func(id, state string) workv1.PendingOutFile {
		return workv1.PendingOutFile{WorkID: "w", FileID: id, Bytes: 3, SHA256: sha([]byte("abc")), SourceID: wfFile1, SourceState: state}
	}
	core := &outCore{pending: []workv1.PendingOutFile{
		alias("00000000-0000-4000-8000-0000000000a1", workv1.SourceStored),
		alias("00000000-0000-4000-8000-0000000000a2", workv1.SourceFailed),
		alias("00000000-0000-4000-8000-0000000000a3", workv1.SourceAnnounced),
	}}
	inbox, _ := hostworker.NewWorkFileInbox(core, tr, slog.New(slog.DiscardHandler))
	settled, left, err := inbox.PassOut(context.Background(), core)
	if err != nil || settled != 2 || left != 1 || len(core.settled) != 2 || core.settled[0] != "00000000-0000-4000-8000-0000000000a1 stored" || core.settled[1] != "00000000-0000-4000-8000-0000000000a2 failed source_failed" {
		t.Fatalf("settled %d left %d %v %v", settled, left, core.settled, err)
	}
	if c.nUp != 0 || len(c.failedOut) != 0 {
		t.Fatalf("an alias reached Core: %d uploads, %v", c.nUp, c.failedOut)
	}
}

func TestAFileTheStoreNoLongerHoldsFailsInsteadOfWaitingForever(t *testing.T) {
	c := &scriptedClient{uploads: []func(io.Reader) (workfilesv1.PutResponse, error){func(io.Reader) (workfilesv1.PutResponse, error) { return workfilesv1.PutResponse{}, nil }}}
	tr, _ := newTransfer(t, c)
	core := &outCore{pending: []workv1.PendingOutFile{{WorkID: "w", FileID: wfFile1, Bytes: 3, SHA256: sha([]byte("abc"))}}}
	inbox, err := hostworker.NewWorkFileInbox(core, tr, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if settled, _, err := inbox.PassOut(context.Background(), core); err != nil || settled != 1 || len(core.settled) != 1 || core.settled[0] != wfFile1+" failed "+hostworker.ReasonBytesMismatch {
		t.Fatalf("settled %d %v %v", settled, core.settled, err)
	}
}
