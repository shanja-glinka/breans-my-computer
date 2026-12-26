package workruntime

import (
	"sync"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

const (
	// unknownGraceLimit is how long the computer must be awake before an unknown outcome is written down. It is more than ten times the longest wait
	// between two deliveries of a receipt by the host (replayCeiling, 30 seconds), so a computer that woke up or came back to the network has said its word.
	unknownGraceLimit = 5 * time.Minute
	// unknownGraceStep is the most one look adds: the time a computer slept is not time it was silent.
	unknownGraceStep = 10 * time.Second
)

// unknownGrace counts how long the executor has answered that the outcome of a run is unknown (D-245). A run that is alive after a sleep, and a proof
// of its end after a restart, come within seconds of the return of the link; until then the attempt stays open. The count lives in memory and starts
// again with the program.
type unknownGrace struct {
	clock ports.Clock

	mu   sync.Mutex
	runs map[string]*unknownRun
}

type unknownRun struct {
	awake time.Duration
	seen  time.Time
}

func newUnknownGrace(clock ports.Clock) *unknownGrace {
	return &unknownGrace{clock: clock, runs: map[string]*unknownRun{}}
}

// waits reports that the answer must not be recorded yet. An attempt that is being stopped waits for nothing, and a request the executor lost is said
// at once. Any other answer about the run clears its count.
func (g *unknownGrace) waits(rep workstate.ExecutionReport, stopping bool) bool {
	if g == nil {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	id := rep.ExecutionRequestID
	if stopping || rep.Status != workstate.ExecutionUnknownEffect || rep.Reason == reasonLostRequest {
		delete(g.runs, id)
		return false
	}
	now := g.clock.Now()
	run := g.runs[id]
	if run == nil {
		g.runs[id] = &unknownRun{seen: now}
		return true
	}
	run.awake += min(max(now.Sub(run.seen), 0), unknownGraceStep)
	run.seen = now
	if run.awake < unknownGraceLimit {
		return true
	}
	delete(g.runs, id)
	return false
}
