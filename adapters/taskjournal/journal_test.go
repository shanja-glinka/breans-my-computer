package taskjournal_test

import (
	"context"
	"errors"
	"os"
	"testing"

	task "github.com/shanja-glinka/agent-threads/services/main/internal/domain/instrumental"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/instrumental"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/taskjournal"
)

func TestRuntimeStopRestartsVerifyFenceAndRejectTamperedDurableBytes(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	journal, err := taskjournal.New(root)
	if err != nil {
		t.Fatal(err)
	}
	accepted := task.Task{ID: "task", RootID: "task", Version: 1, ConnectionID: "connection", CLIGrantID: "grant", BaselineRevision: "base", Intent: "checkpoint", Scope: task.Scope{OwnerID: "owner", ProjectID: "project", Paths: []string{"src"}, Tools: []string{"fixture"}}, Bounds: task.Bounds{MaxFiles: 8, MaxWorkspaceBytes: 1024, MaxOutputBytes: 1024, TimeoutMS: 10000, MaxRSSMB: 64, MaxProcesses: 8}}
	snapshot := task.Snapshot{TaskID: accepted.ID, OwnerID: accepted.Scope.OwnerID, ProjectID: accepted.Scope.ProjectID, BaselineRevision: "base", Files: []task.File{{Path: "src/artifact", Data: []byte("real bytes"), Digest: task.Digest([]byte("real bytes"))}}}
	if err := snapshot.Seal(); err != nil {
		t.Fatal(err)
	}
	accepted.Workspace = snapshot
	proof := ports.Proof{AttemptID: "attempt", HostID: "host", Fence: 7}
	result := ports.Result{Output: []byte(`{}`), Stopped: true, RuntimeDigest: task.Digest([]byte("fixture stopped runtime"))}
	stop, err := journal.RecordStop(ctx, proof, accepted, snapshot, result)
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := taskjournal.New(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := fresh.Verify(ctx, stop); err != nil {
		t.Fatal(err)
	}
	wrong := stop
	wrong.Fence++
	if err := fresh.Verify(ctx, wrong); !errors.Is(err, task.ErrIntegrity) {
		t.Fatalf("foreign fence reused stop: %v", err)
	}
	result.Stopped = false
	if _, err := fresh.RecordStop(ctx, proof, accepted, snapshot, result); !errors.Is(err, task.ErrIntegrity) {
		t.Fatalf("unknown runtime recorded as stopped: %v", err)
	}
	if err := root.WriteFile(task.Digest([]byte("attempt"))+".json", []byte(`{"tampered":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := fresh.Verify(ctx, stop); !errors.Is(err, task.ErrIntegrity) {
		t.Fatalf("tampered stop accepted: %v", err)
	}
}
