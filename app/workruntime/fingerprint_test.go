package workruntime

import (
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// mustFingerprint returns the fingerprint of payload and fails the test on error.
func mustFingerprint(t *testing.T, op string, payload any) string {
	t.Helper()
	fp, err := fingerprint(op, payload)
	if err != nil {
		t.Fatalf("fingerprint %s: %v", op, err)
	}
	return fp
}

// TestFingerprintIgnoresCommandRefAndTracksPayload checks that the fingerprint is stable, that
// it leaves out the command reference, and that it changes with the payload and the operation.
func TestFingerprintIgnoresCommandRefAndTracksPayload(t *testing.T) {
	base := work.AssignInput{CommandRef: "c-1", ItemID: "item-1", AssigneeID: "alice", ExpectedRevision: 2}
	other := base
	other.CommandRef = "c-2"
	changed := base
	changed.AssigneeID = "bob"

	want := mustFingerprint(t, "Assign", base)
	if got := mustFingerprint(t, "Assign", base); got != want {
		t.Fatal("fingerprint is not stable across calls")
	}
	if got := mustFingerprint(t, "Assign", other); got != want {
		t.Fatal("the command reference changed the fingerprint")
	}
	if got := mustFingerprint(t, "Assign", changed); got == want {
		t.Fatal("another assignee has the same fingerprint")
	}
	if got := mustFingerprint(t, "Ask", base); got == want {
		t.Fatal("the operation name is not part of the fingerprint")
	}
}
