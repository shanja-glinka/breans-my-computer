package hostclient_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/telemetry"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/hostv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostclient"
)

// htCapture is what the heartbeat or dispatching route received: the traceparent header and the decoded body.
type htCapture struct {
	mu     sync.Mutex
	header string
	body   hostv1.FenceRequest
}

// htCall calls the heartbeat, or the dispatching, of an attempt from ctx and returns what the Orchestrator side received.
func htCall(ctx context.Context, t *testing.T, dispatching bool) htCapture {
	t.Helper()
	var got htCapture
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
		}
		got.mu.Lock()
		got.header = r.Header.Get("Traceparent")
		if err := json.Unmarshal(raw, &got.body); err != nil {
			t.Errorf("decode body: %v", err)
		}
		got.mu.Unlock()
		if strings.HasSuffix(r.URL.Path, ":dispatching") {
			machinehttp.WriteJSON(w, http.StatusOK, wire.V1())
			return
		}
		machinehttp.WriteJSON(w, http.StatusOK, hostv1.HeartbeatResponse{Header: wire.V1()})
	}))
	t.Cleanup(srv.Close)
	client := hostclient.New(machinehttp.NewClient(srv.URL, 5*time.Second, rtUnsigned{}), "host-1")
	var err error
	if dispatching {
		err = client.Dispatching(ctx, "a1", 1)
	} else {
		_, err = client.Heartbeat(ctx, "a1", 1)
	}
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	got.mu.Lock()
	defer got.mu.Unlock()
	return htCapture{header: got.header, body: got.body}
}

// TestHeartbeatAndDispatchingNameTheTraceOfTheirContext: both calls send the traceparent of their context in the body and in the
// header, and a context without a span sends none (IMPL-084 phase 4-F20).
func TestHeartbeatAndDispatchingNameTheTraceOfTheirContext(t *testing.T) {
	for _, dispatching := range []bool{false, true} {
		name := "heartbeat"
		if dispatching {
			name = "dispatching"
		}
		t.Run(name, func(t *testing.T) {
			ctx := telemetry.ContextFromTraceparent(context.Background(), rtParentA)
			got := htCall(ctx, t, dispatching)
			if got.body.Trace != rtParentA || got.header != rtParentA {
				t.Fatalf("body trace %q, header %q, want %q", got.body.Trace, got.header, rtParentA)
			}
			bare := htCall(context.Background(), t, dispatching)
			if bare.body.Trace != "" || bare.header != "" {
				t.Fatalf("a context without a span sent trace %q, header %q", bare.body.Trace, bare.header)
			}
		})
	}
}
