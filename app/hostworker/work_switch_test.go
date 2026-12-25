package hostworker_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

func workEnable(generation int64) ports.HostCommand {
	args, _ := json.Marshal(ports.WorkEnableArgs{HostGeneration: generation})
	return ports.HostCommand{Kind: ports.CommandWorkEnable, Args: args}
}

// TestWorkSwitchRecordsAnswersAndThenStartsAgain (IMPL-119): the choice is written before the answer and the answer goes before the restart, which
// waits for the turn that runs.
func TestWorkSwitchRecordsAnswersAndThenStartsAgain(t *testing.T) {
	t.Parallel()
	gate := hostworker.NewGate()
	turn, err := gate.Enter("turn")
	if err != nil {
		t.Fatal(err)
	}
	var written, answered atomic.Bool
	finished := make(chan int, 1)
	s := hostworker.NewWorkSwitch(hostworker.WorkSwitchConfig{
		Generation: func() int64 { return 7 }, Retry: time.Millisecond,
		Choice: neverChosen,
		TurnOn: func(context.Context) error { written.Store(true); return nil },
		Restart: func(ctx context.Context, since time.Time) (bool, error) {
			if !answered.Load() {
				t.Error("the restart came before the answer")
			}
			return hostworker.ScopeWatch{Gate: gate, Finish: func(code int) { finished <- code }}.RestartWhenSafe(ctx, since)
		},
	})
	go s.Run(t.Context())
	hostworker.CommandRouter{Work: s}.Handle(t.Context(), workEnable(7), func(u ports.HostCommandUpdate) {
		if u.State == ports.CommandRunning {
			return // the program says it took the command before it writes
		}
		if !written.Load() || !s.Pending() || u.State != ports.CommandCompleted {
			t.Errorf("answer %+v, written %v, pending %v", u, written.Load(), s.Pending())
		}
		answered.Store(true)
	})
	select {
	case <-finished:
		t.Fatal("the restart interrupted a turn")
	case <-time.After(50 * time.Millisecond):
	}
	turn.Leave()
	select {
	case code := <-finished:
		if code != hostworker.ExitRestart {
			t.Fatalf("exit %d", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no restart after the turn")
	}
}

// TestWorkSwitchRefusesAndDoesNotRestart: another registration, malformed arguments and a failed write are failures with a reason and change
// nothing; a computer that runs with Work on answers at once and is not started again.
func TestWorkSwitchRefusesAndDoesNotRestart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, state, reason string
		running             bool
		cmd                 ports.HostCommand
		writeErr            error
		writes              int
	}{
		{"another registration", ports.CommandFailed, "stale_generation", false, workEnable(6), nil, 0},
		{"no arguments", ports.CommandFailed, "bad_args", false, ports.HostCommand{Kind: ports.CommandWorkEnable, Args: []byte("{}")}, nil, 0},
		{"a field more", ports.CommandFailed, "bad_args", false, ports.HostCommand{Kind: ports.CommandWorkEnable, Args: []byte(`{"hostGeneration":7,"ageMs":0,"path":"/tmp/x"}`)}, nil, 0},
		{"a failed write", ports.CommandFailed, "write_failed", false, workEnable(7), errors.New("read-only"), 1},
		{"already on", ports.CommandCompleted, "", true, workEnable(7), nil, 1},
	} {
		writes := 0
		s := hostworker.NewWorkSwitch(hostworker.WorkSwitchConfig{
			Running: tc.running, Generation: func() int64 { return 7 }, Choice: neverChosen, TurnOn: func(context.Context) error { writes++; return tc.writeErr },
			Restart: func(context.Context, time.Time) (bool, error) { t.Errorf("%s: restarted", tc.name); return true, nil },
		})
		var got ports.HostCommandUpdate
		s.Handle(t.Context(), tc.cmd, func(u ports.HostCommandUpdate) { got = u })
		if got.State != tc.state || got.Reason != tc.reason || writes != tc.writes || s.Pending() {
			t.Errorf("%s: %+v, %d writes, pending %v", tc.name, got, writes, s.Pending())
		}
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
		s.Run(ctx)
		cancel()
	}
}

func neverChosen() (bool, time.Time, error) { return false, time.Time{}, nil }

// TestWorkSwitchKeepsALaterChoiceMadeOnTheComputer (IMPL-119): the age of the press, not a clock of the server, tells whether «off» was
// chosen on the computer after it; an earlier «off» yields to the press, and a choice already on is not written again.
func TestWorkSwitchKeepsALaterChoiceMadeOnTheComputer(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	args, _ := json.Marshal(ports.WorkEnableArgs{HostGeneration: 7, AgeMs: time.Minute.Milliseconds()})
	for _, tc := range []struct {
		name          string
		on            bool
		changed       time.Time
		state, reason string
		writes        int
	}{
		{"turned off after the press", false, now.Add(-30 * time.Second), ports.CommandFailed, "turned_off", 0},
		{"turned off before the press", false, now.Add(-2 * time.Minute), ports.CommandCompleted, "", 1},
		{"on already", true, now.Add(-30 * time.Second), ports.CommandCompleted, "", 0},
	} {
		writes := 0
		s := hostworker.NewWorkSwitch(hostworker.WorkSwitchConfig{
			Running: true, Generation: func() int64 { return 7 }, Now: func() time.Time { return now },
			Choice: func() (bool, time.Time, error) { return tc.on, tc.changed, nil },
			TurnOn: func(context.Context) error { writes++; return nil },
		})
		var got []ports.HostCommandUpdate
		s.Handle(t.Context(), ports.HostCommand{Kind: ports.CommandWorkEnable, Args: args}, func(u ports.HostCommandUpdate) { got = append(got, u) })
		if len(got) != 2 || got[0].State != ports.CommandRunning || got[1].State != tc.state || got[1].Reason != tc.reason || writes != tc.writes {
			t.Errorf("%s: %+v, %d writes", tc.name, got, writes)
		}
	}
}
