package workruntime

import (
	"context"
	"errors"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestWaitingReasonNamesAnUnavailableProvider (IMPL-067 F-023): the reason Core gives an attempt it holds because the
// computer cannot run its provider is read from a pending report and from the error of the bridge, as a missing
// capability is; any other text gives no reason.
func TestWaitingReasonNamesAnUnavailableProvider(t *testing.T) {
	t.Parallel()
	if got := waitingReason("provider_unavailable:claude", nil); got != "provider_unavailable:claude" {
		t.Fatalf("from the report: %q", got)
	}
	if got := waitingReason("", errors.New("not accepted (provider_unavailable:codex)")); got != "provider_unavailable:codex" {
		t.Fatalf("from the error: %q", got)
	}
	if got := waitingReason("capability_missing:workspace.write", nil); got != "capability_missing:workspace.write" {
		t.Fatalf("the capability reason changed: %q", got)
	}
	if got := waitingReason("provider_unavailable", errors.New("not accepted")); got != "" {
		t.Fatalf("a reason without its executor: %q", got)
	}
}

// TestHeldForItsProviderIsRecordedInTheWork (F-023): an attempt Core holds for its provider keeps the item running with the
// reason as its wait detail, so the owner reads which provider the task waits for, and the hold is released when the
// executor accepts the request.
func TestHeldForItsProviderIsRecordedInTheWork(t *testing.T) {
	const reason = "provider_unavailable:claude"
	r := newRig()
	r.registerRoles(t)
	r.send(t, "c1", "item-1", "dev", "build")
	r.schedule(t)
	exec := r.execOf(t, "item-1")
	r.exec.startStatus, r.exec.reason = workstate.ExecutionPending, reason
	if res, err := r.deliver.Execute(context.Background()); err != nil || len(res.Failed) != 1 {
		t.Fatalf("held pass: %+v %v", res.Failed, err)
	}
	if got := r.item(t, "item-1"); got.State != work.ItemRunning || got.WaitReason != "" || got.WaitDetail != reason {
		t.Fatalf("item after the hold = %+v, want running with %q", got, reason)
	}
	r.exec.startStatus, r.exec.reason = "", ""
	delete(r.exec.known, exec)
	if res, err := r.deliver.Execute(context.Background()); err != nil || len(res.Failed) != 0 {
		t.Fatalf("accepted pass: %+v %v", res.Failed, err)
	}
	if got := r.item(t, "item-1").WaitDetail; got != "" {
		t.Fatalf("the hold stayed after the executor accepted the request: %q", got)
	}
}
