package worksqlite_test

import (
	"slices"
	"testing"
)

// TestAssistantStartListsSeparatePendingAndActiveAttempts checks the two lists that the dispatcher reads: a reserved Start
// is pending until the Host accepts it and active after, and the limit keeps the oldest ones.
func TestAssistantStartListsSeparatePendingAndActiveAttempts(t *testing.T) {
	f := openAssistantFixture(t)
	first := f.reserve(t, f.accept(t, 1))
	second := f.reserve(t, f.accept(t, 2))
	ctx := t.Context()
	if pending, err := f.store.PendingAssistantStarts(ctx, 10); err != nil || !slices.Equal(pending, []string{first.ExecutionRequestID, second.ExecutionRequestID}) {
		t.Fatalf("pending after reserve: %v, %v", pending, err)
	}
	if active, err := f.store.ActiveAssistantStarts(ctx, 10); err != nil || len(active) != 0 {
		t.Fatalf("active before the Host accepts: %v, %v", active, err)
	}
	if one, err := f.store.PendingAssistantStarts(ctx, 1); err != nil || !slices.Equal(one, []string{first.ExecutionRequestID}) {
		t.Fatalf("pending with limit 1: %v, %v", one, err)
	}
	f.observeRunning(t, first)
	if pending, err := f.store.PendingAssistantStarts(ctx, 10); err != nil || !slices.Equal(pending, []string{second.ExecutionRequestID}) {
		t.Fatalf("pending after the first Start is accepted: %v, %v", pending, err)
	}
	if active, err := f.store.ActiveAssistantStarts(ctx, 10); err != nil || !slices.Equal(active, []string{first.ExecutionRequestID}) {
		t.Fatalf("active after the first Start is accepted: %v, %v", active, err)
	}
	if _, err := f.store.ActiveAssistantStarts(ctx, 0); err == nil {
		t.Fatal("a limit below one must be refused")
	}
}
