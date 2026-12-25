package workapi

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// fakeRebinder moves a work once per command id, as the use case does: a repeated command id returns its first
// receipt, marked replayed. Err, when set, is returned instead of a receipt.
type fakeRebinder struct {
	mu   sync.Mutex
	seen map[string]workstate.Receipt
	err  error
}

func (f *fakeRebinder) Execute(_ context.Context, req workruntime.RebindRequest) (workruntime.RebindResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return workruntime.RebindResult{}, f.err
	}
	if f.seen == nil {
		f.seen = map[string]workstate.Receipt{}
	}
	if rec, ok := f.seen[req.CommandID]; ok {
		rec.Replayed = true
		return workruntime.RebindResult{Receipt: rec}, nil
	}
	rec := workstate.Receipt{WorkID: req.WorkID, CommandID: req.CommandID, Applied: true, At: time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)}
	f.seen[req.CommandID] = rec
	return workruntime.RebindResult{Receipt: rec}, nil
}

// moves returns the number of distinct moves the fake applied.
func (f *fakeRebinder) moves() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.seen)
}

// TestRebindRoundTripIsIdempotent checks that the rebind operation reaches the use case with the work and the command
// id, answers with the receipt, and that a repeated call with the same command id answers the receipt as replayed
// without a second move.
func TestRebindRoundTripIsIdempotent(t *testing.T) {
	reb := &fakeRebinder{}
	client := NewClient(startServer(t, Deps{Commands: &fakeCommands{}, Registrar: &fakeRegistrar{}, Rebinder: reb, States: &fakeStates{}, Catalog: &fakeCatalog{}}), 5*time.Second)
	ctx := context.Background()
	req := workv1.Request{Op: workv1.OpRebind, WorkID: "w1", CommandID: "mv-1"}

	first, err := client.Do(ctx, req)
	if err != nil || first.Error != nil || first.Receipt == nil || !first.Receipt.Applied || first.Receipt.Replayed || first.Receipt.CommandID != "mv-1" {
		t.Fatalf("first rebind: %+v, %v", first, err)
	}
	second, err := client.Do(ctx, req)
	if err != nil || second.Error != nil || second.Receipt == nil || !second.Receipt.Replayed {
		t.Fatalf("repeated rebind: %+v, %v", second, err)
	}
	if n := reb.moves(); n != 1 {
		t.Fatalf("the work moved %d times for one command id", n)
	}
}

// TestRebindRefusesAnUnknownWork checks that a rebind of a work the computer does not hold is refused with the code of
// the unknown work, and carries no receipt.
func TestRebindRefusesAnUnknownWork(t *testing.T) {
	reb := &fakeRebinder{err: workstate.ErrUnknownWork}
	client := NewClient(startServer(t, Deps{Commands: &fakeCommands{}, Registrar: &fakeRegistrar{}, Rebinder: reb, States: &fakeStates{}, Catalog: &fakeCatalog{}}), 5*time.Second)

	resp, err := client.Do(context.Background(), workv1.Request{Op: workv1.OpRebind, WorkID: "nope", CommandID: "mv-2"})
	if err != nil || resp.Error == nil || resp.Error.Code != workv1.CodeUnknownWork || resp.Receipt != nil {
		t.Fatalf("unknown work: %+v, %v", resp, err)
	}
}

// TestRebindKeepsTheCodeOfACoreRefusal checks that a refusal of Core is answered with its code and no receipt.
func TestRebindKeepsTheCodeOfACoreRefusal(t *testing.T) {
	reb := &fakeRebinder{err: &workstate.RefusedError{Reason: "forbidden"}}
	client := NewClient(startServer(t, Deps{Commands: &fakeCommands{}, Registrar: &fakeRegistrar{}, Rebinder: reb, States: &fakeStates{}, Catalog: &fakeCatalog{}}), 5*time.Second)

	resp, err := client.Do(context.Background(), workv1.Request{Op: workv1.OpRebind, WorkID: "w1", CommandID: "mv-3"})
	if err != nil || resp.Error == nil || resp.Error.Code != "forbidden" || resp.Receipt != nil {
		t.Fatalf("core refusal: %+v, %v", resp, err)
	}
}

// TestRebindNeedsNoPayloadAndALinkToCore checks that a rebind with a payload or without a command id is refused as an
// invalid request, and that a work core with no rebinder refuses the operation with the same code.
func TestRebindNeedsNoPayloadAndALinkToCore(t *testing.T) {
	ctx := context.Background()
	reb := &fakeRebinder{}
	withLink := NewClient(startServer(t, Deps{Commands: &fakeCommands{}, Registrar: &fakeRegistrar{}, Rebinder: reb, States: &fakeStates{}, Catalog: &fakeCatalog{}}), 5*time.Second)
	withoutLink := NewClient(startServer(t, Deps{Commands: &fakeCommands{}, Registrar: &fakeRegistrar{}, States: &fakeStates{}, Catalog: &fakeCatalog{}}), 5*time.Second)

	refused := []struct {
		client *Client
		req    workv1.Request
	}{
		{withLink, workv1.Request{Op: workv1.OpRebind, WorkID: "w1", CommandID: "mv-4", Payload: json.RawMessage(`{"item_id":"i1"}`)}},
		{withLink, workv1.Request{Op: workv1.OpRebind, WorkID: "w1"}},
		{withoutLink, workv1.Request{Op: workv1.OpRebind, WorkID: "w1", CommandID: "mv-4"}},
	}
	for i, c := range refused {
		resp, err := c.client.Do(ctx, c.req)
		if err != nil || resp.Error == nil || resp.Error.Code != workv1.CodeInvalidRequest || resp.Receipt != nil {
			t.Fatalf("refusal %d: %+v, %v", i, resp, err)
		}
	}
	if n := reb.moves(); n != 0 {
		t.Fatalf("a refused rebind reached the use case: %d moves", n)
	}
}

// TestStateShowsTheProjectionOfTheWork checks that the state answer carries the projection state and the pushed
// sequence of the work, and that a work bound to another computer carries the hint that names the rebind, while an
// active work carries none.
func TestStateShowsTheProjectionOfTheWork(t *testing.T) {
	ctx := context.Background()
	st := work.State{Work: work.Work{ID: "w1", OwnerID: "owner"}, NextSeq: 1}
	bound := NewClient(startServer(t, Deps{Commands: &fakeCommands{}, Registrar: &fakeRegistrar{}, States: &fakeStates{st: st, proj: workstate.ProjectionStatus{PushedSeq: 7, State: workstate.ProjectionBoundElsewhere}}, Catalog: &fakeCatalog{}}), 5*time.Second)

	resp, err := bound.Do(ctx, workv1.Request{Op: workv1.OpLoad, WorkID: "w1"})
	if err != nil || resp.Error != nil || resp.State == nil {
		t.Fatalf("load of a bound work: %+v, %v", resp, err)
	}
	p := resp.State.Projection
	if p.State != workv1.ProjectionBoundElsewhere || p.PushedSeq != 7 || p.Hint != boundElsewhereHint || !strings.Contains(p.Hint, "workcore rebind") {
		t.Fatalf("projection of a bound work: %+v", p)
	}

	active := NewClient(startServer(t, Deps{Commands: &fakeCommands{}, Registrar: &fakeRegistrar{}, States: &fakeStates{st: st}, Catalog: &fakeCatalog{}}), 5*time.Second)
	resp, err = active.Do(ctx, workv1.Request{Op: workv1.OpLoad, WorkID: "w1"})
	if err != nil || resp.Error != nil || resp.State == nil {
		t.Fatalf("load of an active work: %+v, %v", resp, err)
	}
	if p := resp.State.Projection; p.State != workv1.ProjectionActive || p.PushedSeq != 0 || p.Hint != "" {
		t.Fatalf("projection of an active work: %+v", p)
	}
}

// TestProjectionViewMapsEveryStoredState checks the mapping of each stored projection state to its protocol state, and
// that only the bound-elsewhere state carries the hint.
func TestProjectionViewMapsEveryStoredState(t *testing.T) {
	cases := []struct {
		stored string
		want   string
		hint   bool
	}{
		{workstate.ProjectionNone, workv1.ProjectionActive, false},
		{workstate.ProjectionBaseline, workv1.ProjectionBaseline, false},
		{workstate.ProjectionBoundElsewhere, workv1.ProjectionBoundElsewhere, true},
		{"something_new", workv1.ProjectionUnknown, false},
	}
	for _, c := range cases {
		got := projectionView(workstate.ProjectionStatus{PushedSeq: 3, State: c.stored})
		if got.State != c.want || got.PushedSeq != 3 || (got.Hint != "") != c.hint {
			t.Fatalf("stored %q: %+v, want state %q with hint %v", c.stored, got, c.want, c.hint)
		}
	}
}
