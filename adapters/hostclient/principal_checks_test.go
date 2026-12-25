package hostclient_test

import (
	"context"
	"errors"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/hostv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostclient"
)

type recordingTransport struct {
	path, route string
	in          hostv1.PrincipalsCheckRequest
	out         hostv1.PrincipalsCheckResponse
	err         error
}

func (r *recordingTransport) Post(_ context.Context, path, route string, in, out any) error {
	r.path, r.route = path, route
	r.in = in.(hostv1.PrincipalsCheckRequest)
	if r.err != nil {
		return r.err
	}
	*out.(*hostv1.PrincipalsCheckResponse) = r.out
	return nil
}

// The report goes to the host's own principals:check route, signed as a host call, with the raw
// windows; what the Orchestrator took and skipped comes back as a receipt.
func TestReportChecksPostsTheChecksAndReturnsTheReceipt(t *testing.T) {
	t.Parallel()
	reset := time.Date(2026, 10, 13, 15, 0, 0, 0, time.UTC)
	minutes := 300
	transport := &recordingTransport{out: hostv1.PrincipalsCheckResponse{Accepted: []string{"w-claude"}, Skipped: []hostv1.CheckSkip{{PrincipalID: "w-other", Reason: orch.CheckSkipUnknownPrincipal}}}}
	client := hostclient.New(transport, "worker-0a1b")
	receipt, err := client.ReportChecks(context.Background(), []orch.PrincipalCheck{{
		PrincipalID: "w-claude", CredentialVersion: "v1", Status: orch.CheckValid, Code: "x", CheckedAt: reset, WindowsTruncated: true,
		Windows: []orch.CheckWindow{{ID: "five_hour", UsedPercent: 100, ResetsAt: &reset, WindowMinutes: &minutes}},
	}})
	if err != nil || transport.path != "/internal/v1/hosts/worker-0a1b/principals:check" || transport.route != "host" {
		t.Fatalf("path=%q route=%q err=%v", transport.path, transport.route, err)
	}
	sent := transport.in.Checks
	if len(sent) != 1 || sent[0].PrincipalID != "w-claude" || sent[0].CredentialVersion != "v1" || sent[0].Status != "valid" || !sent[0].WindowsTruncated ||
		len(sent[0].Windows) != 1 || sent[0].Windows[0].ID != "five_hour" || sent[0].Windows[0].UsedPercent != 100 || !sent[0].Windows[0].ResetsAt.Equal(reset) || *sent[0].Windows[0].WindowMinutes != 300 {
		t.Fatalf("sent: %+v", sent)
	}
	if len(receipt.Accepted) != 1 || receipt.Accepted[0] != "w-claude" || len(receipt.Skipped) != 1 || receipt.Skipped[0].Reason != orch.CheckSkipUnknownPrincipal {
		t.Fatalf("receipt: %+v", receipt)
	}
}

// A failed post is an error that wraps the transport's own.
func TestReportChecksFailureWrapsTheCause(t *testing.T) {
	t.Parallel()
	cause := errors.New("synthetic")
	client := hostclient.New(&recordingTransport{err: cause}, "worker-0a1b")
	if _, err := client.ReportChecks(context.Background(), nil); !errors.Is(err, cause) {
		t.Fatalf("a failed post must wrap the cause: %v", err)
	}
}
