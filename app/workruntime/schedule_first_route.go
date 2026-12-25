package workruntime

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// firstBackoffCap bounds the wait between two asks of Core for the first Bridge grant of one Work, unless the configured interval is longer.
const firstBackoffCap = time.Minute

// firstRoutes remembers, for each Work Workcore holds no route of, when Core may be asked for its first Bridge grant again, how many asks of
// the Work went unanswered by a route, and whether the reason the Work gets no slot was logged already (IMPL-084 phase 2-2g-c, C1). Its zero value
// asks on every schedule and logs once per Work.
type firstRoutes struct {
	mu     sync.Mutex
	every  time.Duration
	asked  map[string]time.Time
	misses map[string]int
	logged map[string]bool
}

// due reports whether Core may be asked about the Work at now, and records the ask: the next one is due after the backoff of the Work.
func (f *firstRoutes) due(workID string, now time.Time) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if next, ok := f.asked[workID]; ok && now.Before(next) {
		return false
	}
	if f.every > 0 {
		if f.asked == nil {
			f.asked = map[string]time.Time{}
			f.misses = map[string]int{}
		}
		f.asked[workID] = now.Add(f.backoff(f.misses[workID]))
		f.misses[workID]++
	}
	return true
}

// backoff returns the wait after the misses-th unanswered ask of a Work: every, doubled for each earlier unanswered ask, and never more than
// firstBackoffCap, or every itself when every is longer.
func (f *firstRoutes) backoff(misses int) time.Duration {
	limit := max(f.every, firstBackoffCap)
	d := f.every
	for i := 0; i < misses && d < limit; i++ {
		d *= 2
	}
	return min(d, limit)
}

// markLogged reports true the first time it is called for a Work that has no route since the Work last had one.
func (f *firstRoutes) markLogged(workID string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.logged[workID] {
		return false
	}
	if f.logged == nil {
		f.logged = map[string]bool{}
	}
	f.logged[workID] = true
	return true
}

// forget drops what is remembered of the Work once it has a route, so a later loss of the route is logged and asked about anew, and its
// backoff starts again at every.
func (f *firstRoutes) forget(workID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.asked, workID)
	delete(f.misses, workID)
	delete(f.logged, workID)
}

// canStartRun reports whether the Work could start a run if it had a route: it is not stopped and has an item that is not finished. A
// Work with nothing to run does not ask Core for a route.
func canStartRun(st work.State) bool {
	if st.Stopped() {
		return false
	}
	for i := range st.Items {
		switch st.Items[i].State {
		case work.ItemDone, work.ItemStopped, work.ItemFailed, work.ItemSplitInto:
		default:
			return true
		}
	}
	return false
}

// firstBridgeKeys gives a Work Workcore holds no route of its route: it asks Core for the Work's Bridge grant, as it does for the next
// grant of a routed Work, and the grant it stores (SaveBridgeGrant) is the route from then on (IMPL-084 phase 2-2g-c). Core answers no grant
// while the Work is not linked to its conversation; the Work gets no slot now, and Core is asked again no sooner than the backoff.
// The local lane keeps its priority: a Work that has a local route is routed already and never reaches this call.
func (uc *Schedule) firstBridgeKeys(ctx context.Context, routes workstate.BridgeRoutes, st work.State, n int) (keys []string, routed bool, err error) {
	w := st.Work
	if uc.grants == nil || !canStartRun(st) || !uc.first.due(w.ID, uc.askTime()) {
		return nil, false, nil
	}
	grant, found, err := uc.grants.BridgeGrant(ctx, w)
	if err != nil {
		return nil, false, fmt.Errorf("first bridge grant of work %q: %w", w.ID, err)
	}
	if !found {
		return nil, false, nil
	}
	if grant.Route != workleasev1.RouteBridge || grant.Scope.WorkID != w.ID || !grant.Valid() {
		return nil, false, fmt.Errorf("first bridge grant of work %q: %w", w.ID, workleasev1.ErrInvalid)
	}
	if err := routes.SaveBridgeGrant(ctx, grant); err != nil {
		return nil, false, fmt.Errorf("save the first bridge grant of work %q: %w", w.ID, err)
	}
	uc.log.InfoContext(ctx, "work got its route from Core", slog.String("work_id", w.ID), slog.Int64("route_epoch", grant.Scope.RouteEpoch))
	uc.first.forget(w.ID)
	keys, err = routes.BridgeKeys(ctx, w.ID, grant.Scope.RouteEpoch, n)
	return keys, true, err
}

// askTime is the time the backoff of the first grant counts from: the clock of the host, or the system time without one.
func (uc *Schedule) askTime() time.Time {
	if uc.clock != nil {
		return uc.clock.Now()
	}
	return time.Now()
}
