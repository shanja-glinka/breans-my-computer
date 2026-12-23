package hostworker

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/providerlogins"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// loginProbe is what the host knows of one login for a turn: its executor and the capabilities the turn is judged by, and whether
// the login can run the turn at all.
type loginProbe struct {
	exec ports.CLIExecutor
	caps ports.Capabilities
	ok   bool
}

// loginChoice is the login a turn runs on. It keeps the probes made for the logins while the choice was taken, so that the reset of
// the computer's logins is judged by the same probes, and it reports the outcome of the turn to the registry. A nil loginChoice is a
// computer without a login registry: its turns run on the program's executors, and every method does nothing.
type loginChoice struct {
	w        *Worker
	ctx      context.Context
	executor string
	work     bool
	route    LoginRoute
	probes   map[string]loginProbe
	// job is the job of the turn, and circle the logins its earlier attempts already left for the next one: the turn never goes back
	// to them, goes on after the last one in the owner's order, and the circle is closed when no login is left (D-192 item 13).
	job    string
	circle providerlogins.Circle
	// closed is set when the turn came back from a switch and no login of its circle is left: the turn ends with the typed cause.
	closed bool
}

// chooseLogin returns the executor, the capabilities and the login choice of a turn of env. Without a login registry the turn runs on
// the program's executor of its name, as before, and the choice is nil. With one, the registry chooses among the logins that can run
// the turn (IMPL-084 D-192 §4): the first in the owner's order, or, for a turn an earlier attempt handed on, the next login of its circle
// after the one it left. A turn that no login can run is not ok; a turn whose circle is closed is not ok with a choice whose closed is set.
func (w *Worker) chooseLogin(ctx context.Context, env ports.Envelope) (ports.CLIExecutor, ports.Capabilities, *loginChoice, bool) {
	if w.cfg.Logins == nil || wire.APIExecutor(env.Executor) {
		exec, ok := w.cfg.Executors[env.Executor]
		caps, probed := w.capsOf(env.Executor)
		return exec, caps, nil, ok && probed
	}
	c := &loginChoice{w: w, ctx: ctx, executor: env.Executor, work: env.Authority != nil && env.Authority.HasWorkGrant(), probes: map[string]loginProbe{}, job: env.JobID}
	c.circle = w.cfg.Logins.Circle(env.JobID, env.Executor)
	var route LoginRoute
	var ok bool
	if len(c.circle.Visited) == 0 {
		route, ok = w.cfg.Logins.Select(env.Executor, c.runs, w.cfg.Now())
	} else {
		route, ok = w.cfg.Logins.SelectAfter(env.Executor, c.circle, c.runs, w.cfg.Now())
		if !ok {
			// Every login the turn has not visited is gone since the switch: the circle is closed, and the turn ends with its cause.
			c.closed = true
			return nil, ports.Capabilities{}, c, false
		}
	}
	if !ok {
		return nil, ports.Capabilities{}, nil, false
	}
	c.route = route
	p := c.probe(route.Login)
	return p.exec, p.caps, c, p.ok
}

// unvisited reports whether the login can run the turn and the turn has not left it yet.
func (c *loginChoice) unvisited(l providerlogins.Login) bool {
	return !slices.Contains(c.circle.Visited, l.ID) && c.runs(l)
}

// runs reports whether the login can run the turn, whether or not an earlier attempt of the turn already left it.
func (c *loginChoice) runs(l providerlogins.Login) bool {
	p := c.probe(l)
	if !p.ok {
		return false
	}
	if !c.work || l.Kind == providerlogins.KindDefault {
		return true
	}
	st := c.w.workCapsOf(c.executor)
	return len(st.caps) > 0 && st.digest == p.caps.BinaryDigest
}

// probe returns the probe of a login, made once per choice. The default login uses the capabilities the host holds from its
// registration, as the turn always has; another login uses the capabilities of its own probe.
func (c *loginChoice) probe(l providerlogins.Login) loginProbe {
	if p, ok := c.probes[l.ID]; ok {
		return p
	}
	p := c.w.probeLogin(c.ctx, l, c.executor)
	c.probes[l.ID] = p
	return p
}

// probeLogin probes the executor of a login. A probe that fails or reports the executor blocked makes the login unable to run turns.
func (w *Worker) probeLogin(ctx context.Context, l providerlogins.Login, executor string) loginProbe {
	exec, ok := w.loginExecutor(l, executor)
	if !ok {
		return loginProbe{}
	}
	current, err := exec.Probe(ctx)
	if err != nil || current.Blocked != "" {
		return loginProbe{}
	}
	if l.Kind == providerlogins.KindDefault {
		// The default login keeps the capabilities the host holds from its registration while it is the login announced; when another
		// login is announced, the held ones are that login's, so the default login answers with its own probe.
		if id := w.announcedLoginID(executor); id == "" || id == l.ID {
			held, probed := w.capsOf(executor)
			return loginProbe{exec: exec, caps: held, ok: probed}
		}
	}
	return loginProbe{exec: exec, caps: current, ok: true}
}

// loginExecutor returns the CLI executor of a login: the one the host configured for it, or for the default login of an executor the
// program's own executor of that name.
func (w *Worker) loginExecutor(l providerlogins.Login, executor string) (ports.CLIExecutor, bool) {
	if w.cfg.LoginExecutor != nil {
		return w.cfg.LoginExecutor(l)
	}
	if l.Kind == providerlogins.KindDefault {
		exec, ok := w.cfg.Executors[executor]
		return exec, ok
	}
	return nil, false
}

// on returns the login the turn runs on; known is false for a computer without a login registry.
func (c *loginChoice) on() (login providerlogins.Login, known bool) {
	if c == nil {
		return providerlogins.Login{}, false
	}
	return c.route.Login, true
}

// capsOf returns the capabilities the probe of the turn's login showed, or held when the computer has no login registry or the login
// has no probe: the passport of a task session names the binary and the version the turn actually ran on.
func (c *loginChoice) capsOf(held ports.Capabilities) ports.Capabilities {
	if c == nil {
		return held
	}
	if p := c.probe(c.route.Login); p.ok {
		return p.caps
	}
	return held
}

// begin counts the turn on its login until the returned function is called.
func (c *loginChoice) begin() func() {
	if c == nil {
		return func() {}
	}
	return c.w.cfg.Logins.Begin(c.route)
}

// report records the outcome of the turn on its login: a typed limit, a login the provider refuses, a network failure, or success.
func (c *loginChoice) report(attemptID string, err error) {
	if c == nil {
		return
	}
	now := c.w.cfg.Now()
	o := OutcomeOf(err, now)
	c.w.cfg.Logins.Report(c.route, attemptID, o, now)
}

// Receipt codes of a turn the provider refused on its login (D-192 item 13).
const (
	// codeLoginSwitched is the no_send of a turn the provider refused before anything happened, while another login can run it now: the
	// Orchestrator offers the turn again at once, and the host gives it to the next login of the owner's order.
	codeLoginSwitched = orch.CodeLoginSwitched
)

// switchOutcome reports whether an outcome is a reason to leave the login (D-192 item 3): a limit, a lost sign-in, a billing refusal or a
// connection failure. An overload is no outcome kind at all, so it never switches.
func switchOutcome(o providerlogins.Outcome) bool {
	switch o.Kind {
	case providerlogins.OutcomeLimited, providerlogins.OutcomeNeedsLogin, providerlogins.OutcomeNeedsBilling, providerlogins.OutcomeTimeout:
		return true
	}
	return false
}

// switchable reports whether the turn that ended with err goes to the next login at once: the provider refused it for a reason to leave the
// login, the adapter read the whole stream and proved that nothing ran ([ports.ErrRefusedBeforeWork]; a reasoning item is no action), it
// holds no task session bound to its login, another login the turn has not visited can run it now, and the login it leaves is recorded in
// the circle of the turn, with the reason it was left for, in the registry file.
func (c *loginChoice) switchable(err error, bound bool) bool {
	if c == nil || err == nil || bound || !errors.Is(err, ports.ErrRefusedBeforeWork) {
		return false
	}
	o := OutcomeOf(err, c.w.cfg.Now())
	if !switchOutcome(o) {
		return false
	}
	if !c.w.cfg.Logins.Available(c.executor, c.route.Login.ID, c.unvisited, c.w.cfg.Now()) {
		return false
	}
	// The handoff is made only when the circle is on disk (IMPL-087 r2 F02): a switch whose record was lost could come back to this login,
	// so the turn ends with its own failure instead.
	return c.w.cfg.Logins.Visit(c.job, c.executor, c.route.Login.ID, providerlogins.OutcomeReason(o))
}

// endCircle drops the circle of the turn's job once the turn ended without a switch, so a later turn of the job starts again from the
// owner's order.
func (c *loginChoice) endCircle() {
	if c != nil {
		c.w.cfg.Logins.EndCircle(c.job, c.executor)
	}
}

// closes reports whether the turn that ended with err closes the circle of logins: the provider refused its login for a reason to leave it,
// and no login the turn has not visited can run it now.
func (c *loginChoice) closes(err error) bool {
	if c == nil || err == nil || !switchOutcome(OutcomeOf(err, c.w.cfg.Now())) {
		return false
	}
	return !c.w.cfg.Logins.Available(c.executor, c.route.Login.ID, c.unvisited, c.w.cfg.Now())
}

// closedCode is the receipt code of a turn whose circle of logins is closed (IMPL-087 F05): every login waits for its limit — the limit code
// with the real earliest reset, which the work holds until and the assistant names; else provider_logins_exhausted with the one action the
// logins wait for (sign in, payment, no answer, confirmation, switched off, or mixed).
func (c *loginChoice) closedCode() string {
	return closedCode(c.w.cfg.Logins, c.executor, c.runs, c.w.cfg.Now())
}

// closedCode is the receipt code of a turn of executor no login can run, read from the logins' states.
func closedCode(logins LoginRoutes, executor string, compatible func(providerlogins.Login) bool, now time.Time) string {
	cause, reset, limited := logins.Exhaustion(executor, compatible, now)
	if limited {
		return (&ports.ProviderLimitError{ResetAt: reset}).Code()
	}
	return orch.LoginsExhaustedCode(cause)
}

// resetAt is the time the turn can run again: the earliest availability of the computer's logins that can run it (IMPL-084 D-192 §5).
func (c *loginChoice) resetAt() time.Time {
	return c.w.cfg.Logins.ResetAt(c.executor, c.runs, c.w.cfg.Now())
}

// loginsBlocked reports whether a turn of executor found no login because every login of the computer waits for the owner: a sign-in, a
// payment, a confirmation or a switch-off (D-192 item 13). The receipt then names the cause, not an executor that is not there.
func (w *Worker) loginsBlocked(executor string) bool {
	if w.cfg.Logins == nil || wire.APIExecutor(executor) {
		return false
	}
	if _, ok := w.cfg.Logins.Announced(executor); ok {
		return false
	}
	_, ok := w.cfg.Logins.Default(executor)
	return ok
}
