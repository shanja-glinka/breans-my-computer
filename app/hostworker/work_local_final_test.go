package hostworker

import (
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

func testFinalKey(execution, call string) workleasev1.ActionKey {
	return workleasev1.ActionKey{WorkID: "work-1", ExecutionRequestID: execution, NativeTurnID: "native-1", CallID: call}
}

func TestLocalFinalsKeepOneActionPerAttempt(t *testing.T) {
	f := NewLocalFinals()
	digest := workleasev1.Digest([]byte("render"))
	if got, d := f.Final("exec-1")(); got != nil || d != "" {
		t.Fatalf("a final is read before any is recorded: %+v %q", got, d)
	}
	key := testFinalKey("exec-1", "call-1")
	if err := f.Record("exec-1", key, digest); err != nil {
		t.Fatal(err)
	}
	if err := f.Record("exec-1", key, digest); err != nil {
		t.Fatalf("the same final was refused on repeat: %v", err)
	}
	if err := f.Record("exec-1", testFinalKey("exec-1", "call-2"), digest); err == nil {
		t.Fatal("a second semantic step of one attempt was accepted")
	}
	if err := f.Record("exec-1", key, workleasev1.Digest([]byte("other"))); err == nil {
		t.Fatal("a changed digest of the recorded final was accepted")
	}
	got, d := f.Final("exec-1")()
	if got == nil || *got != key || d != digest {
		t.Fatalf("recorded final read back wrongly: %+v %q", got, d)
	}
	if other, _ := f.Final("exec-2")(); other != nil {
		t.Fatal("a final of one attempt leaked to another")
	}
}

func TestLocalFinalsRefuseAnotherAttemptsKey(t *testing.T) {
	f := NewLocalFinals()
	if err := f.Record("exec-1", testFinalKey("exec-2", "call-1"), workleasev1.Digest([]byte("render"))); err == nil {
		t.Fatal("a final whose action names another attempt was recorded")
	}
	if err := f.Record("exec-1", testFinalKey("exec-1", "call-1"), "not-a-digest"); err == nil {
		t.Fatal("a final without a valid digest was recorded")
	}
}
