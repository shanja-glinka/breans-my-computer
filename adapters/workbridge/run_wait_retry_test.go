package workbridge

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
)

// TestWaitRunsRetriesCoreAfterARefusal checks the rollout of design fix C: a refused runs wait is not latched, so a Core that
// supports the wait again (after an upgrade) answers the next call with its changes.
func TestWaitRunsRetriesCoreAfterARefusal(t *testing.T) {
	answers := 0
	srv, fc := newFakeCore(t, func(w http.ResponseWriter, _ call) {
		answers++
		if answers == 1 {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		machinehttp.WriteJSON(w, http.StatusOK, workbridgev1.RunsWaitResponse{Header: wire.V1(), Runs: []workbridgev1.RunToken{{RunID: "run-1", Token: "t2"}}})
	})
	b := newBridge(t, srv, noStates{})
	ctx := context.Background()
	runs := []workbridgev1.RunToken{{RunID: "run-1", Token: "t1"}}
	if _, err := b.WaitRuns(ctx, runs, workbridgev1.MaxWaitMS); !errors.Is(err, ErrWaitUnsupported) {
		t.Fatalf("first call: err = %v, want ErrWaitUnsupported", err)
	}
	changed, err := b.WaitRuns(ctx, runs, workbridgev1.MaxWaitMS)
	if err != nil {
		t.Fatalf("second call after the refusal: %v", err)
	}
	if len(changed) != 1 || changed[0].Token != "t2" || len(fc.calls) != 2 {
		t.Fatalf("second call = %+v after %d calls, want the change of run-1 after two calls", changed, len(fc.calls))
	}
}

// TestWaitRunsKeepsAFailureOtherThanARefusalOutOfTheRefusal checks that a server error of the held wait is an ordinary failure, not
// the refusal that switches the wait off for a probe: the caller pauses on the error and asks again as it does for any call.
func TestWaitRunsKeepsAFailureOtherThanARefusalOutOfTheRefusal(t *testing.T) {
	srv, _ := newFakeCore(t, func(w http.ResponseWriter, _ call) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	b := newBridge(t, srv, noStates{})
	_, err := b.WaitRuns(context.Background(), []workbridgev1.RunToken{{RunID: "run-1"}}, workbridgev1.MaxWaitMS)
	if err == nil || errors.Is(err, ErrWaitUnsupported) {
		t.Fatalf("server error: err = %v, want an ordinary failure", err)
	}
}
