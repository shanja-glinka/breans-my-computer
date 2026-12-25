package hostclient_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workerprofilev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostclient"
)

// noSigner leaves the test request unsigned: the server under test checks nothing but the body it answers with.
type noSigner struct{}

func (noSigner) Sign(*http.Request, string) error { return nil }

// TestWorkSessionProfileRefusalsAreTyped reads the refusals of the Orchestrator through the real HTTP client against an httptest
// server: a digest that does not match and a secret it does not hold come back as domain codes a host can classify as permanent,
// and the wire code stays in the chain. An answer for another reference is refused the same way.
func TestWorkSessionProfileRefusalsAreTyped(t *testing.T) {
	t.Parallel()
	ref := orch.WorkerProfileRef{ID: "p1", Version: 3, Digest: "d3"}
	for _, tc := range []struct {
		name string
		code wire.Code
		want orch.WorkerProfileCode
	}{
		{"digest mismatch", wire.CodeWorkerProfileDigestMismatch, orch.WorkerProfileDigestMismatch},
		{"secret missing", wire.CodeWorkerProfileSecretMissing, orch.WorkerProfileSecretMissing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(wire.NewError(tc.code, ""))
			}))
			t.Cleanup(srv.Close)
			_, err := hostclient.New(machinehttp.NewClient(srv.URL, 5*time.Second, noSigner{}), "h-1").WorkSessionProfile(context.Background(), uuid.NewString(), ref)
			if code, ok := orch.WorkerProfileCodeOf(err); !ok || code != tc.want {
				t.Fatalf("refusal = %v, want the domain code %s", err, tc.want)
			}
			if wire.CodeOf(err) != tc.code {
				t.Fatalf("the wire code is lost: %v", err)
			}
		})
	}
	t.Run("answer for another digest", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(workerprofilev1.WorkSessionProfileResponse{Header: wire.V1(), Ref: workerprofilev1.Ref{ID: "p1", Version: 3, Digest: "other"}})
		}))
		t.Cleanup(srv.Close)
		_, err := hostclient.New(machinehttp.NewClient(srv.URL, 5*time.Second, noSigner{}), "h-1").WorkSessionProfile(context.Background(), uuid.NewString(), ref)
		if !errors.Is(err, hostclient.ErrWorkSessionProfileAnswer) {
			t.Fatalf("answer = %v, want the answer refusal", err)
		}
		if code, ok := orch.WorkerProfileCodeOf(err); !ok || code != orch.WorkerProfileDigestMismatch {
			t.Fatalf("answer for another digest is not a digest refusal: %v", err)
		}
	})
}
