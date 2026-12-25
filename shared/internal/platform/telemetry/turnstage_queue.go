package telemetry

import (
	"context"
	"sync"
)

const maxQueuedTurnStages = 128

type turnStageRecord struct {
	ctx    context.Context
	fields TurnStageFields
}

type turnStageQueue struct {
	mu       sync.Mutex
	pending  []turnStageRecord
	draining chan struct{}
	closed   bool
}

// ReportTurnStage records a stage asynchronously even when the process logger is synchronous.
func (p *Process) ReportTurnStage(ctx context.Context, fields TurnStageFields) {
	q := &p.stageQueue
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed || len(q.pending) == maxQueuedTurnStages {
		p.DropTurnStage()
		return
	}
	q.pending = append(q.pending, turnStageRecord{ctx: ctx, fields: fields})
	if q.draining == nil {
		q.draining = make(chan struct{})
		go p.drainTurnStages()
	}
}

func (p *Process) drainTurnStages() {
	q := &p.stageQueue
	for {
		q.mu.Lock()
		if len(q.pending) == 0 {
			close(q.draining)
			q.draining = nil
			q.mu.Unlock()
			return
		}
		record := q.pending[0]
		q.pending[0] = turnStageRecord{}
		q.pending = q.pending[1:]
		q.mu.Unlock()
		p.Telemetry.TurnStage(record.ctx, p.Logger, record.fields)
	}
}

// flushTurnStages keeps the logger open for accepted stages until ctx ends.
// A sink call already in progress may outlive the deadline.
func (p *Process) flushTurnStages(ctx context.Context) {
	q := &p.stageQueue
	q.mu.Lock()
	q.closed = true
	draining := q.draining
	q.mu.Unlock()
	if draining == nil {
		return
	}
	select {
	case <-draining:
	case <-ctx.Done():
		q.mu.Lock()
		p.stageDrops.Add(uint64(len(q.pending)))
		q.pending = nil
		q.mu.Unlock()
	}
}
