package hostworker

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

// TestSafeMessageNamesAnInterruptedRun: a run ended by a worker restart reaches the receipt as
// "interrupted", not as the type of a nil wrapped error (IMPL-060: the receipt read "<nil>").
func TestSafeMessageNamesAnInterruptedRun(t *testing.T) {
	t.Parallel()
	interrupted := errors.Join(nil, fmt.Errorf("process codex: %w", context.Canceled))
	if got := safeMessage(interrupted); got != "interrupted" {
		t.Fatalf("interrupted run: %q", got)
	}
	if got := safeMessage(errors.Join(errors.New("plain"))); got == "<nil>" {
		t.Fatalf("a joined error without a class still names a type, got %q", got)
	}
}
