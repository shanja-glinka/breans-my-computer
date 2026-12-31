package hostworker

import (
	"context"
	"maps"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

// A self-check that broke off says nothing about the computer: a small server stood still for ten seconds, a list of processes came late.
// What such a check would have earned must not stay off until the next restart, so a personal computer makes it again after a pause. A
// check that ran to its end is not repeated for the same binary, whether it passed or refused.

// ProbePause is the wait before the checks that broke off are made again; the last one repeats.
func ProbePause(attempt int) time.Duration {
	pauses := []time.Duration{time.Minute, 3 * time.Minute, 10 * time.Minute, 30 * time.Minute, time.Hour}
	return pauses[min(attempt, len(pauses)-1)]
}

// owesWorkProbes records the probes that have to be made again for the executor. The caller holds w.mu.
func (w *Worker) owesWorkProbes(executor string, probes []string) {
	if len(probes) == 0 {
		delete(w.workOwed, executor)
		return
	}
	if w.workOwed == nil {
		w.workOwed = map[string][]string{}
	}
	if _, owed := w.workOwed[executor]; !owed {
		w.brokeOff()
	}
	w.workOwed[executor] = probes
}

// brokeOff wakes the loop that repeats the checks: one that broke off just now does not wait for another that has failed for hours.
func (w *Worker) brokeOff() {
	select {
	case w.newDebt <- struct{}{}:
	default:
	}
}

// RetryProbes makes the checks of a personal computer that broke off again until each gave its answer, and announces what they earned. It
// returns when ctx ends.
func (w *Worker) RetryProbes(ctx context.Context, pause func(attempt int) time.Duration) {
	if !w.cfg.Personal {
		return
	}
	select {
	case <-ctx.Done():
		return
	case <-w.Ready():
	}
	for attempt := 0; ; {
		select {
		case <-ctx.Done():
			return
		case <-w.newDebt:
			attempt = 0
			continue
		case <-time.After(pause(attempt)):
		}
		if w.retryBrokenOff(ctx) {
			w.reannounce(ctx)
		}
		if w.owesProbes() {
			attempt++
		} else {
			attempt = 0
		}
	}
}

// retryBrokenOff makes one pass over the checks that are owed and reports whether there were any.
func (w *Worker) retryBrokenOff(ctx context.Context) bool {
	tried := w.retryExecutors(ctx)
	w.mu.Lock()
	owed := maps.Clone(w.workOwed)
	w.mu.Unlock()
	for name, probes := range owed {
		if ctx.Err() != nil {
			return tried
		}
		tried = true
		base := w.probeBaseOf(name)
		if !w.announcesItsLogin(name) {
			continue // another login takes its place now, and is probed with its folder
		}
		exec, found := w.announcedExecutor(name)
		if found {
			w.takeReplaced(ctx, name, exec)
		}
		caps, held := w.capsOf(name)
		if !found || !held {
			// The executor is gone; its next full probe includes the folder.
			w.mu.Lock()
			w.owesWorkProbes(name, nil)
			w.mu.Unlock()
			continue
		}
		if !w.workCapsOf(name).earnedOn(caps) {
			probes = workProbes()
		}
		// No lock is held: the probe takes minutes on a small server, and a turn or a changed login must not wait for it.
		w.workProbeAt(ctx, name, exec, caps, base, probes)
	}
	return tried
}

// takeReplaced looks whether the CLI replaced itself since its last probe, so that the folder is proved for the program it is now. A CLI
// that does not answer keeps its place: that alone takes nothing from the computer.
func (w *Worker) takeReplaced(ctx context.Context, name string, exec ports.CLIExecutor) {
	probeCtx, cancel := context.WithTimeout(ctx, refreshProbeTimeout)
	defer cancel()
	now, err := exec.Probe(probeCtx)
	if held, ok := w.capsOf(name); err == nil && now.Blocked == "" && ok && !sameBinary(now, held) {
		w.refreshProbe(ctx, name, now)
	}
}

// retryExecutors asks again the CLIs that did not answer at the last probe, for their version only, and leaves their folders owed.
func (w *Worker) retryExecutors(ctx context.Context) bool {
	w.mu.Lock()
	names := make([]string, 0, len(w.unavailable))
	for name := range w.unavailable {
		names = append(names, name)
	}
	w.mu.Unlock()
	if len(names) == 0 || !w.regMu.TryLock() {
		return false
	}
	defer w.regMu.Unlock()
	if !w.refreshMu.TryLock() {
		return false
	}
	defer w.refreshMu.Unlock()
	for _, name := range names {
		probeCtx, cancel := context.WithTimeout(ctx, refreshProbeTimeout)
		w.probeExecutors(probeCtx, name, false)
		cancel()
		if _, held := w.capsOf(name); held {
			w.mu.Lock()
			w.owesWorkProbes(name, workProbes())
			w.mu.Unlock()
		}
	}
	return true
}

func (w *Worker) owesProbes() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.unavailable) > 0 || len(w.workOwed) > 0
}

// announcedExecutor is the executor whose capabilities the host announces: that of the announced login where the computer has several.
func (w *Worker) announcedExecutor(name string) (ports.CLIExecutor, bool) {
	exec, ok := w.cfg.Executors[name]
	if w.cfg.Logins == nil || wire.APIExecutor(name) {
		return exec, ok
	}
	login, announceable := w.cfg.Logins.Announced(name)
	if !announceable {
		if login, ok = w.cfg.Logins.Default(name); !ok {
			return nil, false
		}
	}
	return w.loginExecutor(login, name)
}

// announcesItsLogin reports whether what the host holds of the executor belongs to the login the registry announces now. When it does
// not, a probe of the new login is on its way (see refreshLoginAnnouncements).
func (w *Worker) announcesItsLogin(name string) bool {
	if w.cfg.Logins == nil || wire.APIExecutor(name) {
		return true
	}
	login, announceable := w.cfg.Logins.Announced(name)
	return w.announcedLoginIs(name, loginAnnounceKey(login, announceable))
}
