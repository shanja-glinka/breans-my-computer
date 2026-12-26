package hostworker

import (
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/providerlogins"
)

// LoginRoute is the provider login a turn runs on. Login is the login as the registry held it when the route was chosen.
// Trial is true when the turn is the reserved trial of an unchecked login. Limited is true when the turn starts on a limited
// or failing login before its reset, so the CLI answers with the real limit.
type LoginRoute struct {
	Login   providerlogins.Login
	Trial   bool
	Limited bool
	// Owner names the interactive session that holds the trial of route ([providerlogins.Health.TrialOwner]); empty for a turn. An
	// outcome reported on a route with an owner releases only that owner's trial.
	Owner string
}

// LoginRoutes is the seam between the host's registry of provider logins and the places that start turns: the provider
// adapters, the live loops and the work turns. An implementation is safe for concurrent use and keeps its state in the
// registry it owns; the callers never read that state directly.
type LoginRoutes interface {
	// Select chooses the login for a turn of executor among the compatible logins; ok is false when none can run.
	Select(executor string, compatible func(providerlogins.Login) bool, now time.Time) (route LoginRoute, ok bool)
	// Available reports whether a turn of executor could start now on a compatible login other than except (see [providerlogins.Available]).
	Available(executor, except string, compatible func(providerlogins.Login) bool, now time.Time) bool
	// AwaitsSignIn reports whether a compatible login of executor waits only for the person's new sign-in, which a turn finds out (see
	// [providerlogins.AwaitsSignIn]).
	AwaitsSignIn(executor string, compatible func(providerlogins.Login) bool, now time.Time) bool
	// SelectAfter chooses the login a turn goes on to after the login after left it (see [providerlogins.SelectAfter]); ok is false when the
	// circle of the turn is closed.
	SelectAfter(executor string, circle providerlogins.Circle, compatible func(providerlogins.Login) bool, now time.Time) (route LoginRoute, ok bool)
	// Circle returns the circle of a turn of job on executor (D-192 item 13): the logins it already left, in the order it left them; the circle
	// never goes back to them. The circle lives in the registry file, so it survives a restart of the host.
	Circle(job, executor string) providerlogins.Circle
	// Visit records that a turn of job on executor left the login with id for the next one, for the switch reason. It reports whether the
	// record is durable; the turn is handed to the next login only when it is.
	Visit(job, executor, id, reason string) bool
	// EndCircle drops the circle of job on executor once its turn ended without a switch.
	EndCircle(job, executor string)
	// ResetAt is the earliest time a turn of executor can start again, given the compatible logins.
	ResetAt(executor string, compatible func(providerlogins.Login) bool, now time.Time) time.Time
	// Exhaustion is why no compatible login of executor can run a turn now (see [providerlogins.Exhaustion]).
	Exhaustion(executor string, compatible func(providerlogins.Login) bool, now time.Time) (cause string, reset time.Time, limited bool)
	// Announced is the login whose capabilities the host announces for executor: the first enabled login in priority order that is not
	// blocked by needs_login, needs_billing, needs_confirm or disabled. ok is false when there is none.
	Announced(executor string) (login providerlogins.Login, ok bool)
	// Login returns the login with id, ok false when the registry has none.
	Login(id string) (login providerlogins.Login, ok bool)
	// Default returns the default login of executor, ok false when the owner removed it.
	Default(executor string) (login providerlogins.Login, ok bool)
	// Usable reports whether a conversation running on the login with id at generation may go on there now (see [providerlogins.Usable]).
	Usable(id string, generation int64, now time.Time) bool
	// UseLive records the login the live loop of executor runs its conversations on, for the owner's report.
	UseLive(executor, loginID string)
	// Begin counts a live turn on the login of route until the returned function is called. The function releases the count
	// once, and calling it again does nothing.
	Begin(route LoginRoute) (end func())
	// Report records the terminal outcome of one attempt on the login of route. An attempt ID is applied once.
	Report(route LoginRoute, attemptID string, outcome providerlogins.Outcome, now time.Time)
}

// SessionLogins is the seam between the registry of provider logins and the interactive sessions of the computer (IMPL-087 sessions v1,
// D-192 item 13): a new pane chooses its login once and keeps it, its trial is held by the pane and released only by it, and a profile that
// did not match its probe marks the login for the owner's confirmation.
type SessionLogins interface {
	LoginRoutes
	// SelectFor chooses the login of a new pane of executor whose trial owner holds (see [providerlogins.SelectFor]); from is the login of
	// the session the pane replaces, empty for none. ok is false when no compatible login can run, or the choice was not written.
	SelectFor(executor, owner, from string, compatible func(providerlogins.Login) bool, now time.Time) (route LoginRoute, ok bool)
	// SelectAfterFor chooses the next login of the circle of a pane's start after the login it left (see [providerlogins.SelectAfterFor]).
	SelectAfterFor(executor, owner string, circle providerlogins.Circle, compatible func(providerlogins.Login) bool, now time.Time) (route LoginRoute, ok bool)
	// ReleaseTrial releases the trial of route when route.Owner holds it under the generation of route.Login; released reports whether a
	// reservation was released and written, and an error a registry that was not written (the trial is still held).
	ReleaseTrial(route LoginRoute) (bool, error)
	// ReleaseTrialsExcept releases every trial whose owner starts with prefix and is not in keep: the trials of panes a host lost.
	ReleaseTrialsExcept(prefix string, keep map[string]bool) error
	// MarkBindingChanged sets a command login waiting for the owner's confirmation for reason; an error is a registry that was not written.
	MarkBindingChanged(login providerlogins.Login, reason string) error
	// Record is Report that returns the failure to write the registry instead of only logging it.
	Record(route LoginRoute, attemptID string, outcome providerlogins.Outcome, now time.Time) error
}
