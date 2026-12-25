package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/clock"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/workapi"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

func TestTimerCLIUsesUnixSocketAndNoneKeepsTimerUndispatched(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	dir, err := os.MkdirTemp("/tmp", "wct-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("remove test data: %v", err)
		}
	})
	t.Setenv("WORKCORE_DATA_DIR", dir)
	cfg, err := config.LoadWorkCore()
	if err != nil {
		t.Fatal(err)
	}
	store, err := worksqlite.Open(ctx, dir, clock.NewSystem())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})
	const workID = "timer-cli-work"
	registerTimerCLIWork(t, store, workID, "timer-cli-owner")
	server, err := workapi.Listen(ctx, cfg.SocketPath(), socketDeps(store, nil, nil, cfg, workruntime.NewNotes()), cfg.RequestTimeout)
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() {
		served <- serveAll(ctx, server, store, nil, nil, nil, cfg, nil, nil, nil, nil, slog.New(slog.DiscardHandler))
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-served; err != nil {
			t.Errorf("none-mode workcore: %v", err)
		}
	})

	due := time.Now().Add(100 * time.Millisecond).UTC().Format(time.RFC3339Nano)
	call := func(args ...string) (int, string, string) {
		t.Helper()
		var stdout, stderr strings.Builder
		code := run(ctx, append([]string{"timer"}, args...), &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}
	code, first, _ := call("schedule", "--work", workID, "--event-id", "reminder-1", "--at", due, "--text", "remind me to review this work")
	if code != exitOK {
		t.Fatalf("schedule returned %d: %s", code, first)
	}
	code, replay, _ := call("schedule", "--work", workID, "--event-id", "reminder-1", "--at", due, "--text", "remind me to review this work")
	if code != exitOK || !strings.Contains(replay, `"event_id": "reminder-1"`) {
		t.Fatalf("exact schedule replay returned %d: %s", code, replay)
	}
	if code, conflict, _ := call("schedule", "--work", workID, "--event-id", "reminder-1", "--at", due, "--text", "different text"); code != exitRefused || !strings.Contains(conflict, workv1.CodeFingerprintMismatch) {
		t.Fatalf("same id with another payload returned %d: %s", code, conflict)
	}

	time.Sleep(150 * time.Millisecond)
	code, inspected, _ := call("inspect", "--work", workID, "--event-id", "reminder-1")
	if code != exitOK || !strings.Contains(inspected, `"status": "pending"`) {
		t.Fatalf("none mode dispatched a timer: code %d, response %s", code, inspected)
	}
	state, err := store.Load(ctx, workID)
	if err != nil || len(state.Items) != 0 || len(state.Messages) != 0 {
		t.Fatalf("none mode wrote a duty event: state has %d items and %d messages, err %v", len(state.Items), len(state.Messages), err)
	}
	code, listed, _ := call("list", "--work", workID)
	if code != exitOK || strings.Count(listed, `"event_id"`) != 1 {
		t.Fatalf("list returned %d: %s", code, listed)
	}
	code, cancelled, _ := call("cancel", "--work", workID, "--event-id", "reminder-1")
	if code != exitOK || !strings.Contains(cancelled, `"status": "cancelled"`) {
		t.Fatalf("cancel returned %d: %s", code, cancelled)
	}
	code, inspected, _ = call("inspect", "--work", workID, "--event-id", "reminder-1")
	if code != exitOK || !strings.Contains(inspected, `"status": "cancelled"`) {
		t.Fatalf("inspect after cancel returned %d: %s", code, inspected)
	}
	var response workv1.Response
	if err := json.Unmarshal([]byte(inspected), &response); err != nil || response.Timer == nil || response.Timer.EventID != "reminder-1" {
		t.Fatalf("inspect response does not fit workv1: %+v, %v", response, err)
	}
}

func registerTimerCLIWork(t *testing.T, store *worksqlite.Store, id, owner string) {
	t.Helper()
	w := work.Work{
		ID: id, OwnerID: owner, RepresentativeID: "coordinator", ConfigRevision: "timer-test-v1",
		Participants: []work.Participant{{ID: "coordinator", AgentID: "timer-test-agent", Roles: []string{"coordinator"}, DefaultRole: "coordinator"}},
		Roles:        []work.RoleSpec{{Key: "coordinator", Duty: true}},
		Limits:       work.Limits{MaxParallelPerParticipant: 1, MaxAttempts: 1},
	}
	if _, err := workruntime.NewRegisterWork(store).Execute(context.Background(), workruntime.RegisterWorkRequest{
		CommandID: "register-" + id, Origin: threadcore.OriginSystem, Work: w,
	}); err != nil {
		t.Fatalf("register timer work: %v", err)
	}
}
