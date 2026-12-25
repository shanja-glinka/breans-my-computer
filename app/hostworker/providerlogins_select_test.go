package hostworker

import (
	"errors"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/providerlogins"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// plWorkLogin is the ID of the command login claude-work the tests add next to the default login of claude.
const plWorkLogin = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

// plRoutes opens the registry under root with the default login of claude and the command login claude-work, unchecked.
func plRoutes(t *testing.T, root string) (*LoginRegistry, LoginRoutes, string) {
	t.Helper()
	r := plOpen(t, root, "claude")
	err := r.Update(func(reg *providerlogins.Registry) error {
		reg.Logins = append(reg.Logins, providerlogins.Login{
			ID: plWorkLogin, Executor: "claude", Kind: providerlogins.KindCommand,
			Label: "claude-work", Generation: 1, Enabled: true,
		})
		reg.Revision++
		return nil
	})
	if err != nil {
		t.Fatalf("add claude-work: %v", err)
	}
	def := r.Logins("claude")[0].ID
	routes := r.Routes()
	return r, routes, def
}

func plAny(providerlogins.Login) bool { return true }

var plNow = time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

// plOn is the route a turn took on login id at generation 1, as Report needs it.
func plOn(id string) LoginRoute {
	return LoginRoute{Login: providerlogins.Login{ID: id, Executor: "claude", Kind: providerlogins.KindCommand, Generation: 1, Enabled: true}}
}

// A computer with only its default login runs as before: the first turn starts on it, with no trial turn.
func TestDefaultOnlyLoginRunsWithoutATrial(t *testing.T) {
	routes := plOpen(t, t.TempDir(), "claude").Routes()
	for i := range 2 {
		route, ok := routes.Select("claude", plAny, plNow)
		if !ok || route.Login.Kind != providerlogins.KindDefault || route.Trial || route.Limited {
			t.Fatalf("turn %d: route %+v ok %v, want the default login with no trial", i, route, ok)
		}
	}
}

// A limit on the default login sends the next turn to claude-work, which is unchecked and gets its one trial turn.
func TestLimitOnTheDefaultLoginMovesTheNextTurnToClaudeWork(t *testing.T) {
	_, routes, def := plRoutes(t, t.TempDir())
	first, ok := routes.Select("claude", plAny, plNow)
	if !ok || first.Login.ID != def {
		t.Fatalf("first turn %+v ok %v, want the default login", first, ok)
	}
	routes.Report(first, "att-1", providerlogins.Outcome{Kind: providerlogins.OutcomeLimited, Until: plNow.Add(time.Hour), Reason: "rate_limit"}, plNow)
	next, ok := routes.Select("claude", plAny, plNow)
	if !ok || next.Login.ID != plWorkLogin || !next.Trial || next.Limited {
		t.Fatalf("next turn %+v ok %v, want claude-work with its trial", next, ok)
	}
}

// When every login is limited, the turn starts on the login with the earliest reset, and the reset the host reports is that time.
func TestWhenEveryLoginIsLimitedTheEarliestResetIsChosenAndNamed(t *testing.T) {
	_, routes, def := plRoutes(t, t.TempDir())
	routes.Report(plOn(def), "att-d", providerlogins.Outcome{Kind: providerlogins.OutcomeLimited, Until: plNow.Add(2 * time.Hour)}, plNow)
	routes.Report(plOn(plWorkLogin), "att-w", providerlogins.Outcome{Kind: providerlogins.OutcomeLimited, Until: plNow.Add(time.Hour)}, plNow)
	route, ok := routes.Select("claude", plAny, plNow)
	if !ok || !route.Limited || route.Login.ID != plWorkLogin {
		t.Fatalf("route %+v ok %v, want claude-work limited", route, ok)
	}
	if reset := routes.ResetAt("claude", plAny, plNow); !reset.Equal(plNow.Add(time.Hour)) {
		t.Fatalf("reset %v, want the earliest limit %v", reset, plNow.Add(time.Hour))
	}
}

// A login the provider refuses for its sign-in needs the owner's sign-in, and the next turn goes to the other login.
func TestAuthLostNeedsLoginAndTheNextTurnSwitches(t *testing.T) {
	r, routes, def := plRoutes(t, t.TempDir())
	routes.Report(plOn(def), "att-a", OutcomeOf(&ports.ProviderFailure{Kind: ports.ErrorKindAuthLost}, plNow), plNow)
	if st := r.Snapshot().Health[def].State; st != providerlogins.StateNeedsLogin {
		t.Fatalf("default health = %q, want needs_login", st)
	}
	next, ok := routes.Select("claude", plAny, plNow)
	if !ok || next.Login.ID != plWorkLogin {
		t.Fatalf("next turn %+v ok %v, want claude-work", next, ok)
	}
}

// An attempt is applied once, also after a restart of the host: the same attempt reported again changes nothing.
func TestAnAttemptIsAppliedOnceAcrossARestart(t *testing.T) {
	root := t.TempDir()
	r, routes, def := plRoutes(t, root)
	routes.Report(plOn(def), "att-9", providerlogins.Outcome{Kind: providerlogins.OutcomeLimited, Until: plNow.Add(time.Hour)}, plNow)
	reopened := plOpen(t, root, "claude")
	reopened.Routes().Report(plOn(def), "att-9", providerlogins.Outcome{Kind: providerlogins.OutcomeSuccess}, plNow)
	if st := reopened.Snapshot().Health[def].State; st != providerlogins.StateLimited {
		t.Fatalf("health after a repeated attempt = %q, want limited", st)
	}
	_ = r
}

// An unknown outcome changes no state and releases the trial, so the unchecked login gets its trial again on the next turn.
func TestUnknownOutcomeReleasesTheTrial(t *testing.T) {
	_, routes, _ := plRoutes(t, t.TempDir())
	routes.Report(plOn(plWorkLogin), "att-x", providerlogins.Outcome{}, plNow)
	first, _ := routes.Select("claude", func(l providerlogins.Login) bool { return l.ID == plWorkLogin }, plNow)
	routes.Report(first, "att-y", OutcomeOf(errors.New("unclassified"), plNow), plNow)
	again, ok := routes.Select("claude", func(l providerlogins.Login) bool { return l.ID == plWorkLogin }, plNow)
	if !ok || !again.Trial {
		t.Fatalf("after an unknown outcome the trial is %+v ok %v, want a new trial", again, ok)
	}
}

// Each live turn is counted on its login from its start until its end, and the end releases the count exactly once.
func TestLoginTurnsCountOnceAndRelease(t *testing.T) {
	r, routes, def := plRoutes(t, t.TempDir())
	end := routes.Begin(plOn(def))
	if n := r.Active(def); n != 1 || !reportedActive(r, def) {
		t.Fatalf("active after begin = %d, reported %v, want 1 and reported", n, reportedActive(r, def))
	}
	end()
	end()
	if n := r.Active(def); n != 0 || reportedActive(r, def) {
		t.Fatalf("active after end = %d, reported %v, want 0", n, reportedActive(r, def))
	}
	first, second := routes.Begin(plOn(def)), routes.Begin(plOn(def))
	first()
	if n := r.Active(def); n != 1 {
		t.Fatalf("active with one of two turns ended = %d, want 1", n)
	}
	second()
}

// Typed failures become outcomes; a limit without a usable reset keeps its login limited for unknownLimitRetry, and an
// untyped error changes nothing.
func TestOutcomeOfTypedFailures(t *testing.T) {
	reset := plNow.Add(time.Hour)
	cases := []struct {
		name string
		err  error
		want providerlogins.OutcomeKind
		at   time.Time
	}{
		{"success", nil, providerlogins.OutcomeSuccess, time.Time{}},
		{"limit with reset", &ports.ProviderLimitError{ResetAt: reset}, providerlogins.OutcomeLimited, reset},
		{"limit without reset", &ports.ProviderLimitError{}, providerlogins.OutcomeLimited, plNow.Add(unknownLimitRetry)},
		{"rate limit", &ports.ProviderFailure{Kind: ports.ErrorKindRateLimit}, providerlogins.OutcomeLimited, plNow.Add(unknownLimitRetry)},
		{"auth lost", &ports.ProviderFailure{Kind: ports.ErrorKindAuthLost}, providerlogins.OutcomeNeedsLogin, time.Time{}},
		{"billing", &ports.ProviderFailure{Kind: ports.ErrorKindBilling}, providerlogins.OutcomeNeedsBilling, time.Time{}},
		{"network", &ports.ProviderFailure{Kind: ports.ErrorKindProviderNetwork}, providerlogins.OutcomeTimeout, time.Time{}},
		{"untyped", errors.New("exit status 1"), providerlogins.OutcomeUnknown, time.Time{}},
	}
	for _, c := range cases {
		got := OutcomeOf(c.err, plNow)
		if got.Kind != c.want || (!c.at.IsZero() && !got.Until.Equal(c.at)) {
			t.Fatalf("%s: outcome %+v, want kind %q until %v", c.name, got, c.want, c.at)
		}
	}
}

// A passport written under another login, or without a login ID, is judged: login_unknown never falls back to the default login.
func TestPassportLoginReason(t *testing.T) {
	login := providerlogins.Login{ID: plWorkLogin, Generation: 2}
	if got := passportLoginReason("", 0, login); got != "login_unknown" {
		t.Fatalf("passport without login = %q, want login_unknown", got)
	}
	if got := passportLoginReason(plWorkLogin, 1, login); got != "login_changed" {
		t.Fatalf("passport at another generation = %q, want login_changed", got)
	}
	if got := passportLoginReason("cccccccccccccccccccccccccccccccc", 2, login); got != "login_changed" {
		t.Fatalf("passport of another login = %q, want login_changed", got)
	}
	if got := passportLoginReason(plWorkLogin, 2, login); got != "" {
		t.Fatalf("passport of the same login = %q, want none", got)
	}
}

// reportedActive is whether the owner's report marks the login as active.
func reportedActive(r *LoginRegistry, id string) bool {
	for _, ex := range r.Report() {
		for _, it := range ex.Items {
			if it.ID == id {
				return it.Active
			}
		}
	}
	return false
}
