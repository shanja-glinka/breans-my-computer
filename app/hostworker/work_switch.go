package hostworker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"sync/atomic"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// Closed reasons of a failed [ports.CommandWorkEnable]; the site has words for each.
const (
	workEnableBadArgs         = "bad_args"
	workEnableStaleGeneration = "stale_generation"
	workEnableWriteFailed     = "write_failed"
	// workEnableTurnedOff: the owner chose «off» on the computer after they asked for «on» from the site.
	workEnableTurnedOff = "turned_off"
)

// workOffMargin covers the time the command travelled, which its age does not count: a choice «off» made this close before the press is
// kept, and the owner presses again.
const workOffMargin = 2 * time.Second

// defaultWorkSwitchRetry is how often a restart that waits for a safe moment is tried again.
const defaultWorkSwitchRetry = 10 * time.Second

// WorkSwitch turns Work on for this computer by its owner's command from the site (IMPL-119, D-221 item 6), as `breans work on` does
// by hand: it records the choice, answers the command, and then has the program started again in a safe moment, because the work core
// starts with the program. The choice is recorded before the answer: a program that ends between the two starts again with the choice
// already in force. A choice in force needs no restart. A choice «off» made on the computer after the press outranks the command. Nothing
// here turns Work off, and nothing turns it on without the command.
type WorkSwitch struct {
	cfg     WorkSwitchConfig
	pending atomic.Bool
	wake    chan struct{}
}

// WorkSwitchConfig is what a [WorkSwitch] needs of its process.
type WorkSwitchConfig struct {
	// Running is true when this process was started with Work on.
	Running bool
	// Generation returns the current registration generation of the worker.
	Generation func() int64
	// Choice reads the choice recorded on the computer and when it was last written; the zero time is a choice never made.
	Choice func() (on bool, changed time.Time, err error)
	// TurnOn records the choice; it must be durable for the next start when it returns nil.
	TurnOn func(ctx context.Context) error
	// Restart asks the shim for a new start in a safe moment: it reports whether the restart was asked. It never interrupts accepted work.
	Restart func(ctx context.Context, since time.Time) (bool, error)
	// Now is the clock of the computer, the one Choice is stamped with; nil means [time.Now].
	Now func() time.Time
	// Retry is the time between two tries of a restart; zero means ten seconds.
	Retry time.Duration
	// Log receives the decisions; nil discards them.
	Log *slog.Logger
}

// NewWorkSwitch prepares the switch for one process.
func NewWorkSwitch(cfg WorkSwitchConfig) *WorkSwitch {
	return &WorkSwitch{cfg: cfg, wake: make(chan struct{}, 1)}
}

// Pending reports whether the choice is recorded and the program still runs without it.
func (s *WorkSwitch) Pending() bool { return s != nil && s.pending.Load() }

// Handle implements [ports.CommandHandler].
func (s *WorkSwitch) Handle(ctx context.Context, cmd ports.HostCommand, report func(ports.HostCommandUpdate)) {
	now := s.cfg.Now
	if now == nil {
		now = time.Now
	}
	received := now()
	fail := func(reason string) { report(ports.HostCommandUpdate{State: ports.CommandFailed, Reason: reason}) }
	args, ok := workEnableArgs(cmd.Args)
	if !ok {
		fail(workEnableBadArgs)
		return
	}
	if s.cfg.Generation == nil || args.HostGeneration != s.cfg.Generation() {
		fail(workEnableStaleGeneration)
		return
	}
	// The server counts the command as taken only from here on.
	report(ports.HostCommandUpdate{State: ports.CommandRunning})
	on, changed, err := s.cfg.Choice()
	if err != nil {
		commandLog(s.cfg.Log).WarnContext(ctx, "the choice of work cannot be read", slog.Any("error", err))
		fail(workEnableWriteFailed)
		return
	}
	if !on {
		pressed := received.Add(-time.Duration(args.AgeMs) * time.Millisecond)
		if !changed.IsZero() && changed.After(pressed.Add(-workOffMargin)) {
			commandLog(s.cfg.Log).InfoContext(ctx, "work was turned off on this computer after it was turned on from the site")
			fail(workEnableTurnedOff)
			return
		}
		if err := s.cfg.TurnOn(ctx); err != nil {
			commandLog(s.cfg.Log).WarnContext(ctx, "work was not turned on from the site", slog.Any("error", err))
			fail(workEnableWriteFailed)
			return
		}
	}
	if !s.cfg.Running {
		// Set before the answer, so a registration made after it says that the program waits for its restart.
		s.pending.Store(true)
	}
	commandLog(s.cfg.Log).InfoContext(ctx, "work was turned on from the site", slog.Bool("restart", !s.cfg.Running))
	report(ports.HostCommandUpdate{State: ports.CommandCompleted})
	if !s.cfg.Running {
		select {
		case s.wake <- struct{}{}:
		default:
		}
	}
}

// workEnableArgs reads the arguments of the command as strictly as the server writes them: one object with these fields and no other.
func workEnableArgs(raw json.RawMessage) (ports.WorkEnableArgs, bool) {
	var args ports.WorkEnableArgs
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&args); err != nil || args.HostGeneration < 1 || args.AgeMs < 0 {
		return ports.WorkEnableArgs{}, false
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return ports.WorkEnableArgs{}, false
	}
	return args, true
}

// Run waits for a recorded choice and then asks for the restart until a safe moment lets it through or ctx ends. The first try follows the
// answer of the command, which the worker has delivered or given up on by then.
func (s *WorkSwitch) Run(ctx context.Context) {
	select {
	case <-ctx.Done():
		return
	case <-s.wake:
	}
	every := s.cfg.Retry
	if every <= 0 {
		every = defaultWorkSwitchRetry
	}
	since := time.Now()
	for {
		asked, err := s.cfg.Restart(ctx, since)
		if err != nil {
			commandLog(s.cfg.Log).WarnContext(ctx, "the restart that starts work failed; it is tried again", slog.Any("error", err))
		}
		if asked || !sleep(ctx, every) {
			return
		}
	}
}

// RestartWhenSafe asks the shim for a new start when nothing accepted runs, by the rules the scope watch follows: no turn is interrupted,
// and live work sessions hold the restart up to the ceiling, counted from since. It reports whether the restart was asked.
func (s ScopeWatch) RestartWhenSafe(ctx context.Context, since time.Time) (bool, error) {
	if s.Attempts != nil {
		return false, errors.New("a restart that is not for a provider set keeps no attempts")
	}
	return s.apply(ctx, s.now(), since, nil)
}
