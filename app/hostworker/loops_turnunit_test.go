package hostworker

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	loopv1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
)

// writeRestartedState writes the session state a host leaves when it stops in the middle of a turn: the turn is open, and its
// first input was delivered to it.
func writeRestartedState(t *testing.T, root string) {
	t.Helper()
	dir := filepath.Join(root, "loop-state")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	st := loopState{
		Key: "s1", ConversationID: "conv-s1", AgentID: "agent", Principal: "p", ThreadID: "thread-1", Executor: "codex", Opened: true,
		ActiveTurn: "turn-9", TurnStarted: time.Now(), TurnInputs: []string{"c1"}, TurnKind: loopv1.KindMessage,
		Inputs: map[string]*loopInput{"c1": {Args: loopArgs("s1", "c1", 1, "d1"), Given: true, Status: loopv1.StatusDelivered, TurnID: "turn-9", First: "c1"}},
		Done:   map[string]time.Time{},
	}
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "s1.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// readRestartedState reads the persisted state of session s1 under root.
func readRestartedState(t *testing.T, root string) loopState {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(root, "loop-state", "s1.json"))
	if err != nil {
		t.Fatal(err)
	}
	var st loopState
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatal(err)
	}
	return st
}

// IMPL-084 C1: a restart that found a turn open starts no new turn until a listing after the restart shows no live turn unit; a failed
// listing proves nothing.
func TestRestartedTurnWaitsForAZeroListingBeforeANewTurn(t *testing.T) {
	root := t.TempDir()
	writeRestartedState(t, root)
	var live atomic.Int32
	var listed atomic.Bool
	live.Store(1)
	listed.Store(true)
	f := newLoopFixtureWith(t, root, 0, nil, func(c *AssistantLoopsConfig) {
		c.TurnUnits = func() ([]string, bool) {
			if live.Load() == 0 {
				return nil, listed.Load()
			}
			return []string{"threads-turn-1"}, listed.Load()
		}
	})
	f.send(t, loopArgs("s1", "c2", 2, "d1"))
	time.Sleep(400 * time.Millisecond)
	if f.status("c2") == loopv1.StatusDelivered {
		t.Fatal("a new turn started while the turn of the restarted process may still run")
	}
	live.Store(0)
	listed.Store(false)
	time.Sleep(300 * time.Millisecond)
	if f.status("c2") == loopv1.StatusDelivered {
		t.Fatal("a failed listing ended the restarted turn")
	}
	live.Store(1)
	listed.Store(true)
	time.Sleep(300 * time.Millisecond)
	if f.status("c2") == loopv1.StatusDelivered {
		t.Fatal("a listing that still shows a unit ended the restarted turn")
	}
	live.Store(0)
	eventually(t, "the next input delivered after the zero listing", func() bool { return f.status("c2") == loopv1.StatusDelivered })
	if st := readRestartedState(t, root); st.RecoveredLive {
		t.Fatalf("the proof was not persisted: %+v", st)
	}
}

// IMPL-084 C1: the wait is persisted at the restart, so a session that is stopped again still waits; a host without the launcher has
// no unit to wait for and settles the turn as before.
func TestRestartedTurnWaitIsPersistedAndSkippedWithoutTheLauncher(t *testing.T) {
	root := t.TempDir()
	writeRestartedState(t, root)
	newLoopFixtureWith(t, root, 0, nil, func(c *AssistantLoopsConfig) {
		c.TurnUnits = func() ([]string, bool) { return []string{"threads-turn-1"}, true }
	})
	if st := readRestartedState(t, root); !st.RecoveredLive || st.ActiveTurn != "turn-9" {
		t.Fatalf("the open turn was not kept across the restart: %+v", st)
	}
	other := t.TempDir()
	writeRestartedState(t, other)
	newLoopFixture(t, other, 0, nil)
	if st := readRestartedState(t, other); st.RecoveredLive || st.ActiveTurn != "" {
		t.Fatalf("a host without the launcher kept the turn open: %+v", st)
	}
}
