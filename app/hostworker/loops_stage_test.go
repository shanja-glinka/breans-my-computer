package hostworker

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
)

// newStagedLoopFixture is newLoopFixture with the stage observer set before the loops start.
func newStagedLoopFixture(t *testing.T, stage func(context.Context, TurnStage)) *loopFixture {
	t.Helper()
	f := &loopFixture{launcher: &fakeServerLauncher{}, link: &fakeBarrier{ttl: 1000}, reports: &loopReports{by: map[string][]loopv1.InputResult{}}, root: t.TempDir()}
	f.loops = NewAssistantLoops(AssistantLoopsConfig{
		Launcher: f.launcher, Link: f.link, Report: f.reports.report, Root: f.root,
		Server: func(context.Context, string) (ports.AgentServerSpec, func() error, error) {
			return ports.AgentServerSpec{Bin: "/bin/codex"}, nil, nil
		},
		WriteFence: func(string) bool { return true }, Log: slog.New(slog.DiscardHandler),
	}).WithStage(stage)
	ctx, cancel := context.WithCancel(context.Background())
	f.cancel = cancel
	if err := f.loops.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); _ = f.loops.Close() })
	return f
}

// TestLoopTurnReportsItsStartedAndFirstOutputStages: the input that starts a turn reports started when the turn starts, and
// first_output at the first message of the agent, once, with the input as its task.
func TestLoopTurnReportsItsStartedAndFirstOutputStages(t *testing.T) {
	var mu sync.Mutex
	var got []string
	var traces []string
	f := newStagedLoopFixture(t, func(_ context.Context, s TurnStage) {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, s.Surface+"/"+s.Stage+"/"+s.TaskID)
		traces = append(traces, s.Traceparent)
		if s.Stage == "first_output" && (len(s.Attrs) != 1 || s.Attrs[0].Key != "start_to_first_output_ms" || s.Attrs[0].Value.Int64() < 0) {
			t.Errorf("missing first output timing: %v", s)
		}
	})
	args := loopArgs("s1", "c1", 1, "d1")
	f.send(t, args)
	eventually(t, "delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	srv := f.launcher.last()
	srv.finish("thread-1", "first answer")
	eventually(t, "done", func() bool { return f.status("c1") == loopv1.StatusDone })
	eventually(t, "both stage records", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(got) == 2
	})
	mu.Lock()
	defer mu.Unlock()
	want := []string{"loop/started/c1", "loop/first_output/c1"}
	if !slices.Equal(traces, []string{args.Trace, args.Trace}) || args.Trace == "" {
		t.Fatalf("stage traces %q, want %q twice", traces, args.Trace)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("stages %q, want %q", got, want)
	}
}

func TestLoopStartRecordsSetupCostsForNewAndReusedThreads(t *testing.T) {
	stages := make(chan TurnStage, 2)
	f := newStagedLoopFixture(t, func(_ context.Context, stage TurnStage) {
		if stage.Stage == "started" {
			stages <- stage
		}
	})
	for i, id := range []string{"c1", "c2"} {
		f.send(t, loopArgs("s1", id, int64(i+1), "d1"))
		eventually(t, "delivered", func() bool { return f.status(id) == loopv1.StatusDelivered })
		eventually(t, "start metrics", func() bool { return len(stages) > 0 })
		stage := <-stages
		fields := make(map[string]slog.Value)
		for _, attr := range stage.Attrs {
			fields[attr.Key] = attr.Value
		}
		if stage.TaskID != id || fields["new_thread"].Kind() != slog.KindBool || fields["new_thread"].Bool() != (i == 0) {
			t.Fatalf("unexpected thread start for %s: %v", id, stage)
		}
		if v := fields["server_reused"]; v.Kind() != slog.KindBool || v.Bool() != (i == 1) {
			t.Fatalf("server reuse for %s: %v", id, fields)
		}
		for _, key := range []string{"login_select_ms", "server_spec_ms", "server_launch_ms", "thread_dir_ms", "thread_open_ms", "host_wait_ms", "server_setup_ms", "basis_check_ms", "thread_setup_ms", "turn_start_ms"} {
			if v := fields[key]; v.Kind() != slog.KindInt64 || v.Int64() < 0 {
				t.Fatalf("invalid start duration %q: %v", key, v)
			}
		}
		f.launcher.last().finish("thread-1", "answer")
		eventually(t, "done", func() bool { return f.status(id) == loopv1.StatusDone })
	}
}

func TestLoopFinishesTurnWithBlockedStageObserver(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	f := newStagedLoopFixture(t, func(_ context.Context, s TurnStage) {
		if s.Stage == "first_output" {
			close(entered)
			<-release
		}
	})
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	eventually(t, "delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	f.launcher.last().finish("thread-1", "first answer")
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("no first output stage")
	}
	read := make(chan string, 1)
	go func() {
		f.loops.mu.Lock()
		session := f.loops.sessions["s1"]
		f.loops.mu.Unlock()
		if session == nil {
			read <- "missing session"
			return
		}
		session.mu.Lock()
		defer session.mu.Unlock()
		if in := session.st.Inputs["c1"]; in != nil {
			read <- in.Status
			return
		}
		// prune drops a reported terminal input once the turn is over, so an absent input is not a failure: the report below checks it.
		read <- ""
	}()
	select {
	case status := <-read:
		if status != "" && status != loopv1.StatusDelivered && status != loopv1.StatusDone {
			t.Fatalf("status while the observer is blocked: %q", status)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the stage observer held the session lock")
	}
	eventually(t, "turn done while its stage observer is blocked", func() bool {
		return f.status("c1") == loopv1.StatusDone
	})
}
