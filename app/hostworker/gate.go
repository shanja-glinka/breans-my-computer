package hostworker

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// ErrGateClosed reports that the process admits no new work because it is draining for an update or a restart.
var ErrGateClosed = errors.New("host is draining: no new work is admitted")

// ErrDrainTimeout reports that accepted work did not end within the drain wait. The gate is open again and no accepted
// work was interrupted.
var ErrDrainTimeout = errors.New("accepted work did not end in time")

// Gate is the admission barrier of the host worker (IMPL-059 B15c). Work is admitted with a Ticket and ends when the
// ticket is left. Drain closes the barrier and waits for the admitted work; once it returned nil, no ticket is held and
// none is admitted until Open. A nil Gate admits everything, so a host without the barrier needs no branch.
type Gate struct {
	mu     sync.Mutex
	closed bool
	count  int
	kinds  map[string]int
	// zero is closed when count falls to zero while a drain waits; nil otherwise.
	zero chan struct{}
	// pollers are the admitted polls that wait for work and have received none yet (EnterPoll). A drain cancels them.
	pollers map[*Ticket]struct{}
	// claimed is true while one restart path (a release switch or a change of the providers) owns the drain; sealed is true
	// once that path decided to end the process, and the gate then never admits work again.
	claimed, sealed bool
}

// NewGate returns an open gate with no admitted work.
func NewGate() *Gate {
	return &Gate{kinds: map[string]int{}, pollers: map[*Ticket]struct{}{}}
}

// Ticket is one admitted unit of work. Leave ends it; a nil Ticket and a second Leave do nothing.
type Ticket struct {
	gate *Gate
	kind string
	once sync.Once
	// stop ends the context of a poll ticket; nil for other work.
	stop context.CancelFunc
}

// Enter admits new work of kind. It refuses while the gate is closed, so work that a drain has not seen never starts.
func (g *Gate) Enter(kind string) (*Ticket, error) {
	return g.admit(kind, false)
}

// EnterPoll admits a poll that waits for work of kind. Until the poll receives something it is only a wait: a drain cancels
// the returned context, so an idle poll never holds a drain back. The caller calls Accept once it has received work, and
// from then on the ticket is accepted work that the drain waits for. A closed gate refuses the poll. A nil Gate admits every
// poll, and the context then ends only with its parent or Leave.
func (g *Gate) EnterPoll(parent context.Context, kind string) (context.Context, *Ticket, error) {
	ctx, cancel := context.WithCancel(parent)
	if g == nil {
		return ctx, &Ticket{kind: kind, stop: cancel}, nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		cancel()
		return nil, nil, ErrGateClosed
	}
	g.count++
	g.kinds[kind]++
	t := &Ticket{gate: g, kind: kind, stop: cancel}
	g.pollers[t] = struct{}{}
	return ctx, t, nil
}

// Accept marks a poll ticket as accepted work: the work was received, so the drain no longer cancels the wait and waits for
// the ticket to be left. It does nothing on any other ticket.
func (t *Ticket) Accept() {
	if t == nil || t.gate == nil {
		return
	}
	t.gate.mu.Lock()
	defer t.gate.mu.Unlock()
	delete(t.gate.pollers, t)
}

// Continue admits work that belongs to work already admitted: it is allowed while the gate is open, and also while the
// gate is closed as long as some ticket is held, because the drain waits for that ticket anyway. A continuation never
// starts a turn that a drain has not seen.
func (g *Gate) Continue(kind string) (*Ticket, error) {
	return g.admit(kind, true)
}

// admit records one admitted unit under the lock.
func (g *Gate) admit(kind string, continuation bool) (*Ticket, error) {
	if g == nil {
		return nil, nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed && (!continuation || g.count == 0) {
		return nil, ErrGateClosed
	}
	g.count++
	g.kinds[kind]++
	return &Ticket{gate: g, kind: kind}, nil
}

// Leave ends the admitted work. It is safe on a nil ticket and when called twice.
func (t *Ticket) Leave() {
	if t == nil {
		return
	}
	t.once.Do(func() {
		if t.gate == nil {
			if t.stop != nil {
				t.stop()
			}
			return
		}
		t.gate.leave(t)
	})
}

// leave releases one ticket, ends its poll context and wakes a drain when the last one ends.
func (g *Gate) leave(t *Ticket) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.pollers, t)
	if t.stop != nil {
		t.stop()
	}
	g.count--
	g.kinds[t.kind]--
	if g.kinds[t.kind] <= 0 {
		delete(g.kinds, t.kind)
	}
	if g.count == 0 && g.zero != nil {
		close(g.zero)
		g.zero = nil
	}
}

// Drain closes admission and waits up to wait for the admitted work to end. Polls that have received nothing are cancelled
// first, so that they end at once. It returns nil when no work is admitted, and the gate stays closed until Open. When the
// work does not end in time, or ctx ends first, the gate is opened again and the error wraps ErrDrainTimeout: the caller
// postpones the change, and nothing accepted was interrupted.
func (g *Gate) Drain(ctx context.Context, wait time.Duration) error {
	if g == nil {
		return nil
	}
	g.mu.Lock()
	g.closed = true
	for t := range g.pollers {
		t.stop()
	}
	if g.count == 0 {
		g.mu.Unlock()
		return nil
	}
	if g.zero == nil {
		g.zero = make(chan struct{})
	}
	zero := g.zero
	g.mu.Unlock()

	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-zero:
		return nil
	case <-timer.C:
	case <-ctx.Done():
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.count == 0 {
		// The last ticket ended as the wait ended: the work is drained.
		return nil
	}
	if g.zero == zero {
		g.zero = nil
	}
	g.closed = false
	return fmt.Errorf("%w: %d admitted", ErrDrainTimeout, g.count)
}

// Open admits new work again. It is the caller's choice after a drain that it will not finish with. A sealed gate stays
// closed: the process is ending.
func (g *Gate) Open() {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.sealed {
		return
	}
	g.closed = false
	g.zero = nil
}

// Claim takes the right to drain the gate for a restart and reports whether it was taken. Two restart paths (the safe
// moment of a release and the watch of the providers) share one gate; only the owner of the claim may drain and open it, so
// one path abandoning its attempt can never reopen a gate the other has already drained for the exit. A claim is refused while
// another path holds it and after the gate was sealed. A nil Gate always grants it.
func (g *Gate) Claim() bool {
	if g == nil {
		return true
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.claimed || g.sealed {
		return false
	}
	g.claimed = true
	return true
}

// Unclaim gives the claim back after an attempt that did not end the process. It does nothing on a sealed gate.
func (g *Gate) Unclaim() {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.sealed {
		g.claimed = false
	}
}

// Seal closes the gate for good and keeps the claim: the owner decided to end the process, and no path may admit work again.
func (g *Gate) Seal() {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.sealed, g.closed = true, true
}

// Busy returns the number of admitted units of work that are not idle polls: work that a drain waits for. A poll that has
// received nothing is not busy, since a drain ends it at once.
func (g *Gate) Busy() int {
	if g == nil {
		return 0
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.count - len(g.pollers)
}

// Active returns the number of admitted units of work.
func (g *Gate) Active() int {
	if g == nil {
		return 0
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.count
}

// Closed reports whether the gate refuses new work.
func (g *Gate) Closed() bool {
	if g == nil {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.closed
}

// drainForRestart checks the assistant only after all command handlers have
// returned and new inputs are barred. A queued input can start a turn even
// after its command ticket was released. Reopen for interrupts and follow-ups.
func (g *Gate) drainForRestart(ctx context.Context, wait time.Duration, assistant *AssistantLoops) bool {
	if g.Drain(ctx, wait) != nil {
		return false
	}
	if assistant != nil {
		for _, s := range assistant.sessionSnapshot() {
			s.mu.Lock()
			busy := s.st.ActiveTurn != "" || hasOpenInput(s.st.Inputs)
			s.mu.Unlock()
			if busy {
				g.Open()
				return false
			}
		}
	}
	return true
}
