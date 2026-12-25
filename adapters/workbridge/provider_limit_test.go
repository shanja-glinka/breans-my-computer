package workbridge

import (
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// TestFailedReportKeepsTheProviderLimit is OQ-34 at the bridge: the limit travels as the reason of a failed report, which
// the bridge keeps as it is, so the local core reads the limit and its reset time; no new status is needed.
func TestFailedReportKeepsTheProviderLimit(t *testing.T) {
	t.Parallel()
	const reason = "provider_limit:2026-11-05T15:40:00Z"
	got, err := reportOf("exec-1", workbridgev1.Report{ExecutionRequestID: "exec-1", Status: workbridgev1.StatusFailed, Reason: reason})
	if err != nil || got.Status != workstate.ExecutionFailed || got.Reason != reason {
		t.Fatalf("report = %+v, %v", got, err)
	}
	if at, limited := workbridgev1.ParseProviderLimit(got.Reason); !limited || at.IsZero() {
		t.Fatalf("the limit is lost: %v %v", at, limited)
	}
}
