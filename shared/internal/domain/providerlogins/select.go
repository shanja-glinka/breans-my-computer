package providerlogins

import (
	"slices"
	"time"
)

// minReset is the shortest pause a turn waits for when every compatible login is unavailable.
const minReset = 2 * time.Minute

// Selection is the login a turn starts on. Trial is true when the turn is the reserved trial of an unchecked login. Limited is
// true when no ready or unchecked login is compatible and the turn starts on the compatible login with the earliest reset:
// the CLI then answers with the real limit, and the reset it reports is the one the host records.
type Selection struct {
	Login   Login
	Trial   bool
	Limited bool
}

// Select chooses the login for a turn of executor among the compatible enabled logins, in priority order. When the login chosen is not
// the one the last choice for the executor named, the change is recorded as the executor's last switch, with the reason the earlier login
// was left (see [SwitchReason]). It takes the first
// one that is ready, or unchecked with no trial reserved; an unchecked login gets its trial reserved in the returned registry.
// When none of those exists, it tries the first compatible enabled login that needs sign-in again, without reserving it.
// Otherwise it takes the compatible login with the earliest until among the limited and failing ones and sets
// Limited. ok is false when no compatible enabled login exists. A nil compatible accepts every login. A ready login whose
// until has passed is written back as ready in the returned registry. The input registry is not changed.
func Select(reg Registry, executor string, compatible func(Login) bool, now time.Time) (Selection, Registry, bool) {
	sel, next, ok := choose(reg, executor, compatible, now)
	if ok {
		recordChoice(&next, executor, sel.Login.ID, now)
	}
	return sel, next, ok
}

// choose is the choice of Select before it is recorded as the last one.
func choose(reg Registry, executor string, compatible func(Login) bool, now time.Time) (Selection, Registry, bool) {
	next := reg.clone()
	var unchecked, needsLogin, fallback *Login
	var fallbackUntil time.Time
	for _, l := range reg.Logins {
		if l.Executor != executor || !l.Enabled || (compatible != nil && !compatible(l)) {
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
			if !h.TrialReserved && unchecked == nil {
				unchecked = &l
			}
		case StateNeedsLogin:
			if needsLogin == nil {
				needsLogin = &l
			}
		case StateLimited, StateFailing:
			if fallback == nil || h.Until.Before(fallbackUntil) {
				login := l
				fallback = &login
				fallbackUntil = h.Until
			}
		}
	}
	if unchecked != nil {
		h := healthOf(reg, *unchecked)
		h.TrialReserved = true
		next.Health[unchecked.ID] = h
		return Selection{Login: *unchecked, Trial: true}, next, true
	}
	if needsLogin != nil {
		return Selection{Login: *needsLogin}, next, true
	}
	if fallback != nil {
		return Selection{Login: *fallback, Limited: true}, next, true
	}
	return Selection{}, next, false
}

// Available reports whether a turn of executor could start now on a compatible enabled login other than except: one that is ready, or
// unchecked with no trial reserved. A limited or failing login whose until has come is ready. It is what decides whether a turn the
// provider refused before anything happened is handed to the next login at once, or the circle of logins is closed (D-192 item 13). A nil
// compatible accepts every login.
func Available(reg Registry, executor, except string, compatible func(Login) bool, now time.Time) bool {
	for _, l := range reg.Logins {
		if l.Executor != executor || l.ID == except || !l.Enabled || (compatible != nil && !compatible(l)) {
			continue
		}
		h := healthOf(reg, l)
		switch effectiveState(h, now) {
		case StateReady:
			return true
		case StateUnchecked:
			if !h.TrialReserved {
				return true
			}
		}
	}
	return false
}

// AwaitsSignIn reports whether the provider refused the sign-in of a compatible enabled login of executor. The person repairs it outside
// Breans, so only a turn finds out that it works again: a turn may be tried there when no login is available (see [Select]).
func AwaitsSignIn(reg Registry, executor string, compatible func(Login) bool, now time.Time) bool {
	return slices.ContainsFunc(reg.Logins, func(l Login) bool {
		return l.Executor == executor && l.Enabled && (compatible == nil || compatible(l)) && effectiveState(healthOf(reg, l), now) == StateNeedsLogin
	})
}

// ResetAt is the earliest time a turn of executor can start again: the earliest availability of the compatible enabled logins, at
// least one second after now. A ready login or an unchecked one without a reserved trial is available now; a limited or failing login
// is available at its until; the other states are not counted. The result is rounded up to the whole second, so the person reads the
// real reset (IMPL-087 F05). When no login is counted, it is two minutes after now.
func ResetAt(reg Registry, executor string, compatible func(Login) bool, now time.Time) time.Time {
	floor := now.Add(time.Second)
	var earliest time.Time
	found := false
	for _, l := range reg.Logins {
		if l.Executor != executor || !l.Enabled || (compatible != nil && !compatible(l)) {
			continue
		}
		h := healthOf(reg, l)
		var avail time.Time
		switch effectiveState(h, now) {
		case StateReady:
			avail = now
		case StateUnchecked:
			if h.TrialReserved {
				continue
			}
			avail = now
		case StateLimited, StateFailing:
			avail = h.Until
		default:
			continue
		}
		if !found || avail.Before(earliest) {
			earliest = avail
			found = true
		}
	}
	if !found {
		return roundUpSecond(now.Add(minReset))
	}
	if earliest.Before(floor) {
		return roundUpSecond(floor)
	}
	return roundUpSecond(earliest)
}

// roundUpSecond returns t rounded up to the whole second.
func roundUpSecond(t time.Time) time.Time {
	if t.Nanosecond() == 0 {
		return t
	}
	return t.Truncate(time.Second).Add(time.Second)
}

// Usable reports whether a conversation already running on the login with id at generation may go on there at now: the login exists
// at that generation, is enabled, and is ready or unchecked. A limited or failing login whose until has come is ready again.
func Usable(reg Registry, id string, generation int64, now time.Time) bool {
	i := indexOf(reg.Logins, id)
	if i < 0 || reg.Logins[i].Generation != generation || !reg.Logins[i].Enabled {
		return false
	}
	switch effectiveState(healthOf(reg, reg.Logins[i]), now) {
	case StateReady, StateUnchecked:
		return true
	}
	return false
}

// Switch reasons, the words the owner sees for why the turns changed login.
const (
	// ReasonLimit means the earlier login reached its usage limit.
	ReasonLimit = "limit"
	// ReasonNeedsLogin means the earlier login needs the owner to sign in again.
	ReasonNeedsLogin = "needs_login"
	// ReasonNeedsBilling means the provider refused the earlier login for billing.
	ReasonNeedsBilling = "needs_billing"
	// ReasonTimeout means the provider connection of the earlier login kept failing.
	ReasonTimeout = "timeout"
	// ReasonNeedsConfirm means the earlier login waits for the owner to confirm a changed binding.
	ReasonNeedsConfirm = "needs_confirm"
	// ReasonDisabled means the owner switched the earlier login off.
	ReasonDisabled = "disabled"
	// ReasonRemoved means the owner removed the earlier login.
	ReasonRemoved = "removed"
	// ReasonPriority means the earlier login could have run, and the owner's order or a login that is ready again put another first.
	ReasonPriority = "priority"
)

// recordChoice notes that a turn of executor was given to the login with id. The first choice of an executor only remembers it; a choice
// that differs from the remembered one becomes the executor's last switch, dated now, with the reason the earlier login was left.
func recordChoice(reg *Registry, executor, id string, now time.Time) {
	from, known := reg.LastChosen[executor]
	if known && from == id {
		return
	}
	if known {
		reg.LastSwitch[executor] = Switch{From: from, To: id, Reason: SwitchReason(*reg, from, now), At: now}
	}
	reg.LastChosen[executor] = id
}

// SwitchReason is why the turns left the login with id at now, read from that login's own state: its health when it is enabled, else that
// the owner switched it off or removed it. A login that could still run is left because of the owner's order.
func SwitchReason(reg Registry, id string, now time.Time) string {
	i := indexOf(reg.Logins, id)
	switch {
	case i < 0:
		return ReasonRemoved
	case !reg.Logins[i].Enabled:
		return ReasonDisabled
	}
	switch effectiveState(healthOf(reg, reg.Logins[i]), now) {
	case StateLimited:
		return ReasonLimit
	case StateFailing:
		return ReasonTimeout
	case StateNeedsLogin:
		return ReasonNeedsLogin
	case StateNeedsBilling:
		return ReasonNeedsBilling
	case StateNeedsConfirm:
		return ReasonNeedsConfirm
	}
	return ReasonPriority
}
