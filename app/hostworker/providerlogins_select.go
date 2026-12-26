package hostworker

import (
	"errors"
	"reflect"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/providerlogins"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// unknownLimitRetry is how long a limit whose CLI gave no usable reset time keeps its login limited (IMPL-084 D-192 §5).
const unknownLimitRetry = 15 * time.Minute

// errNoChange ends an Update that has nothing to write; the caller treats it as success.
var errNoChange = errors.New("provider logins: nothing to write")

// Active returns how many live turns run on the login with loginID now.
func (r *LoginRegistry) Active(loginID string) int {
	return r.turns.Active(loginID)
}

// Routes returns the seam the places that start turns use to choose, count and report the logins of this computer.
func (r *LoginRegistry) Routes() LoginRoutes {
	return loginRoutes{reg: r}
}

// loginRoutes implements LoginRoutes over a LoginRegistry. It is a separate type because the registry already has a Report
// that shows the owner the logins of the computer.
type loginRoutes struct {
	reg *LoginRegistry
}

// Select chooses the login for a turn of executor. A default login without a health record counts as ready, so a computer with only
// its default login runs its turns as before, with no trial turn; any other login without a record is unchecked and gets one trial.
// The choice and the trial reservation are written to the registry file; the file is not written when nothing changed.
func (l loginRoutes) Select(executor string, compatible func(providerlogins.Login) bool, now time.Time) (LoginRoute, bool) {
	var route LoginRoute
	var ok bool
	err := l.reg.Update(func(reg *providerlogins.Registry) error {
		defaultReady(reg, executor)
		before := providerlogins.Registry{Health: reg.Health, LastSwitch: reg.LastSwitch, LastChosen: reg.LastChosen}
		sel, next, found := providerlogins.Select(*reg, executor, compatible, now)
		if !found {
			return errNoChange
		}
		route, ok = LoginRoute{Login: sel.Login, Trial: sel.Trial, Limited: sel.Limited}, true
		if reflect.DeepEqual(before, providerlogins.Registry{Health: next.Health, LastSwitch: next.LastSwitch, LastChosen: next.LastChosen}) {
			return errNoChange
		}
		*reg = next
		return nil
	})
	return route, ok && (err == nil || errors.Is(err, errNoChange))
}

// defaultReady records a default login of executor without a health record as ready: a computer with only its default login runs as
// before, with no trial.
func defaultReady(reg *providerlogins.Registry, executor string) {
	for _, login := range reg.Logins {
		if _, known := reg.Health[login.ID]; !known && login.Executor == executor && login.Kind == providerlogins.KindDefault {
			reg.Health[login.ID] = providerlogins.Health{Generation: login.Generation, State: providerlogins.StateReady}
		}
	}
}

// SessionRoutes returns the seam the interactive sessions of this computer use to choose, hold and report their logins.
func (r *LoginRegistry) SessionRoutes() SessionLogins {
	return loginRoutes{reg: r}
}

// SelectFor chooses the login of a new pane of executor, with its trial held by owner; the choice is written to the registry file, and ok
// is false when it could not be.
func (l loginRoutes) SelectFor(executor, owner, from string, compatible func(providerlogins.Login) bool, now time.Time) (LoginRoute, bool) {
	var route LoginRoute
	var ok bool
	err := l.reg.Update(func(reg *providerlogins.Registry) error {
		defaultReady(reg, executor)
		sel, next, found := providerlogins.SelectFor(*reg, executor, owner, from, compatible, now)
		if !found {
			return errNoChange
		}
		route, ok = LoginRoute{Login: sel.Login, Trial: sel.Trial, Limited: sel.Limited, Owner: owner}, true
		*reg = next
		return nil
	})
	return route, ok && (err == nil || errors.Is(err, errNoChange))
}

// SelectAfterFor chooses the next login of the circle of a pane's start, with its trial held by owner; the choice is written to the
// registry file.
func (l loginRoutes) SelectAfterFor(executor, owner string, circle providerlogins.Circle, compatible func(providerlogins.Login) bool, now time.Time) (LoginRoute, bool) {
	var route LoginRoute
	var ok bool
	err := l.reg.Update(func(reg *providerlogins.Registry) error {
		if len(circle.Visited) == 0 {
			return errNoChange
		}
		defaultReady(reg, executor)
		after := circle.Visited[len(circle.Visited)-1]
		sel, next, found := providerlogins.SelectAfterFor(*reg, executor, owner, after, circle.Visited, circle.Reason, compatible, now)
		if !found {
			return errNoChange
		}
		route, ok = LoginRoute{Login: sel.Login, Trial: sel.Trial, Owner: owner}, true
		*reg = next
		return nil
	})
	return route, ok && (err == nil || errors.Is(err, errNoChange))
}

// ReleaseTrial releases the trial route.Owner holds on the login of route. released is false with no error when there was nothing to
// release (released already, another owner or generation); an error means the registry file could not be written and the trial is still
// held: the caller keeps the release to try again (code review R4).
func (l loginRoutes) ReleaseTrial(route LoginRoute) (released bool, err error) {
	err = l.reg.Update(func(reg *providerlogins.Registry) error {
		next, ok := providerlogins.ReleaseTrial(*reg, route.Login.ID, route.Login.Generation, route.Owner)
		if !ok {
			return errNoChange
		}
		*reg, released = next, true
		return nil
	})
	if errors.Is(err, errNoChange) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return released, nil
}

// ReleaseTrialsExcept releases the trials of the panes a host lost between their choice and its record; an error is a registry file that
// was not written, and the caller tries again (code review R4).
func (l loginRoutes) ReleaseTrialsExcept(prefix string, keep map[string]bool) error {
	err := l.reg.Update(func(reg *providerlogins.Registry) error {
		next, ok := providerlogins.ReleaseTrialsExcept(*reg, prefix, keep)
		if !ok {
			return errNoChange
		}
		*reg = next
		return nil
	})
	if errors.Is(err, errNoChange) {
		return nil
	}
	return err
}

// MarkBindingChanged sets the command login waiting for the owner's confirmation for reason.
func (l loginRoutes) MarkBindingChanged(login providerlogins.Login, reason string) error {
	now := l.reg.cfg.Now()
	err := l.reg.Update(func(reg *providerlogins.Registry) error {
		next, ok := providerlogins.MarkBindingChanged(*reg, login.ID, login.Generation, reason, now)
		if !ok {
			return errNoChange
		}
		*reg = next
		return nil
	})
	if errors.Is(err, errNoChange) {
		return nil
	}
	return err
}

// Announced is the login whose capabilities the host announces for executor, from the registry as it stands.
func (l loginRoutes) Announced(executor string) (providerlogins.Login, bool) {
	return providerlogins.Announced(l.reg.Snapshot(), executor)
}

// Login returns the login with id.
func (l loginRoutes) Login(id string) (providerlogins.Login, bool) {
	return l.reg.Login(id)
}

// Default returns the default login of executor.
func (l loginRoutes) Default(executor string) (providerlogins.Login, bool) {
	for _, login := range l.reg.Logins(executor) {
		if login.Kind == providerlogins.KindDefault {
			return login, true
		}
	}
	return providerlogins.Login{}, false
}

// Usable reports whether a conversation on the login with id at generation may go on there at now.
func (l loginRoutes) Usable(id string, generation int64, now time.Time) bool {
	return providerlogins.Usable(l.reg.Snapshot(), id, generation, now)
}

// UseLive records the login the live loop of executor runs on; the report marks it.
func (l loginRoutes) UseLive(executor, loginID string) {
	l.reg.SetLive(executor, loginID)
}

// SelectAfter chooses the login a turn goes on to after the login after left it, in the owner's order going round, never a visited one.
// The choice and the trial reservation are written to the registry file.
func (l loginRoutes) SelectAfter(executor string, circle providerlogins.Circle, compatible func(providerlogins.Login) bool, now time.Time) (LoginRoute, bool) {
	var route LoginRoute
	var ok bool
	err := l.reg.Update(func(reg *providerlogins.Registry) error {
		if len(circle.Visited) == 0 {
			return errNoChange
		}
		after := circle.Visited[len(circle.Visited)-1]
		sel, next, found := providerlogins.SelectAfter(*reg, executor, after, circle.Visited, circle.Reason, compatible, now)
		if !found {
			return errNoChange
		}
		route, ok = LoginRoute{Login: sel.Login, Trial: sel.Trial}, true
		*reg = next
		return nil
	})
	return route, ok && (err == nil || errors.Is(err, errNoChange))
}

// Circle returns the circle of a turn of job on executor, from the registry file.
func (l loginRoutes) Circle(job, executor string) providerlogins.Circle {
	return providerlogins.CircleOf(l.reg.Snapshot(), job, executor)
}

// errCircleFull ends an Update whose new circle finds every place held by a turn under way.
var errCircleFull = errors.New("provider logins: every circle belongs to a turn under way")

// Visit records in the registry file that a turn of job on executor left the login with id for reason. It reports whether the record is on
// disk: a circle that could not be written, or a new circle while every place is held by a turn under way, is not, and the turn is not
// switched (IMPL-087 r2 F02).
func (l loginRoutes) Visit(job, executor, id, reason string) bool {
	now := l.reg.cfg.Now()
	err := l.reg.Update(func(reg *providerlogins.Registry) error {
		next, ok := providerlogins.Visit(*reg, job, executor, id, reason, now)
		if !ok {
			return errCircleFull
		}
		*reg = next
		return nil
	})
	switch {
	case errors.Is(err, errCircleFull):
		l.reg.cfg.Log.Warn("provider login circle is not recorded; every circle belongs to a turn under way")
		return false
	case err != nil:
		l.reg.cfg.Log.Warn("provider login circle is not recorded; the registry file cannot be written")
		return false
	}
	return true
}

// EndCircle drops the circle of job on executor from the registry file; nothing is written when there is none.
func (l loginRoutes) EndCircle(job, executor string) {
	err := l.reg.Update(func(reg *providerlogins.Registry) error {
		if _, ok := reg.Circles[providerlogins.CircleKey(job, executor)]; !ok {
			return errNoChange
		}
		*reg = providerlogins.EndCircle(*reg, job, executor)
		return nil
	})
	if err != nil && !errors.Is(err, errNoChange) {
		l.reg.cfg.Log.Warn("provider login circle is not dropped; the registry file cannot be written")
	}
}

// Exhaustion is why no compatible login of executor can run a turn now, from the registry as it stands.
func (l loginRoutes) Exhaustion(executor string, compatible func(providerlogins.Login) bool, now time.Time) (string, time.Time, bool) {
	return providerlogins.Exhaustion(l.reg.Snapshot(), executor, compatible, now)
}

// Available reports whether a turn of executor could start now on a compatible login other than except, from the registry as it stands.
func (l loginRoutes) Available(executor, except string, compatible func(providerlogins.Login) bool, now time.Time) bool {
	return providerlogins.Available(l.reg.Snapshot(), executor, except, compatible, now)
}

// AwaitsSignIn reports whether a compatible login of executor waits only for the person's new sign-in, from the registry as it stands.
func (l loginRoutes) AwaitsSignIn(executor string, compatible func(providerlogins.Login) bool, now time.Time) bool {
	return providerlogins.AwaitsSignIn(l.reg.Snapshot(), executor, compatible, now)
}

// ResetAt is the earliest time a turn of executor can start again, from the compatible logins of the registry as it stands.
func (l loginRoutes) ResetAt(executor string, compatible func(providerlogins.Login) bool, now time.Time) time.Time {
	return providerlogins.ResetAt(l.reg.Snapshot(), executor, compatible, now)
}

// Begin counts a live turn on the login of route until the returned function is called, which releases the count once.
func (l loginRoutes) Begin(route LoginRoute) func() {
	return l.reg.turns.Begin(route.Login.ID)
}

// Report records the terminal outcome of one attempt on the login of route. The attempt ID is written with the outcome, so a
// repeated report of the same attempt changes nothing, also after a restart.
func (l loginRoutes) Report(route LoginRoute, attemptID string, outcome providerlogins.Outcome, now time.Time) {
	if err := l.Record(route, attemptID, outcome, now); err != nil {
		l.reg.cfg.Log.Warn("provider login outcome is not recorded; the registry file cannot be written")
	}
}

// Record records the terminal outcome of one attempt on the login of route, as Report does, and returns the failure to write the registry
// file. An outcome of a route with an owner releases only that owner's trial.
func (l loginRoutes) Record(route LoginRoute, attemptID string, outcome providerlogins.Outcome, now time.Time) error {
	err := l.reg.Update(func(reg *providerlogins.Registry) error {
		if attemptID == "" {
			return errNoChange
		}
		next, _ := providerlogins.ApplyOutcomeFor(*reg, route.Login.ID, route.Login.Generation, attemptID, route.Owner, outcome, now)
		*reg = next
		return nil
	})
	if errors.Is(err, errNoChange) {
		return nil
	}
	return err
}

// OutcomeOf is the outcome the host records for a terminal attempt on a login: a typed limit, a login the provider no longer
// accepts, a billing refusal or a network failure the server did not retry, or success when the turn ended without an error. An
// error without a type records the unknown outcome, which changes no health. A limit without a usable reset keeps its login
// limited for unknownLimitRetry.
func OutcomeOf(err error, now time.Time) providerlogins.Outcome {
	if err == nil {
		return providerlogins.Outcome{Kind: providerlogins.OutcomeSuccess}
	}
	if limit, ok := errors.AsType[*ports.ProviderLimitError](err); ok {
		return limitedOutcome(limit.ResetAt, now, ports.ProviderLimitCode)
	}
	if failure, ok := errors.AsType[*ports.ProviderFailure](err); ok {
		switch failure.Kind {
		case ports.ErrorKindRateLimit:
			return limitedOutcome(time.Time{}, now, string(failure.Kind))
		case ports.ErrorKindAuthLost:
			return providerlogins.Outcome{Kind: providerlogins.OutcomeNeedsLogin, Reason: string(failure.Kind)}
		case ports.ErrorKindBilling:
			return providerlogins.Outcome{Kind: providerlogins.OutcomeNeedsBilling, Reason: string(failure.Kind)}
		case ports.ErrorKindProviderNetwork:
			return providerlogins.Outcome{Kind: providerlogins.OutcomeTimeout, Reason: string(failure.Kind)}
		}
	}
	return providerlogins.Outcome{Kind: providerlogins.OutcomeUnknown}
}

// limitedOutcome is a limit that lasts until the reset, or unknownLimitRetry when the reset is missing or not after now.
func limitedOutcome(reset, now time.Time, reason string) providerlogins.Outcome {
	until := reset
	if until.IsZero() || !until.After(now) {
		until = now.Add(unknownLimitRetry)
	}
	return providerlogins.Outcome{Kind: providerlogins.OutcomeLimited, Until: until, Reason: reason}
}

// passportLoginReason judges the login a task passport was written under against the login a turn would run on now: an empty reason
// means the same login at the same generation. A passport without a login ID is login_unknown (IMPL-084 D-192 M3): a passport written
// before the logins existed is never taken as the default login by guess.
func passportLoginReason(passportLoginID string, passportGeneration int64, login providerlogins.Login) string {
	switch {
	case passportLoginID == "":
		return "login_unknown"
	case passportLoginID != login.ID || passportGeneration != login.Generation:
		return "login_changed"
	}
	return ""
}
