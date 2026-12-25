package providerlogins

import (
	"slices"
	"time"
)

// MaxCircles is the most circles of logins a registry keeps. Past it the oldest idle circle is dropped; an open circle never is, so a new
// circle that finds no idle one to drop is refused (IMPL-087 r2 F02).
const MaxCircles = 64

// circleTTL is how long a circle of logins is kept after its last visit: a turn under way never waits that long.
const circleTTL = 24 * time.Hour

// circleIdle is how long after its last visit a circle counts as closed for the bound of [MaxCircles]: a switched turn is offered again at
// once, so a circle not visited for an hour belongs to a job that ended without dropping it (cancelled, or ended by the Orchestrator).
const circleIdle = time.Hour

// Circle is the circle of logins of one turn under way: the logins it already left, in the order it left them, and the time of the
// last visit. The last visited login is where the circle goes on from (D-192 item 13).
type Circle struct {
	Visited []string
	// Reason is the switch reason (a Reason word) the last visited login was left for, so the switch the next login records names the real
	// failure even when the login's health did not change on one refusal.
	Reason string `json:",omitempty"`
	At     time.Time
}

// Causes of a closed circle of logins, the words the receipt carries after provider_logins_exhausted: (IMPL-087 F05).
const (
	// CauseNeedsLogin means every login waits for the owner to sign in again.
	CauseNeedsLogin = "needs_login"
	// CauseNeedsBilling means the provider refused every login for its payment.
	CauseNeedsBilling = "needs_billing"
	// CauseNoAnswer means the provider did not answer on any login.
	CauseNoAnswer = "no_answer"
	// CauseNeedsConfirm means every login waits for the owner to confirm a changed program.
	CauseNeedsConfirm = "needs_confirm"
	// CauseDisabled means the owner switched every login off.
	CauseDisabled = "disabled"
	// CauseMixed means the logins wait for different actions of the owner.
	CauseMixed = "mixed"
)

// ValidCause reports whether c is one of the Cause words a closed circle of logins names.
func ValidCause(c string) bool {
	switch c {
	case CauseNeedsLogin, CauseNeedsBilling, CauseNoAnswer, CauseNeedsConfirm, CauseDisabled, CauseMixed:
		return true
	}
	return false
}

// CircleKey is the key of the circle of a job's turn on executor.
func CircleKey(job, executor string) string { return job + "/" + executor }

// CircleOf returns the circle of the turn of job on executor: the logins it already left, in the order it left them.
func CircleOf(reg Registry, job, executor string) Circle {
	c := reg.Circles[CircleKey(job, executor)]
	c.Visited = slices.Clone(c.Visited)
	return c
}

// OutcomeReason is the switch reason of a login left for the outcome o, "" for an outcome that is no reason to leave it.
func OutcomeReason(o Outcome) string {
	switch o.Kind {
	case OutcomeLimited:
		return ReasonLimit
	case OutcomeNeedsLogin:
		return ReasonNeedsLogin
	case OutcomeNeedsBilling:
		return ReasonNeedsBilling
	case OutcomeTimeout:
		return ReasonTimeout
	}
	return ""
}

// Visit returns the registry with the login id, left for reason, added to the circle of job on executor at now. Circles older than a day are
// dropped, and past [MaxCircles] the oldest idle one; an open circle (visited within [circleIdle]) is never dropped for another. ok is false
// when the circle of job is new and every place is held by an open circle: the registry is returned unchanged, and the caller does not
// switch the turn. The input registry is not changed.
func Visit(reg Registry, job, executor, id, reason string, now time.Time) (Registry, bool) {
	next := reg.clone()
	for k, c := range next.Circles {
		if now.Sub(c.At) > circleTTL {
			delete(next.Circles, k)
		}
	}
	key := CircleKey(job, executor)
	c := next.Circles[key]
	if !slices.Contains(c.Visited, id) {
		c.Visited = append(c.Visited, id)
	}
	c.At, c.Reason = now, reason
	next.Circles[key] = c
	for len(next.Circles) > MaxCircles {
		oldest := ""
		for k, other := range next.Circles {
			if k != key && now.Sub(other.At) > circleIdle && (oldest == "" || other.At.Before(next.Circles[oldest].At)) {
				oldest = k
			}
		}
		if oldest == "" {
			// Every other circle belongs to a turn under way: none is dropped, and the new circle is not recorded.
			return reg, false
		}
		delete(next.Circles, oldest)
	}
	return next, true
}

// EndCircle returns the registry without the circle of job on executor. The input registry is not changed.
func EndCircle(reg Registry, job, executor string) Registry {
	if _, ok := reg.Circles[CircleKey(job, executor)]; !ok {
		return reg
	}
	next := reg.clone()
	delete(next.Circles, CircleKey(job, executor))
	return next
}

// SelectAfter chooses the login a turn goes on to after the login after left it: the next enabled compatible login in the owner's order
// after it, going round past the end, that the turn has not visited and that is ready, or unchecked with no trial reserved. A login before
// after that became ready again does not jump the circle: it comes when the circle reaches it. A visited login is never chosen again. ok
// is false when no such login is left: the circle is closed. The choice is recorded as with [Select]; a switch away from after records reason
// when it is set, the failure the turn left it for.
func SelectAfter(reg Registry, executor, after string, visited []string, reason string, compatible func(Login) bool, now time.Time) (Selection, Registry, bool) {
	sel, next, ok := chooseAfter(reg, executor, after, visited, compatible, now)
	if ok {
		recordAfter(&next, executor, after, sel.Login.ID, reason, now)
	}
	return sel, next, ok
}

// chooseAfter is the choice of SelectAfter before it is recorded as the last one.
func chooseAfter(reg Registry, executor, after string, visited []string, compatible func(Login) bool, now time.Time) (Selection, Registry, bool) {
	next := reg.clone()
	var ring []Login
	start := -1
	for _, l := range reg.Logins {
		if l.Executor != executor {
			continue
		}
		if l.ID == after {
			start = len(ring)
		}
		ring = append(ring, l)
	}
	for k := 1; k <= len(ring); k++ {
		l := ring[(start+k+len(ring))%len(ring)]
		if l.ID == after || slices.Contains(visited, l.ID) || !l.Enabled || (compatible != nil && !compatible(l)) {
			continue
		}
		h := healthOf(reg, l)
		switch effectiveState(h, now) {
		case StateReady:
			if h.State == StateLimited || h.State == StateFailing {
				next.Health[l.ID] = Health{Generation: l.Generation, State: StateReady, ObservedAt: h.ObservedAt}
			}
			return Selection{Login: l}, next, true
		case StateUnchecked:
			if h.TrialReserved {
				continue
			}
			h.TrialReserved = true
			next.Health[l.ID] = h
			return Selection{Login: l, Trial: true}, next, true
		}
	}
	return Selection{}, reg, false
}

// recordAfter records the choice of id after the login after was left for reason: the switch names reason when the last choice was after.
func recordAfter(reg *Registry, executor, after, id, reason string, now time.Time) {
	recordChoice(reg, executor, id, now)
	if sw, ok := reg.LastSwitch[executor]; ok && reason != "" && sw.From == after && sw.To == id && sw.At.Equal(now) {
		sw.Reason = reason
		reg.LastSwitch[executor] = sw
	}
}

// Exhaustion is why no login of executor can run a turn now. limited is true when every enabled compatible login waits for its limit:
// reset is then the earliest until among them. Otherwise cause is one of the Cause words: the one action every login that cannot run
// waits for, [CauseDisabled] when no login is enabled, and [CauseMixed] when they wait for different actions. A nil compatible
// accepts every login.
func Exhaustion(reg Registry, executor string, compatible func(Login) bool, now time.Time) (cause string, reset time.Time, limited bool) {
	causes := map[string]bool{}
	enabled, limits := 0, 0
	for _, l := range reg.Logins {
		if l.Executor != executor || !l.Enabled || (compatible != nil && !compatible(l)) {
			continue
		}
		enabled++
		h := healthOf(reg, l)
		switch effectiveState(h, now) {
		case StateLimited:
			limits++
			if reset.IsZero() || h.Until.Before(reset) {
				reset = h.Until
			}
			causes["limit"] = true
		case StateFailing:
			causes[CauseNoAnswer] = true
		case StateNeedsLogin:
			causes[CauseNeedsLogin] = true
		case StateNeedsBilling:
			causes[CauseNeedsBilling] = true
		case StateNeedsConfirm:
			causes[CauseNeedsConfirm] = true
		}
	}
	switch {
	case enabled == 0:
		return CauseDisabled, time.Time{}, false
	case limits == enabled:
		return "", roundUpSecond(reset), true
	case len(causes) == 1:
		for c := range causes {
			if c != "limit" {
				return c, time.Time{}, false
			}
		}
	}
	return CauseMixed, time.Time{}, false
}
