package hostworker

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
)

type workStageDispatch struct {
	mu     sync.Mutex
	queue  []workStageRecord
	active chan struct{}
	closed bool
}

type workStageRecord struct {
	ctx   context.Context
	stage TurnStage
}

const workStageQueueLimit = 128

func (d *workStageDispatch) enqueue(record workStageRecord, sink func(context.Context, TurnStage)) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed || len(d.queue) == workStageQueueLimit {
		return false
	}
	d.queue = append(d.queue, record)
	if d.active == nil {
		d.active = make(chan struct{})
		go d.drain(sink)
	}
	return true
}

func (d *workStageDispatch) drain(sink func(context.Context, TurnStage)) {
	for {
		d.mu.Lock()
		if len(d.queue) == 0 {
			close(d.active)
			d.active = nil
			d.mu.Unlock()
			return
		}
		record := d.queue[0]
		d.queue[0] = workStageRecord{}
		d.queue = d.queue[1:]
		d.mu.Unlock()
		sink(record.ctx, record.stage)
	}
}

// close gives the accepted records time to reach the sink before process
// shutdown. A sink call already in progress may outlive the deadline.
func (d *workStageDispatch) close(onDrop func()) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	d.mu.Lock()
	d.closed = true
	active := d.active
	d.mu.Unlock()
	if active == nil {
		return
	}
	select {
	case <-active:
	case <-ctx.Done():
		d.mu.Lock()
		pending := len(d.queue)
		d.queue = nil
		d.mu.Unlock()
		if onDrop != nil {
			for range pending {
				onDrop()
			}
		}
	}
}

type workTurnStages struct {
	started atomic.Bool
	report  func(string, time.Time)
}

func (s *workTurnStages) done(at time.Time) {
	if s != nil && s.started.Load() {
		s.report("done", at)
	}
}

func (w *Worker) observeWorkTurn(ctx context.Context, a *attempt, turn *ports.Turn) *workTurnStages {
	env := a.env
	if w.cfg.Stage == nil || env.Authority == nil || env.Authority.Origin != orch.OriginCoreWork.Scope() {
		return nil
	}
	ref := env.Payload.WorkTurnRef
	if ref == nil && env.Payload.WorkAttempt != nil {
		native := env.Payload.WorkAttempt
		ref = &workbridgev1.TurnRef{WorkID: native.WorkID, ExecutionRequestID: native.ExecutionRequestID}
	}
	var attrs []slog.Attr
	if ref != nil && ref.Valid() {
		attrs = []slog.Attr{slog.String("work_id", ref.WorkID), slog.String("execution_request_id", ref.ExecutionRequestID)}
	}
	var mu sync.Mutex
	suppressed := false
	s := &workTurnStages{report: func(name string, at time.Time) {
		stage := TurnStage{Surface: "work", Route: "work", Stage: name, JobID: env.JobID, Since: at.Sub(a.taken), Attrs: attrs}
		mu.Lock()
		defer mu.Unlock()
		if suppressed || !w.stageDispatch.enqueue(workStageRecord{ctx: ctx, stage: stage}, w.cfg.Stage) {
			// A later stage must never overtake a stage that was dropped for this attempt.
			suppressed = true
			if w.cfg.StageDropped != nil {
				w.cfg.StageDropped()
			}
		}
	}}
	turn.Lifecycle = &ports.TurnLifecycle{
		Started: func() {
			if s.started.CompareAndSwap(false, true) {
				s.report("started", w.cfg.Now())
			}
		},
		FirstOutput: sync.OnceFunc(func() {
			if s.started.Load() {
				s.report("first_output", w.cfg.Now())
			}
		}),
	}
	return s
}
