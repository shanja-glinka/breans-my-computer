package main

import (
	"context"
	"strings"
	"testing"
)

func TestCLIExplicitPolicyRegistration(t *testing.T) {
	rig := startCore(t, staticAssembly{})
	code, out, errout := runCLI(t, "register", "--assembly", "asm-1", "--work", "w1", "--owner", "owner", "--command-id", "first")
	if code != 0 {
		t.Fatalf("initial register: %s %s", out, errout)
	}
	// Delivery belongs to Core; this test starts from a confirmed existing local Work.
	pending, err := rig.store.Pending(context.Background(), 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range pending {
		if err := rig.store.Ack(context.Background(), p.ID); err != nil {
			t.Fatal(err)
		}
	}
	if err := rig.store.SetCoop(context.Background(), "w1"); err != nil {
		t.Fatal(err)
	}
	args := []string{"register", "--work", "w1", "--owner", "owner", "--config-revision", "policy-120", "--expect-revision", "asm-1", "--expect-policy-digest", "sha256:" + strings.Repeat("a", 64), "--cooperator-turns-per-hour", "120", "--command-id", "raise"}
	code, out, errout = runCLI(t, args...)
	if code != 0 || answerOf(t, out).Receipt == nil {
		t.Fatalf("policy command: code=%d %s %s", code, out, errout)
	}
	change, found, err := rig.store.PolicyRegistration(context.Background(), "w1", "policy-120")
	if err != nil || !found || change.Change.CooperatorTurnsPerHour != 120 || change.Change.PreviousRevision != "asm-1" {
		t.Fatalf("request: %+v %v %v", change, found, err)
	}
	code, out, errout = runCLI(t, args...)
	if code != 0 || !answerOf(t, out).Receipt.Replayed {
		t.Fatalf("policy command replay: %s %s", out, errout)
	}
}
