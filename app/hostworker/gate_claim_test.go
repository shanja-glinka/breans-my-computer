package hostworker_test

import (
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

func TestGateClaimIsExclusiveAndGivenBack(t *testing.T) {
	gate := hostworker.NewGate()
	if !gate.Claim() {
		t.Fatal("a free gate refused the claim")
	}
	if gate.Claim() {
		t.Fatal("two paths hold the claim of one gate")
	}
	gate.Unclaim()
	if !gate.Claim() {
		t.Fatal("the claim was not given back")
	}
	var nilGate *hostworker.Gate
	if !nilGate.Claim() {
		t.Fatal("a nil gate refused the claim")
	}
}

func TestSealedGateStaysClosedAndRefusesClaims(t *testing.T) {
	gate := hostworker.NewGate()
	if !gate.Claim() {
		t.Fatal("claim refused")
	}
	if err := gate.Drain(t.Context(), time.Second); err != nil {
		t.Fatal(err)
	}
	gate.Seal()
	// Another path abandoning its own attempt reopens and gives back whatever it likes: the exit has been decided.
	gate.Open()
	gate.Unclaim()
	if !gate.Closed() {
		t.Fatal("a sealed gate was opened")
	}
	if gate.Claim() {
		t.Fatal("a sealed gate granted a claim")
	}
	if _, err := gate.Enter("turn"); err == nil {
		t.Fatal("a sealed gate admitted a turn")
	}
}

// A release request that was superseded is abandoned by the safe moment; when the watch of the providers drained the gate
// meanwhile, that abandonment must not reopen it (IMPL-077 G40, review r3).
func TestSafeMomentDoesNotReopenAGateTheProviderWatchDrained(t *testing.T) {
	layout := safeLayout(t)
	gate := hostworker.NewGate()
	if !gate.Claim() {
		t.Fatal("claim refused")
	}
	if err := gate.Drain(t.Context(), time.Second); err != nil {
		t.Fatal(err)
	}
	switched := false
	sm := hostworker.SafeMoment{Layout: layout, Gate: gate, Finish: func(int) { switched = true }}
	if sm.Check(t.Context()) || switched {
		t.Fatal("the safe moment switched while the watch of the providers held the gate")
	}
	if !gate.Closed() {
		t.Fatal("the safe moment reopened a gate the watch had drained")
	}
}

func TestSafeMomentSealsTheGateWhenItSwitches(t *testing.T) {
	layout := safeLayout(t)
	gate := hostworker.NewGate()
	var code int
	sm := hostworker.SafeMoment{Layout: layout, Gate: gate, Finish: func(c int) { code = c }}
	if !sm.Check(t.Context()) || code != hostworker.ExitRestart {
		t.Fatalf("the safe moment did not switch: code %d", code)
	}
	gate.Open()
	if !gate.Closed() {
		t.Fatal("the gate reopened after the switch was decided")
	}
}
