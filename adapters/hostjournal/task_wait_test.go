package hostjournal_test

import (
	"context"
	"errors"
	"testing"

	task "github.com/shanja-glinka/agent-threads/services/main/internal/domain/instrumental"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostjournal"
)

func TestTaskWaitSurvivesRestartWithoutResultOrUnknownDelivery(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	journal, err := hostjournal.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := journal.Begin(ctx, "attempt", 7); err != nil {
		t.Fatal(err)
	}
	if err := journal.Dispatch(ctx, "attempt", 7); err != nil {
		t.Fatal(err)
	}
	stop := task.StopProof{TaskID: "task", AttemptID: "attempt", HostID: "host", Fence: 7, WorkspaceDigest: task.Digest([]byte("actual workspace")), RuntimeDigest: task.Digest([]byte("isolated stopped runtime")), JournalDigest: task.Digest([]byte("durable stop"))}
	wrong := stop
	wrong.Fence = 6
	if err := journal.SealTaskWait(ctx, "attempt", 7, wrong); !errors.Is(err, task.ErrDenied) {
		t.Fatalf("foreign fence wait sealed: %v", err)
	}
	if err := journal.SealTaskWait(ctx, "attempt", 7, stop); err != nil {
		t.Fatal(err)
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	fresh, err := hostjournal.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fresh.Close() }()
	if err := fresh.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	pending, err := fresh.Pending(ctx)
	if err != nil || len(pending) != 0 {
		t.Fatalf("wait became network result or unknown: %+v %v", pending, err)
	}
	if err := fresh.SealTaskWait(ctx, "attempt", 7, stop); err != nil {
		t.Fatal(err)
	}
}
