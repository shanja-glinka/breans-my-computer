package hostclient

import (
	"context"
	"fmt"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/hostv1"
)

var _ ports.PrincipalCheckSink = (*Client)(nil)

// ReportChecks implements [ports.PrincipalCheckSink]: the checks go to the host's own
// principals:check route over the signed Orchestrator channel (hostv1.PrincipalsCheckPath), and what
// the Orchestrator stored and skipped comes back as a receipt (IMPL-059 B12).
func (c *Client) ReportChecks(ctx context.Context, checks []orch.PrincipalCheck) (orch.CheckReceipt, error) {
	in := hostv1.PrincipalsCheckRequest{Header: wire.V1(), Checks: make([]hostv1.PrincipalCheck, 0, len(checks))}
	for _, check := range checks {
		item := hostv1.PrincipalCheck{
			PrincipalID: check.PrincipalID, CredentialVersion: check.CredentialVersion, Status: check.Status, Code: check.Code, CheckedAt: check.CheckedAt,
			WindowsTruncated: check.WindowsTruncated, Windows: make([]hostv1.CheckWindow, 0, len(check.Windows)),
		}
		for _, w := range check.Windows {
			item.Windows = append(item.Windows, hostv1.CheckWindow{ID: w.ID, UsedPercent: w.UsedPercent, ResetsAt: w.ResetsAt, WindowMinutes: w.WindowMinutes})
		}
		in.Checks = append(in.Checks, item)
	}
	var out hostv1.PrincipalsCheckResponse
	if err := c.http.Post(ctx, hostv1.PrincipalsCheckPath(c.hostID), hostv1.RouteClass, in, &out); err != nil {
		return orch.CheckReceipt{}, fmt.Errorf("report principal checks: %w", err)
	}
	receipt := orch.CheckReceipt{Accepted: out.Accepted}
	for _, s := range out.Skipped {
		receipt.Skipped = append(receipt.Skipped, orch.CheckSkip{PrincipalID: s.PrincipalID, Reason: s.Reason})
	}
	return receipt, nil
}
