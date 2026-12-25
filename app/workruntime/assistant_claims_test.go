package workruntime

import (
	"context"
	"errors"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// claimJournal is a select journal that keeps local claims (IMPL-083 phase 4 L4W).
type claimJournal struct {
	selectJournal
	due      []workstate.LocalClaim
	deferred []workstate.LocalClaim
	released []workstate.LocalClaim
}

func (j *claimJournal) DueLocalClaims(context.Context, int) ([]workstate.LocalClaim, error) {
	return j.due, nil
}

func (j *claimJournal) DeferLocalClaim(_ context.Context, c workstate.LocalClaim, maxTries int) error {
	if maxTries != assistantClaimTries {
		return errors.New("unexpected bound of tries")
	}
	j.deferred = append(j.deferred, c)
	return nil
}

func (j *claimJournal) ReleaseLocalClaim(_ context.Context, c workstate.LocalClaim) error {
	j.released = append(j.released, c)
	return nil
}

// A claim the local lane cannot take goes back to the general schedule at once; a failure that may pass is retried later.
func TestAssistantRouteSettlesTheClaimOfItsInput(t *testing.T) {
	bridge := selectLease(t, 1)
	bridge.Grant.Route = workleasev1.RouteBridge
	for name, tc := range map[string]struct {
		leases             selectLeases
		released, deferred int
	}{
		"two participants":      {selectLeases{lease: selectLease(t, 2)}, 1, 0},
		"a lease of Bridge":     {selectLeases{lease: bridge}, 1, 0},
		"the host is not there": {selectLeases{err: errors.New("dial: connection refused")}, 0, 1},
	} {
		j := &claimJournal{}
		s := NewAssistantSelector(tc.leases, j, NewAssistantDispatch(j, nil), func() (string, error) { return "turn", nil }, assistantTestClock{})
		in, c := selectCommand(t, "Hello")
		in.Scope = selectLease(t, 1).Grant.Scope
		if err := s.RouteOwnerInput(t.Context(), in, c); err == nil || len(j.starts) != 0 {
			t.Fatalf("%s: %v, starts %d; want a failure and no start", name, err, len(j.starts))
		}
		if len(j.released) != tc.released || len(j.deferred) != tc.deferred {
			t.Fatalf("%s: released %d deferred %d, want %d and %d", name, len(j.released), len(j.deferred), tc.released, tc.deferred)
		}
		for _, got := range append(j.released, j.deferred...) {
			if got.InputID != "cmd-1" || got.Text != "Hello" || got.WorkSeq != 3 || got.Scope != in.Scope || got.ItemID == "" {
				t.Fatalf("%s: settled claim %+v", name, got)
			}
		}
	}
}

// A due claim is routed by the retry pass with its own text, item and input, and a routed claim is neither deferred nor released.
func TestAssistantRetryRoutesADueClaim(t *testing.T) {
	l := selectLease(t, 1)
	j := &claimJournal{due: []workstate.LocalClaim{{Scope: l.Grant.Scope, ItemID: "item-1", InputID: "input-7", WorkSeq: 7, Text: "Again"}}}
	s := NewAssistantSelector(selectLeases{lease: l}, j, NewAssistantDispatch(j, nil), func() (string, error) { return "turn-1", nil }, assistantTestClock{})
	routed, err := s.RetryClaims(t.Context(), 16)
	if err != nil || routed != 1 || len(j.starts) != 1 || len(j.deferred)+len(j.released) != 0 {
		t.Fatalf("retry: routed %d %v, starts %d deferred %d released %d", routed, err, len(j.starts), len(j.deferred), len(j.released))
	}
	req := j.starts[0]
	if req.ItemID != "item-1" || req.InputID != "input-7" || req.WorkSeq != 7 || req.Payload.Text != "Again" || req.Context.ItemID != "item-1" {
		t.Fatalf("start of the claim %+v", req)
	}
	// Without a journal of claims the pass does nothing.
	plain := &selectJournal{}
	if n, err := NewAssistantSelector(selectLeases{lease: l}, plain, NewAssistantDispatch(plain, nil), func() (string, error) { return "t", nil }, assistantTestClock{}).RetryClaims(t.Context(), 16); n != 0 || err != nil || len(plain.starts) != 0 {
		t.Fatalf("retry without claims: %d %v", n, err)
	}
}

// A claim whose lease the Host no longer gives, of a Work Core rotated to a later route epoch, is retried under the new scope rather than
// given back to the schedule; a Work that did not move keeps the earlier outcome (IMPL-083 phase 4 rotation).
func TestAssistantRouteRetriesTheClaimOfAWorkThatMoved(t *testing.T) {
	bridge := selectLease(t, 1)
	bridge.Grant.Route = workleasev1.RouteBridge
	for name, moved := range map[string]bool{"moved": true, "stayed": false} {
		j := &claimJournal{}
		var asked []workleasev1.WorkScope
		s := NewAssistantSelector(selectLeases{lease: bridge}, j, NewAssistantDispatch(j, nil), func() (string, error) { return "turn", nil }, assistantTestClock{}).
			WithScopeRefresh(func(_ context.Context, scope workleasev1.WorkScope) (bool, error) {
				asked = append(asked, scope)
				return moved, nil
			})
		in, c := selectCommand(t, "Hello")
		in.Scope = selectLease(t, 1).Grant.Scope
		if err := s.RouteOwnerInput(t.Context(), in, c); err == nil || len(j.starts) != 0 {
			t.Fatalf("%s: %v, starts %d", name, err, len(j.starts))
		}
		if len(asked) != 1 || asked[0] != in.Scope {
			t.Fatalf("%s: refresh asked for %+v", name, asked)
		}
		if moved && (len(j.deferred) != 1 || len(j.released) != 0) || !moved && (len(j.released) != 1 || len(j.deferred) != 0) {
			t.Fatalf("%s: deferred %d released %d", name, len(j.deferred), len(j.released))
		}
	}
}
