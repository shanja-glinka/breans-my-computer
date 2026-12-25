package hostworker

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
)

// CLIInstall is the background install of one provider's checked CLI copy (D-152, D-173 item 7).
type CLIInstall struct {
	// Executor names the provider whose copy is installed.
	Executor string
	// Run installs and verifies the copy; progress is told the percent downloaded (1-99). A nil error means the copy is there.
	Run func(ctx context.Context, progress func(percent int)) error
}

// InstallPhase is where the install of one copy stands, as the program's report of its CLI copies tells it.
type InstallPhase int

// The phases an install goes through.
const (
	// InstallRunning means an attempt is under way.
	InstallRunning InstallPhase = iota
	// InstallFailedPhase means the last attempt failed and another one is waiting.
	InstallFailedPhase
	// InstallInstalled means the copy is installed and verified.
	InstallInstalled
)

// CLIInstalls installs the missing CLI copies after the program is registered and on the line (D-173 item 7): the owner sees
// the provider as installing, with the percent downloaded, instead of a computer that is off the line while a package of ~160 MB
// arrives. When a copy is installed the program announces it again, without a restart; a failed attempt is reported as such and
// tried again with a growing pause.
type CLIInstalls struct {
	// Jobs are the copies to install, in order.
	Jobs []CLIInstall
	// Issues records the state of each provider for the program's status report.
	Issues *ProviderIssues
	// Ready is closed once the worker has registered; installs start after it, so the computer is on the line first.
	Ready <-chan struct{}
	// Reannounce registers the inventory again after a copy was installed: the worker probes the copy and announces it.
	Reannounce func(ctx context.Context) error
	// Update, when set, is told the phase of each copy.
	Update func(executor string, phase InstallPhase)
	// Backoff is the pause before the attempt-th retry (1 is the first retry); nil takes the default (30 s, doubling to 15 min).
	Backoff func(attempt int) time.Duration
	// Log reports the attempts; nil logs nothing.
	Log *slog.Logger
}

// Begin marks every job as being installed. It is called before the worker registers, so the first report already says so.
func (c CLIInstalls) Begin() {
	for _, job := range c.Jobs {
		c.Issues.InstallStarted(job.Executor)
		c.update(job.Executor, InstallRunning)
	}
}

func (c CLIInstalls) update(executor string, phase InstallPhase) {
	if c.Update != nil {
		c.Update(executor, phase)
	}
}

func (c CLIInstalls) backoff(attempt int) time.Duration {
	if c.Backoff != nil {
		return c.Backoff(attempt)
	}
	d := 30 * time.Second
	for i := 1; i < attempt && d < 15*time.Minute; i++ {
		d *= 2
	}
	return min(d, 15*time.Minute)
}

func (c CLIInstalls) warn(ctx context.Context, msg string, args ...any) {
	if c.Log != nil {
		c.Log.WarnContext(ctx, msg, args...)
	}
}

// Run installs the copies one after another until all are installed and announced, or ctx ends.
func (c CLIInstalls) Run(ctx context.Context) {
	if len(c.Jobs) == 0 {
		return
	}
	select {
	case <-c.Ready:
	case <-ctx.Done():
		return
	}
	type item struct {
		job      CLIInstall
		attempts int
		next     time.Time
	}
	pending := make([]*item, 0, len(c.Jobs))
	for _, job := range c.Jobs {
		pending = append(pending, &item{job: job})
	}
	announce := false
	var announceNext time.Time
	announceAttempts := 0
	for len(pending) > 0 || announce {
		now := time.Now()
		var wake time.Time
		remaining := pending[:0]
		for _, p := range pending {
			if ctx.Err() != nil {
				return
			}
			if now.Before(p.next) {
				remaining = append(remaining, p)
				wake = earlier(wake, p.next)
				continue
			}
			c.Issues.InstallStarted(p.job.Executor)
			c.update(p.job.Executor, InstallRunning)
			err := p.job.Run(ctx, func(percent int) { c.Issues.InstallProgress(p.job.Executor, percent) })
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				p.attempts++
				p.next = time.Now().Add(c.backoff(p.attempts))
				c.Issues.InstallFailed(p.job.Executor, causeOf(err))
				c.update(p.job.Executor, InstallFailedPhase)
				c.warn(ctx, "CLI install failed; trying again later", slog.String("executor", p.job.Executor), slog.Int("attempt", p.attempts), slog.Any("error", err))
				remaining = append(remaining, p)
				wake = earlier(wake, p.next)
				continue
			}
			c.Issues.InstallDone(p.job.Executor)
			c.update(p.job.Executor, InstallInstalled)
			announce, announceNext = true, time.Time{}
		}
		pending = remaining
		if announce && !time.Now().Before(announceNext) {
			// One registration announces every copy installed so far.
			if err := c.Reannounce(ctx); err != nil {
				if ctx.Err() != nil {
					return
				}
				announceAttempts++
				announceNext = time.Now().Add(c.backoff(announceAttempts))
				c.warn(ctx, "announcing the installed CLI failed; trying again later", slog.Any("error", err))
			} else {
				announce, announceAttempts = false, 0
			}
		}
		if announce {
			wake = earlier(wake, announceNext)
		}
		if len(pending) == 0 && !announce {
			return
		}
		if !sleep(ctx, max(time.Until(wake), time.Millisecond)) {
			return
		}
	}
}

// installCause is what an error of an install says of its cause: a word of the closed list.
type installCause interface{ InstallCause() string }

// causeOf is the cause word an install error carries, clisupport.CauseOther when it carries none.
func causeOf(err error) string {
	var c installCause
	if errors.As(err, &c) {
		return c.InstallCause()
	}
	return clisupport.CauseOther
}

// earlier returns the sooner of two moments, the zero one meaning none.
func earlier(a, b time.Time) time.Time {
	if a.IsZero() || b.Before(a) {
		return b
	}
	return a
}
