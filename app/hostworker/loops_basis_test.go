package hostworker

import (
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
)

func TestAStaleBasisWithdrawsTheInputBeforeAnyTurn(t *testing.T) {
	barrier := &fakeBarrier{ttl: 1000, basisRefusal: loopv1.ReasonStaleBasis}
	server := guardedServer{newFakeAgentServer()}
	reports := &loopReports{by: map[string][]loopv1.InputResult{}}
	loops, _ := startProtectedLoops(t, t.TempDir(), barrier, server, reports)
	a := protectedClaim(t, "inbox-basis-stale", 7)
	sendProtectedClaim(t, loops, a, loopv1.CommandInputTools)
	eventually(t, "input withdrawn for a changed basis", func() bool {
		got := reports.last(a.HostCommandID)
		return got.Status == loopv1.StatusUndelivered && got.Reason == loopv1.FallbackBasisChanged
	})
	if turns := server.turnCount(); turns != 0 {
		t.Fatalf("a stale input started %d turns", turns)
	}
	barrier.muWrite.Lock()
	checks := len(barrier.basisChecks)
	barrier.muWrite.Unlock()
	if checks == 0 {
		t.Fatal("the basis was not checked before the input was given")
	}
}

func TestACurrentBasisIsCheckedAndThenSent(t *testing.T) {
	barrier := &fakeBarrier{ttl: 1000}
	server := guardedServer{newFakeAgentServer()}
	reports := &loopReports{by: map[string][]loopv1.InputResult{}}
	loops, _ := startProtectedLoops(t, t.TempDir(), barrier, server, reports)
	a := protectedClaim(t, "inbox-basis-current", 7)
	sendProtectedClaim(t, loops, a, loopv1.CommandInputTools)
	eventually(t, "current input delivered", func() bool { return reports.last(a.HostCommandID).Status == loopv1.StatusDelivered })
	barrier.muWrite.Lock()
	checks := append([]loopv1.WriteRequest(nil), barrier.basisChecks...)
	barrier.muWrite.Unlock()
	if len(checks) == 0 || checks[0].Operation != loopv1.WriteBasisCheck || checks[0].Outcome != "" {
		t.Fatalf("basis checks = %+v", checks)
	}
	if turns := server.turnCount(); turns != 1 {
		t.Fatalf("current input started %d turns", turns)
	}
}

func TestAFailedBasisCheckKeepsTheInputQueuedUntilItIsConfirmed(t *testing.T) {
	barrier := &fakeBarrier{ttl: 1000, basisFailures: 2}
	server := guardedServer{newFakeAgentServer()}
	reports := &loopReports{by: map[string][]loopv1.InputResult{}}
	loops, _ := startProtectedLoops(t, t.TempDir(), barrier, server, reports)
	a := protectedClaim(t, "inbox-basis-retry", 7)
	sendProtectedClaim(t, loops, a, loopv1.CommandInputTools)
	eventually(t, "input delivered after the basis check was retried", func() bool {
		return reports.last(a.HostCommandID).Status == loopv1.StatusDelivered
	})
	barrier.muWrite.Lock()
	checks := len(barrier.basisChecks)
	barrier.muWrite.Unlock()
	if checks < 3 {
		t.Fatalf("lost basis checks were not retried: %d checks", checks)
	}
	if turns := server.turnCount(); turns != 1 {
		t.Fatalf("retried input started %d turns", turns)
	}
}
