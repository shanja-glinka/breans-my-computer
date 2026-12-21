package orchestration

import (
	"context"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
)

// PrincipalCheckSink is the host's side of the principal check route (IMPL-059 B12): it delivers
// the checks of at most [orch.MaxCheckPrincipals] of the host's own principals to the Orchestrator and
// returns which were stored and which were skipped, each with its reason.
type PrincipalCheckSink interface {
	ReportChecks(ctx context.Context, checks []orch.PrincipalCheck) (orch.CheckReceipt, error)
}
