package hostworker

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
)

type eventWorkExec struct {
	*fakeWorkExec
	refused bool
}

func (e eventWorkExec) Run(_ context.Context, turn ports.Turn, events chan<- ports.TurnEvent) (ports.TurnResult, error) {
	if e.refused {
		return ports.TurnResult{}, ports.ErrNotStarted
	}
	if turn.Lifecycle != nil {
		turn.Lifecycle.Started()
		turn.Lifecycle.FirstOutput()
		turn.Lifecycle.FirstOutput()
	}
	events <- ports.TurnEvent{Type: "first"}
	events <- ports.TurnEvent{Type: "second"}
	return ports.TurnResult{}, nil
}

func TestLegacyWorkWithoutNativeSkillsReportsStagesWithItsIdentity(t *testing.T) {
	f := newWorkFixture(t)
	f.w.cfg.Now = time.Now
	got := make(chan TurnStage, 4)
	f.w.cfg.Stage = func(_ context.Context, s TurnStage) { got <- s }
	a := &attempt{env: f.env, taken: time.Now()}
	a.env.JobID = "job-1"
	a.env.Payload.WorkTurnRef = &workbridgev1.TurnRef{WorkID: "w-1", ExecutionRequestID: "x-1"}
	events := make(chan ports.TurnEvent, 2)
	stage := f.w.observeWorkTurn(t.Context(), a, &f.turn)
	if _, err := f.w.runTurn(t.Context(), a, eventWorkExec{fakeWorkExec: f.exec}, f.turn, events); err != nil {
		t.Fatal(err)
	}
	stage.done(time.Now())
	for _, name := range []string{"started", "first_output", "done"} {
		select {
		case s := <-got:
			if s.Surface != "work" || s.Stage != name || s.JobID != "job-1" ||
				attrString(s, "work_id") != "w-1" || attrString(s, "execution_request_id") != "x-1" {
				t.Fatalf("stage %q: %+v", name, s)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("missing stage %q", name)
		}
	}
	if first, second := <-events, <-events; first.Type != "first" || second.Type != "second" {
		t.Fatalf("progress changed: %+v, %+v", first, second)
	}
}

func TestARefusedWorkRunEmitsNoProcessStages(t *testing.T) {
	f := newWorkFixture(t)
	f.w.cfg.Now = time.Now
	got := make(chan TurnStage, 3)
	f.w.cfg.Stage = func(_ context.Context, s TurnStage) { got <- s }
	a := &attempt{env: f.env, taken: time.Now()}
	stage := f.w.observeWorkTurn(t.Context(), a, &f.turn)
	if _, err := f.w.runTurn(t.Context(), a, eventWorkExec{fakeWorkExec: f.exec, refused: true}, f.turn, nil); !errors.Is(err, ports.ErrNotStarted) {
		t.Fatalf("run was not refused: %v", err)
	}
	stage.done(time.Now())
	if stage.started.Load() || len(got) != 0 {
		t.Fatal("the refused run reported a process stage")
	}
}

func TestNonWorkOriginCannotReportWorkStages(t *testing.T) {
	f := newWorkFixture(t)
	f.w.cfg.Stage = func(context.Context, TurnStage) {}
	f.env.Authority.Origin = orch.OriginCoreTurn.Scope()
	f.env.Payload.WorkTurnRef = &workbridgev1.TurnRef{WorkID: "w-1", ExecutionRequestID: "x-1"}
	if stage := f.w.observeWorkTurn(t.Context(), &attempt{env: f.env}, &f.turn); stage != nil || f.turn.Lifecycle != nil {
		t.Fatal("a non-Work origin was observed as Work")
	}
}

func attrString(s TurnStage, key string) string {
	for _, a := range s.Attrs {
		if a.Key == key {
			return a.Value.String()
		}
	}
	return ""
}

func TestWorkStageOverflowCountsLossAndSuppressesLaterStagesOfThatTurn(t *testing.T) {
	f := newWorkFixture(t)
	f.w.cfg.Now = time.Now
	entered, release := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	recorded := make(chan TurnStage, workStageQueueLimit+4)
	f.w.cfg.Stage = func(_ context.Context, stage TurnStage) {
		if stage.JobID == "block" {
			close(entered)
			<-release
			return
		}
		recorded <- stage
	}
	dropped := 0
	f.w.cfg.StageDropped = func() { dropped++ }
	w := f.w
	enqueue := func(jobID string) bool {
		return w.stageDispatch.enqueue(workStageRecord{ctx: t.Context(), stage: TurnStage{JobID: jobID}}, w.cfg.Stage)
	}
	if !enqueue("block") {
		t.Fatal("cannot start blocking stage")
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("stage observer did not start")
	}
	for range workStageQueueLimit {
		if !enqueue("filler") {
			t.Fatal("stage queue filled before its bound")
		}
	}
	a := &attempt{env: f.env, taken: time.Now()}
	a.env.JobID = "overflow"
	turn := f.turn
	stages := w.observeWorkTurn(t.Context(), a, &turn)
	turn.Lifecycle.Started()
	close(release)
	for range workStageQueueLimit {
		select {
		case stage := <-recorded:
			if stage.JobID != "filler" {
				t.Fatalf("stage escaped the full queue: %+v", stage)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("stage queue did not release")
		}
	}
	turn.Lifecycle.FirstOutput()
	stages.done(time.Now())
	if dropped != 3 || len(recorded) != 0 {
		t.Fatalf("overflow reported %d losses and %d later records", dropped, len(recorded))
	}
	a.env.JobID = "next"
	next := w.observeWorkTurn(t.Context(), a, &turn)
	turn.Lifecycle.Started()
	turn.Lifecycle.FirstOutput()
	next.done(time.Now())
	for _, name := range []string{"started", "first_output", "done"} {
		select {
		case stage := <-recorded:
			if stage.JobID != "next" || stage.Stage != name {
				t.Fatalf("stage after recovery: %+v, want next/%s", stage, name)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("missing stage after recovery: %s", name)
		}
	}
}

func TestHostShutdownDrainsWorkAndLoopStagesAndCountsTheTimedOutRemainder(t *testing.T) {
	t.Parallel()
	for _, surface := range []string{"work", "loop"} {
		for _, mode := range []string{"drain", "timeout"} {
			t.Run(surface+"/"+mode, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					ctx := t.Context()
					dropped := 0
					worker := &Worker{cfg: Config{StageDropped: func() { dropped++ }}}
					loops := &AssistantLoops{stageDropped: func() { dropped++ }}
					queue, shutdown := &loops.stageDispatch, loops.Close
					if surface == "work" {
						queue = &worker.stageDispatch
						shutdown = func() error {
							err := worker.Run(ctx)
							if errors.Is(err, ErrJournalRequired) {
								return nil
							}
							return err
						}
					}
					release := make(chan struct{}, 1)
					defer close(release)
					recorded := make(chan string, 2)
					sink := func(_ context.Context, s TurnStage) {
						recorded <- s.Stage
						if s.Stage == "started" {
							<-release
						}
					}
					if !queue.enqueue(workStageRecord{ctx: ctx, stage: TurnStage{Stage: "started"}}, sink) {
						t.Fatal("stage was refused before shutdown")
					}
					synctest.Wait()
					if len(recorded) != 1 || !queue.enqueue(workStageRecord{ctx: ctx, stage: TurnStage{Stage: "first_output"}}, sink) {
						t.Fatal("expected one in-flight stage and one pending stage")
					}
					stopped := make(chan error, 1)
					go func() { stopped <- shutdown() }()
					synctest.Wait()
					select {
					case err := <-stopped:
						t.Fatalf("shutdown returned before draining stages: %v", err)
					default:
					}
					wantRecorded, wantDropped := 2, 0
					if mode == "timeout" {
						if err := <-stopped; err != nil {
							t.Fatal(err)
						}
						wantRecorded, wantDropped = 1, 1
					}
					release <- struct{}{}
					if mode == "drain" {
						if err := <-stopped; err != nil {
							t.Fatal(err)
						}
					}
					synctest.Wait()
					if len(recorded) != wantRecorded || dropped != wantDropped {
						t.Fatalf("recorded %d and dropped %d stages, want %d and %d", len(recorded), dropped, wantRecorded, wantDropped)
					}
				})
			})
		}
	}
}
