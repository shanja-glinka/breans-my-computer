package hostclient_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostclient"
)

// TestWorkSessionProfileForbiddenIsOneRefusal: an Orchestrator that forbids the snapshot answers once through the real HTTP client.
// The error is the domain refusal a host classifies as permanent, the wire code stays in the chain, and the server sees one request.
func TestWorkSessionProfileForbiddenIsOneRefusal(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(wire.NewError(wire.CodeForbidden, ""))
	}))
	t.Cleanup(srv.Close)
	ref := orch.WorkerProfileRef{ID: "p1", Version: 3, Digest: "d3"}
	_, err := hostclient.New(machinehttp.NewClient(srv.URL, 5*time.Second, noSigner{}), "h-1").WorkSessionProfile(context.Background(), uuid.NewString(), ref)
	if !errors.Is(err, orch.ErrWorkSessionForbidden) {
		t.Fatalf("forbidden answer = %v, want the domain refusal", err)
	}
	if wire.CodeOf(err) != wire.CodeForbidden {
		t.Fatalf("the wire code is lost: %v", err)
	}
	if n := hits.Load(); n != 1 {
		t.Fatalf("the forbidden snapshot was requested %d times, want one", n)
	}
}
