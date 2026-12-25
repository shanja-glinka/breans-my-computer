package worksqlite

import (
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestRefusalCodeIsAChangeAndIsProjected: a new refusal code is a change of the attempt that the store writes, and the
// payload of the attempt carries it to Core; an attempt without one encodes as before, without the member.
func TestRefusalCodeIsAChangeAndIsProjected(t *testing.T) {
	a := work.Attempt{ID: "a", FailureReason: work.ReasonInvalidActionOutput}
	b := a
	b.RefusalCode = work.CodeResultNotShown
	if attemptScalarsEqual(a, b) {
		t.Fatal("a refusal code is a change of the attempt")
	}
	if p := attemptOf(b); p.RefusalCode != work.CodeResultNotShown || p.FailureReason != work.ReasonInvalidActionOutput {
		t.Fatalf("payload = %+v", p)
	}
	if p := attemptOf(a); p.RefusalCode != "" {
		t.Fatalf("payload of an attempt without a refusal = %+v", p)
	}
}
