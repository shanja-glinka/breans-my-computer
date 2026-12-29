package demand

import (
	"errors"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/ownerdesk"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/wordstat"
)

func TestDemandWorkReadReachesTheExecutor(t *testing.T) {
	dir := t.TempDir()
	if NoteWorkRead(t.Context(), dir, "") == nil {
		t.Fatal("missing execution accepted")
	}
	if err := NoteWorkRead(t.Context(), dir, "attempt"); err != nil {
		t.Fatal(err)
	}
	desk, err := ownerdesk.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := desk.TakeDemand(t.Context(), wordstat.WorkRequest("attempt")); !errors.Is(err, ownerdesk.ErrPrivateRead) {
		t.Fatal("Work file did not block Wordstat", err)
	}
	if err := desk.TakeDemand(t.Context(), "attempt"); err != nil {
		t.Fatal("unrelated personal request blocked", err)
	}
}
