package hostworker_test

import (
	"context"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/providerlogins"
)

// announcedDigests returns, for each registration the link got, the binary digest announced for codex, "" when codex was not announced.
func announcedDigests(f *routeFixture) []string {
	f.link.mu.Lock()
	defer f.link.mu.Unlock()
	var out []string
	for _, r := range f.link.registrations {
		digest := ""
		for _, e := range r.Executors {
			if e.Executor == "codex" {
				digest = e.BinaryDigest
			}
		}
		out = append(out, digest)
	}
	return out
}

// setHealth records the health state of the login in the registry of the fixture.
func (f *routeFixture) setHealth(t *testing.T, id string, state providerlogins.State) {
	t.Helper()
	err := f.reg.Update(func(r *providerlogins.Registry) error {
		for _, l := range r.Logins {
			if l.ID == id {
				r.Health[id] = providerlogins.Health{Generation: l.Generation, State: state}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("set health: %v", err)
	}
}

// The capabilities announced are those of the first login that can be announced: when it needs the owner's sign-in the next login is
// announced, when none can be the executor is withdrawn, and the first one is announced again once it is ready (IMPL-084 D-192 §4).
func TestTheAnnouncementFollowsTheFirstLoginThatCanBeAnnounced(t *testing.T) {
	t.Parallel()
	f := newRouteFixture(t, nil, true)
	ctx := context.Background()
	var def string
	for _, l := range f.reg.Logins("codex") {
		if l.Kind == providerlogins.KindDefault {
			def = l.ID
		}
	}
	if got := announcedDigests(f); len(got) != 1 || got[0] != "digest-default" {
		t.Fatalf("first registration announced %v, want the default login", got)
	}
	// Nothing changed: nothing is announced again.
	f.w.ReannounceForTest(ctx)
	if got := announcedDigests(f); len(got) != 1 {
		t.Fatalf("an unchanged inventory was announced again: %v", got)
	}

	f.setHealth(t, def, providerlogins.StateNeedsLogin)
	f.w.ReannounceForTest(ctx)
	if got := announcedDigests(f); len(got) != 2 || got[1] != "digest-codex-work" {
		t.Fatalf("after the default login lost its sign-in the announcement is %v, want the codex-work login", got)
	}

	f.setHealth(t, routeWorkLogin, providerlogins.StateNeedsBilling)
	f.w.ReannounceForTest(ctx)
	// Every login waits for the owner: the executor stays announced on its primary login, so the person's turns reach the computer and end
	// with the cause (IMPL-087 F05).
	if got := announcedDigests(f); got[len(got)-1] != "digest-default" {
		t.Fatalf("with no login to announce the announcement is %v, want the executor kept on its primary login", got)
	}

	f.setHealth(t, def, providerlogins.StateReady)
	f.w.ReannounceForTest(ctx)
	if got := announcedDigests(f); got[len(got)-1] != "digest-default" {
		t.Fatalf("after the default login is ready the announcement is %v, want the default login again", got)
	}
}
