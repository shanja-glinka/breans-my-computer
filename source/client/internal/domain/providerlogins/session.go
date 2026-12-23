package providerlogins

import (
	"strings"
	"time"
)

// Interactive sessions of the computer (IMPL-087 sessions v1, D-192 item 13): a session chooses its login once, when its pane starts,
// and keeps it until the pane stops. The functions here are the registry side of that choice: a trial reserved for its owner, released
// only by that owner, and the mark of a login whose profile did not match what its probe named.

// SelectFor is [Select] for the new pane of an interactive session: a trial it reserves is held by owner (see [Health.TrialOwner]). The
// pane replaces the session that ran on the login from (empty for none): when the choice is another login, the switch is recorded as the
// executor's last switch from that login, with the reason it was left, and the choice becomes the executor's last one. A session that
// replaces none records no switch, so the turns of the executor keep their own record.
func SelectFor(reg Registry, executor, owner, from string, compatible func(Login) bool, now time.Time) (Selection, Registry, bool) {
	sel, next, ok := choose(reg, executor, compatible, now)
	if !ok {
		return sel, next, ok
	}
	holdTrial(&next, sel, owner)
	recordSessionSwitch(&next, executor, from, sel.Login.ID, "", now)
	return sel, next, ok
}

// SelectAfterFor is [SelectAfter] for the new pane of an interactive session: the pane goes on to the next login of the owner's order after
// the login after, which it left for reason before its CLI started; a trial it reserves there is held by owner, and the switch from after is
// recorded with reason (or the reason read from the login's state when reason is empty).
func SelectAfterFor(reg Registry, executor, owner, after string, visited []string, reason string, compatible func(Login) bool, now time.Time) (Selection, Registry, bool) {
	sel, next, ok := chooseAfter(reg, executor, after, visited, compatible, now)
	if !ok {
		return sel, next, ok
	}
	holdTrial(&next, sel, owner)
	recordSessionSwitch(&next, executor, after, sel.Login.ID, reason, now)
	return sel, next, ok
}

// holdTrial names owner as the holder of the trial sel reserved, if it reserved one.
func holdTrial(reg *Registry, sel Selection, owner string) {
	if !sel.Trial {
		return
	}
	h := reg.Health[sel.Login.ID]
	h.TrialOwner = owner
	reg.Health[sel.Login.ID] = h
}

// recordSessionSwitch records that a session pane left the login from for the login to at now: the executor's last switch, with reason or,
// when it is empty, the reason the login's state gives ([SwitchReason]); to becomes the executor's last choice. Nothing is recorded when from
// is empty or the same login.
func recordSessionSwitch(reg *Registry, executor, from, to, reason string, now time.Time) {
	if from == "" || from == to {
		return
	}
	if reason == "" {
		reason = SwitchReason(*reg, from, now)
	}
	reg.LastSwitch[executor] = Switch{From: from, To: to, Reason: reason, At: now}
	reg.LastChosen[executor] = to
}

// ReleaseTrial returns the registry without the trial reservation of the login with id, when owner holds it under generation. ok is
// false, and the registry is returned unchanged, when the login is gone, its generation changed, no trial is reserved, or another owner
// holds it. An empty owner releases nothing. The input registry is not changed.
func ReleaseTrial(reg Registry, id string, generation int64, owner string) (Registry, bool) {
	i := indexOf(reg.Logins, id)
	if owner == "" || i < 0 || reg.Logins[i].Generation != generation {
		return reg, false
	}
	h, known := reg.Health[id]
	if !known || h.Generation != generation || !h.TrialReserved || h.TrialOwner != owner {
		return reg, false
	}
	next := reg.clone()
	h.TrialReserved, h.TrialOwner = false, ""
	next.Health[id] = h
	return next, true
}

// ReleaseTrialsExcept returns the registry without every trial reservation whose owner starts with prefix and is not in keep: the trials of
// interactive sessions a host lost between the choice and its record (a crash). ok is false when nothing changed. The input registry is not
// changed.
func ReleaseTrialsExcept(reg Registry, prefix string, keep map[string]bool) (Registry, bool) {
	if prefix == "" {
		return reg, false
	}
	var next Registry
	changed := false
	for id, h := range reg.Health {
		if !h.TrialReserved || !strings.HasPrefix(h.TrialOwner, prefix) || keep[h.TrialOwner] {
			continue
		}
		if !changed {
			next, changed = reg.clone(), true
		}
		h.TrialReserved, h.TrialOwner = false, ""
		next.Health[id] = h
	}
	if !changed {
		return reg, false
	}
	return next, true
}

// MarkBindingChanged returns the registry with the command login with id at generation waiting for the owner to confirm it
// ([StateNeedsConfirm]) for reason: what the login runs did not keep its profile where its probe named it. The default login has no binding
// to confirm and is never marked. ok is false when the login is gone, not a command, or of another generation. The input registry is not
// changed.
func MarkBindingChanged(reg Registry, id string, generation int64, reason string, now time.Time) (Registry, bool) {
	i := indexOf(reg.Logins, id)
	if i < 0 || reg.Logins[i].Kind != KindCommand || reg.Logins[i].Generation != generation {
		return reg, false
	}
	next := reg.clone()
	next.Health[id] = Health{Generation: generation, State: StateNeedsConfirm, Reason: reason, ObservedAt: now}
	return next, true
}

// SameDigest reports whether the SHA-256 a login binding keeps (bare hex) and the digest a probe of the executable reports (sha256:<hex>)
// name the same content. Both forms are accepted on either side and compared in lower case; an empty or malformed digest matches nothing.
func SameDigest(binding, probed string) bool {
	a, b := bareDigest(binding), bareDigest(probed)
	return a != "" && a == b
}

// bareDigest is the lower-case hex of a SHA-256 digest with or without its "sha256:" prefix, "" when it is not 64 hex digits.
func bareDigest(d string) string {
	d = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(d), "sha256:"))
	if len(d) != 64 {
		return ""
	}
	for _, r := range d {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return ""
		}
	}
	return d
}

// Refusal causes: why an interactive session of the computer ended on its login, the words after "login_refused:" a refused input carries.
// A limit is not one of them: it is "provider_limit:<moment>", as a turn names it.
const (
	// RefusalNeedsLogin means the provider refused the login itself: the owner signs in again.
	RefusalNeedsLogin = "needs_login"
	// RefusalNeedsBilling means the provider refused the login for its payment.
	RefusalNeedsBilling = "needs_billing"
	// RefusalProfileMismatch means the CLI of a command login wrote its journal outside the folder its probe named: the owner confirms the
	// command again.
	RefusalProfileMismatch = "profile_mismatch"
	// RefusalJournalMissing means the CLI wrote no journal of the session where it was expected: nothing proves where its profile is.
	RefusalJournalMissing = "journal_missing"
	// RefusalDefaultJournalMissing means the program's own CLI (the default login) wrote no journal of the session where it keeps its
	// journals: the session stops; there is no command for the owner to confirm.
	RefusalDefaultJournalMissing = "default_journal_missing"
)

// RefusedPrefix starts the reason of an input or a session a refusal of its login ended.
const RefusedPrefix = "login_refused:"

// ValidRefusal reports whether c is one of the Refusal causes.
func ValidRefusal(c string) bool {
	switch c {
	case RefusalNeedsLogin, RefusalNeedsBilling, RefusalProfileMismatch, RefusalJournalMissing, RefusalDefaultJournalMissing:
		return true
	}
	return false
}
