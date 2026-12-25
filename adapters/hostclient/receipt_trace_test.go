package hostclient_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/telemetry"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/hostv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostclient"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostjournal"
)

const (
	rtParentA = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	rtParentB = "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01"
	rtForeign = "00-11111111111111111111111111111111-2222222222222222-01"
)

// rtUnsigned leaves the request unsigned: the test reads only what the client sends.
type rtUnsigned struct{}

func (rtUnsigned) Sign(*http.Request, string) error { return nil }

// rtCapture is what the receipts route received: the traceparent header and the decoded body.
type rtCapture struct {
	mu     sync.Mutex
	header string
	body   hostv1.ReceiptsRequest
}

// rtPost posts the receipts through the host client from ctx and returns what the Orchestrator side received.
func rtPost(ctx context.Context, t *testing.T, receipts ...orch.Receipt) rtCapture {
	t.Helper()
	var got rtCapture
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
		}
		got.mu.Lock()
		defer got.mu.Unlock()
		got.header = r.Header.Get("Traceparent")
		if err := json.Unmarshal(raw, &got.body); err != nil {
			t.Errorf("decode body: %v", err)
		}
		machinehttp.WriteJSON(w, http.StatusOK, hostv1.ReceiptsResponse{Header: wire.V1()})
	}))
	t.Cleanup(srv.Close)
	client := hostclient.New(machinehttp.NewClient(srv.URL, 5*time.Second, rtUnsigned{}), "host-1")
	if err := client.Receipts(ctx, receipts[0].AttemptID, receipts); err != nil {
		t.Fatalf("receipts: %v", err)
	}
	got.mu.Lock()
	defer got.mu.Unlock()
	return rtCapture{header: got.header, body: got.body}
}

// rtSend posts one progress receipt per trace, each naming the given trace.
func rtSend(ctx context.Context, t *testing.T, traces ...string) rtCapture {
	t.Helper()
	receipts := make([]orch.Receipt, 0, len(traces))
	for i, tr := range traces {
		receipts = append(receipts, orch.Receipt{AttemptID: "a1", Kind: orch.ReceiptProgress, Seq: i + 1, Fence: 1, Body: []byte(`{}`), Trace: tr})
	}
	return rtPost(ctx, t, receipts...)
}

// A batch whose receipts share one parent names it as the request's traceparent, and every receipt names its own.
func TestReceiptsNameTheParentOfTheBatch(t *testing.T) {
	t.Parallel()
	got := rtSend(context.Background(), t, rtParentA, rtParentA)
	if got.header != rtParentA {
		t.Fatalf("traceparent %q, want the batch parent %q", got.header, rtParentA)
	}
	if len(got.body.Receipts) != 2 || got.body.Receipts[0].Trace != rtParentA || got.body.Receipts[1].Trace != rtParentA {
		t.Fatalf("receipt traces %+v, want both %q", got.body.Receipts, rtParentA)
	}
}

// A batch with different parents sends no batch header; each receipt keeps its own parent.
func TestReceiptsWithDifferentParentsCarryTheirOwn(t *testing.T) {
	t.Parallel()
	got := rtSend(context.Background(), t, rtParentA, rtParentB)
	if got.header != "" {
		t.Fatalf("traceparent %q on a batch with two parents", got.header)
	}
	if len(got.body.Receipts) != 2 || got.body.Receipts[0].Trace != rtParentA || got.body.Receipts[1].Trace != rtParentB {
		t.Fatalf("receipt traces %+v", got.body.Receipts)
	}
}

// A malformed parent after a foreign HTTP span sends neither the foreign span nor a parent.
func TestMalformedReceiptParentAfterForeignSpanSendsNoParent(t *testing.T) {
	t.Parallel()
	foreign := telemetry.ContextFromTraceparent(context.Background(), rtForeign)
	got := rtSend(foreign, t, "not a traceparent")
	if got.header != "" {
		t.Fatalf("traceparent %q from a foreign span", got.header)
	}
	if len(got.body.Receipts) != 1 || got.body.Receipts[0].Trace != "" {
		t.Fatalf("receipt traces %+v, want none", got.body.Receipts)
	}
}

// The valid parent of the batch replaces a foreign span in the caller's context.
func TestBatchParentReplacesAForeignSpan(t *testing.T) {
	t.Parallel()
	foreign := telemetry.ContextFromTraceparent(context.Background(), rtForeign)
	got := rtSend(foreign, t, rtParentA)
	if got.header != rtParentA {
		t.Fatalf("traceparent %q, want %q", got.header, rtParentA)
	}
}

// A receipt the journal recovers after a restart goes out under its parent, and the journal drops it only once the POST is done:
// the trace survives Recover, POST and ACK (IMPL-083 F20).
func TestRecoveredReceiptIsPostedUnderItsParentAndAcknowledged(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	j, err := hostjournal.New(root)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := j.Begin(telemetry.ContextFromTraceparent(ctx, rtParentA), "attempt", 7); !ok || err != nil {
		t.Fatalf("begin %v %v", ok, err)
	}
	if err := j.Dispatch(ctx, "attempt", 7); err != nil {
		t.Fatal(err)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	if j, err = hostjournal.New(root); err != nil {
		t.Fatal(err)
	}
	if err := j.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	pending, err := j.Pending(ctx)
	if err != nil || len(pending) != 1 || pending[0].Trace != rtParentA {
		t.Fatalf("pending %+v %v, want one receipt under %q", pending, err, rtParentA)
	}
	got := rtPost(ctx, t, pending...)
	if got.header != rtParentA || len(got.body.Receipts) != 1 || got.body.Receipts[0].Trace != rtParentA {
		t.Fatalf("posted under %q with %+v, want the recovered receipt under %q", got.header, got.body.Receipts, rtParentA)
	}
	if err := j.Ack(ctx, pending[0]); err != nil {
		t.Fatal(err)
	}
	if left, err := j.Pending(ctx); err != nil || len(left) != 0 {
		t.Fatalf("after the ACK: %+v %v", left, err)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
}

// The port envelope keeps the trace the Orchestrator sent with the dispatch; an envelope without one has none.
func TestEnvelopeKeepsTheDispatchTrace(t *testing.T) {
	t.Parallel()
	if env := hostclient.Envelope(hostv1.DispatchEnvelope{AttemptID: "a1", Trace: rtParentA}); env.Trace != rtParentA {
		t.Fatalf("trace %q, want %q", env.Trace, rtParentA)
	}
	if env := hostclient.Envelope(hostv1.DispatchEnvelope{AttemptID: "a1"}); env.Trace != "" {
		t.Fatalf("trace %q on an envelope without one", env.Trace)
	}
}
