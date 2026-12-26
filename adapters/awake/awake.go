// Package awake keeps the owner's computer from falling asleep while an agent works on it (D-238). It asks the system the way any program
// of the user may, without administrator rights: a dark screen, a closed lid, an empty battery and the owner's own "Sleep" still win.
package awake

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"strings"
	"sync"
	"time"
)

const (
	// linger is how long the computer stays awake after the last turn, so that a short pause between two turns does not let it sleep.
	linger = 2 * time.Minute
	// settled is how long a helper process must have lived for its end to be an accident and not a refusal.
	settled = time.Minute
)

// Keeper is the one count of the turns that work on this computer. While there is one, and for [linger] after the last, a small process of
// the system holds the sleep back. It is safe for concurrent use.
type Keeper struct {
	// commands are the ways to hold the sleep, the best first; each holds it as long as it runs and ends when its input closes or it is killed.
	commands [][]string
	linger   time.Duration
	log      *slog.Logger

	mu     sync.Mutex
	turns  int
	timer  *time.Timer
	stop   context.CancelFunc
	told   bool
	closed bool
	wg     sync.WaitGroup
}

// New builds the keeper of the program with the process id pid.
func New(pid int, log *slog.Logger) *Keeper {
	return &Keeper{commands: commands(pid), linger: linger, log: log}
}

// Hold counts one turn until release is called; release may be called again without effect. It never waits and never fails: a computer
// that cannot be held is logged once, and the turn runs as it would.
func (k *Keeper) Hold() (release func()) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.turns++
	if k.timer != nil {
		k.timer.Stop()
		k.timer = nil
	}
	if k.stop == nil && !k.closed {
		ctx, stop := context.WithCancel(context.Background())
		k.stop = stop
		k.wg.Go(func() { k.keep(ctx) })
	}
	return sync.OnceFunc(k.release)
}

func (k *Keeper) release() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.turns--
	if k.turns > 0 || k.closed {
		return
	}
	k.timer = time.AfterFunc(k.linger, func() {
		k.mu.Lock()
		defer k.mu.Unlock()
		if k.turns == 0 {
			k.end()
		}
	})
}

// end lets the computer sleep again. The caller holds k.mu.
func (k *Keeper) end() {
	if k.stop != nil {
		k.stop()
		k.stop = nil
	}
}

// Close lets the computer sleep at once and waits for the helper process; a later Hold does nothing.
func (k *Keeper) Close() {
	k.mu.Lock()
	k.closed = true
	if k.timer != nil {
		k.timer.Stop()
		k.timer = nil
	}
	k.end()
	k.mu.Unlock()
	k.wg.Wait()
}

// keep runs the first command the system accepts until ctx ends. A command that held the sleep and then died is started again.
func (k *Keeper) keep(ctx context.Context) {
	var refused error
	for i := 0; i < len(k.commands); i++ {
		started := time.Now()
		err := hold(ctx, k.commands[i])
		if ctx.Err() != nil {
			return
		}
		if time.Since(started) > settled {
			i--
			continue
		}
		refused = errors.Join(refused, err)
	}
	k.mu.Lock()
	first := !k.told
	k.told = true
	k.mu.Unlock()
	if first {
		k.log.WarnContext(ctx, "the system does not let the program hold the sleep of the computer back; the work goes on", slog.Any("error", refused))
	}
}

// hold runs argv with an input nobody writes to. It closes with this process, however that ends, so no helper outlives the program.
func hold(ctx context.Context, argv []string) error {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec // one of the fixed commands of this package
	cmd.Env = []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "LC_ALL=C"}
	cmd.WaitDelay = time.Second
	var said bytes.Buffer
	cmd.Stderr = &said
	input, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	defer input.Close() //nolint:errcheck // closed again by Wait
	if err := cmd.Start(); err != nil {
		return err
	}
	err = cmd.Wait()
	if err == nil {
		err = errors.New("ended by itself")
	}
	text := strings.TrimSpace(said.String())
	return fmt.Errorf("%s: %w %s", argv[0], err, text[:min(len(text), 200)])
}
