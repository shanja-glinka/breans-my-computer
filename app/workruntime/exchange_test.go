package workruntime

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestTheOutboxDeliversAnExchangeToTheOtherWork (IMPL-072 A8, T24/T25): the delivery of an exchange records it in the other work of the store and
// settles it in the sending one; a repeated delivery changes nothing; an exchange to a work that is not in this store is refused as work_not_here.
func TestTheOutboxDeliversAnExchangeToTheOtherWork(t *testing.T) {
	r, exec := cooperatorRig(t)
	ctx := context.Background()
	src := r.st.states[testWorkID]
	src.Work.Handoff, src.Work.Exchange = true, true
	other := src
	other.Work.ID = "00000000-0000-4000-8000-0000000000b2"
	other.Exchanges = nil
	r.st.states[other.Work.ID] = other
	r.deliver.WithExchangeAudience(&audienceStub{})
	send := func(s work.State, target, text string) (work.State, string) {
		next, _, outs, err := s.SendToWork(work.SendToWorkInput{CommandRef: "send-" + text, Origin: threadcore.OriginAgent, ExecutionRequestID: exec, TargetWorkID: target, Kind: work.ExchangeNote, Text: text, NowMs: 5_000})
		if err != nil || len(outs) != 1 {
			t.Fatalf("send: %v %+v", err, outs)
		}
		return next, outs[0].ExecutionRequestID
	}
	src, id := send(src, other.Work.ID, "The schema changed.")
	r.st.states[testWorkID] = src
	// The other work recorded the exchange, but the receipt of the sender failed: the next pass names the same command whatever its clock says.
	r.deliver.WithClock(&stepClock{now: time.UnixMilli(5_100)})
	if err := r.deliver.deliverExchange(ctx, testWorkID, id); err != nil {
		t.Fatal(err)
	}
	// The receipt of the sender is lost: its state and the record of its command go back to before the settlement.
	r.st.states[testWorkID] = src
	delete(r.st.receipts, receiptKey(testWorkID, "wx-settle:"+id))
	r.deliver.WithClock(&stepClock{now: time.UnixMilli(9_900)})
	if err := r.deliver.deliverExchange(ctx, testWorkID, id); err != nil {
		t.Fatalf("a delivery repeated after a lost receipt: %v", err)
	}
	got := r.st.states[other.Work.ID]
	if len(got.Exchanges) != 1 || got.Exchanges[0].ID != id || got.Exchanges[0].State != work.ExchangeReceived {
		t.Fatalf("the other work holds %+v", got.Exchanges)
	}
	if x, _ := r.st.states[testWorkID].Exchange(id); x.State != work.ExchangeDelivered {
		t.Fatalf("the sender keeps %+v", x)
	}
	s2, lost := send(r.st.states[testWorkID], "00000000-0000-4000-8000-0000000000c3", "Anyone there?")
	r.st.states[testWorkID] = s2
	if err := r.deliver.deliverExchange(ctx, testWorkID, lost); err != nil {
		t.Fatal(err)
	}
	if x, _ := r.st.states[testWorkID].Exchange(lost); x.State != work.ExchangeRefused || x.Reason != work.ExchangeNotHere {
		t.Fatalf("an exchange to no work here: %+v", x)
	}
}

// audienceStub is Core's answer about the audience of works: every work allowed unless outcomes names it, or err.
type audienceStub struct {
	outcomes map[string]string
	err      error
	asked    [][]string
}

func (a *audienceStub) ExchangeAudience(_ context.Context, workIDs ...string) ([]workbridgev1.ExchangeAudience, error) {
	a.asked = append(a.asked, workIDs)
	if a.err != nil {
		return nil, a.err
	}
	out := make([]workbridgev1.ExchangeAudience, 0, len(workIDs))
	for _, id := range workIDs {
		outcome, ok := a.outcomes[id]
		if !ok {
			outcome = workbridgev1.ExchangeAudienceAllowed
		}
		out = append(out, workbridgev1.ExchangeAudience{WorkID: id, Outcome: outcome})
	}
	return out, nil
}

// SetExchange records the answer of Core about the audience of a work, as the store does.
func (s *memStore) SetExchange(_ context.Context, workID string, allowed bool) error {
	st, ok := s.states[workID]
	if !ok {
		return workstate.ErrUnknownWork
	}
	st.Work.Exchange = allowed
	s.states[workID] = st
	return nil
}

// TestAnExchangePassesOnlyWhatCoreConfirmsOfItsAudience (IMPL-072 A8, D-148 item 9, the owner's decision of 16.11): before the delivery Core is
// asked about both works now. A work whose conversation has another person refuses the exchange as work_not_personal, an audience Core cannot
// confirm (or no way to ask) as access_unconfirmed, and in both cases nothing reaches the other work, the answer turns the exchange of each work
// on or off, and the refusal wakes the cooperator of the sender with the reason; no answer at all keeps the request and delivers nothing.
func TestAnExchangePassesOnlyWhatCoreConfirmsOfItsAudience(t *testing.T) {
	const peer = "00000000-0000-4000-8000-0000000000b2"
	for name, tc := range map[string]struct {
		audience *audienceStub
		reason   string
	}{
		"a group work":       {&audienceStub{outcomes: map[string]string{peer: workbridgev1.ExchangeAudienceNotPersonal}}, work.ExchangeNotPersonal},
		"unconfirmed":        {&audienceStub{outcomes: map[string]string{testWorkID: workbridgev1.ExchangeAudienceUnconfirmed}}, work.ExchangeUnconfirmed},
		"refused question":   {&audienceStub{err: &workstate.RefusedError{Reason: "forbidden"}}, work.ExchangeUnconfirmed},
		"no way to ask Core": {nil, work.ExchangeUnconfirmed},
	} {
		t.Run(name, func(t *testing.T) {
			r, exec := cooperatorRig(t)
			ctx := context.Background()
			src := r.st.states[testWorkID]
			src.Work.Handoff, src.Work.Exchange = true, true
			other := src
			other.Work.ID = peer
			r.st.states[peer] = other
			if tc.audience != nil {
				r.deliver.WithExchangeAudience(tc.audience)
			}
			r.deliver.WithClock(&stepClock{now: time.UnixMilli(5_100)})
			next, _, outs, err := src.SendToWork(work.SendToWorkInput{CommandRef: "send", Origin: threadcore.OriginAgent, ExecutionRequestID: exec, TargetWorkID: peer, Kind: work.ExchangeNote, Text: "Private words.", NowMs: 5_000})
			if err != nil || len(outs) != 1 {
				t.Fatalf("send: %v %+v", err, outs)
			}
			r.st.states[testWorkID] = next
			id := outs[0].ExecutionRequestID
			if err := r.deliver.deliverExchange(ctx, testWorkID, id); err != nil {
				t.Fatal(err)
			}
			if got := r.st.states[peer]; len(got.Exchanges) != 0 {
				t.Fatalf("the other work received %+v", got.Exchanges)
			}
			sender := r.st.states[testWorkID]
			if x, _ := sender.Exchange(id); x.State != work.ExchangeRefused || x.Reason != tc.reason {
				t.Fatalf("the sender keeps %+v, want refused %s", x, tc.reason)
			}
			if !slices.ContainsFunc(sender.Signals, func(g work.Signal) bool {
				return g.Kind == work.SignalWorkExchangeChanged && g.Detail == id+" "+work.ExchangeRefused && g.To == sender.Cooperator()
			}) {
				t.Fatalf("the cooperator of the sender is not told: %+v", sender.Signals)
			}
			if tc.audience != nil && tc.audience.err == nil {
				for _, w := range []string{testWorkID, peer} {
					if want := tc.audience.outcomes[w] == ""; r.st.states[w].Work.Exchange != want {
						t.Fatalf("the exchange of %s is %v after the answer, want %v", w, r.st.states[w].Work.Exchange, want)
					}
				}
			}
		})
	}
	t.Run("no answer", func(t *testing.T) {
		r, exec := cooperatorRig(t)
		src := r.st.states[testWorkID]
		src.Work.Handoff, src.Work.Exchange = true, true
		other := src
		other.Work.ID = peer
		r.st.states[peer] = other
		r.deliver.WithExchangeAudience(&audienceStub{err: errors.New("core unreachable")})
		next, _, outs, err := src.SendToWork(work.SendToWorkInput{CommandRef: "send", Origin: threadcore.OriginAgent, ExecutionRequestID: exec, TargetWorkID: peer, Kind: work.ExchangeNote, Text: "Wait.", NowMs: 5_000})
		if err != nil {
			t.Fatal(err)
		}
		r.st.states[testWorkID] = next
		if err := r.deliver.deliverExchange(context.Background(), testWorkID, outs[0].ExecutionRequestID); err == nil {
			t.Fatal("no answer of Core delivered or refused the exchange")
		}
		if x, _ := r.st.states[testWorkID].Exchange(outs[0].ExecutionRequestID); x.State != work.ExchangeSent || len(r.st.states[peer].Exchanges) != 0 {
			t.Fatalf("after no answer: %+v", x)
		}
	})
}

// announcingRegistrar confirms a registration and, as the handler of the answer of Core does, turns on the protocol of version 8 of the work
// in the store: the work read before the registration does not have it yet.
type announcingRegistrar struct{ st *memStore }

func (a announcingRegistrar) Register(_ context.Context, w work.Work) error {
	st := a.st.states[w.ID]
	st.Work.Coop, st.Work.Handoff = true, true
	a.st.states[w.ID] = st
	return nil
}

// TestARegisteredWorkAsksCoreForItsAudience (IMPL-072 A8, D-148 item 9; review a8-4 P2): after a registration of a work of the protocol of version 8
// with a cooperator, Core is asked about its audience and its answer turns the exchange of the work on or off; the answer to the registration itself
// never does. A new work has the protocol only from the answer to its registration, so it is asked too.
func TestARegisteredWorkAsksCoreForItsAudience(t *testing.T) {
	r, _ := cooperatorRig(t)
	ctx := context.Background()
	st := r.st.states[testWorkID]
	st.Work.Handoff, st.Work.Exchange = false, false
	r.st.states[testWorkID] = st
	core := &audienceStub{}
	d := NewDeliver(r.st, r.box, announcingRegistrar{st: r.st}, nil, r.results).WithExchangeAudience(core)
	if err := d.register(ctx, testWorkID); err != nil {
		t.Fatal(err)
	}
	if !r.st.states[testWorkID].Work.Exchange || len(core.asked) != 1 || core.asked[0][0] != testWorkID {
		t.Fatalf("after the first registration of a personal work: %v %+v", r.st.states[testWorkID].Work.Exchange, core.asked)
	}
	core.outcomes = map[string]string{testWorkID: workbridgev1.ExchangeAudienceNotPersonal}
	if err := d.register(ctx, testWorkID); err != nil {
		t.Fatal(err)
	}
	if r.st.states[testWorkID].Work.Exchange {
		t.Fatal("a work whose conversation has another person keeps its exchange")
	}
}

// TestARepeatedDeliveryOfAReceivedExchangeOnlySettlesIt (IMPL-072 A8; review a8-4 P2): when the other work holds the exchange already (an earlier
// pass delivered it and lost the outcome), the repeated delivery records it delivered without asking Core again: a changed audience or a Core that
// does not answer does not turn a delivered exchange into a refused one.
func TestARepeatedDeliveryOfAReceivedExchangeOnlySettlesIt(t *testing.T) {
	const peer = "00000000-0000-4000-8000-0000000000b2"
	for name, later := range map[string]*audienceStub{
		"not personal now": {outcomes: map[string]string{peer: workbridgev1.ExchangeAudienceNotPersonal}},
		"no answer now":    {err: errors.New("core unreachable")},
	} {
		t.Run(name, func(t *testing.T) {
			r, exec := cooperatorRig(t)
			ctx := context.Background()
			src := r.st.states[testWorkID]
			src.Work.Handoff, src.Work.Exchange = true, true
			other := src
			other.Work.ID, other.Exchanges = peer, nil
			r.st.states[peer] = other
			r.deliver.WithExchangeAudience(&audienceStub{}).WithClock(&stepClock{now: time.UnixMilli(5_100)})
			next, _, outs, err := src.SendToWork(work.SendToWorkInput{CommandRef: "send", Origin: threadcore.OriginAgent, ExecutionRequestID: exec, TargetWorkID: peer, Kind: work.ExchangeNote, Text: "Done.", NowMs: 5_000})
			if err != nil {
				t.Fatal(err)
			}
			id := outs[0].ExecutionRequestID
			r.st.states[testWorkID] = next
			if err := r.deliver.deliverExchange(ctx, testWorkID, id); err != nil {
				t.Fatal(err)
			}
			// The outcome recorded in the sender is lost.
			r.st.states[testWorkID] = next
			delete(r.st.receipts, receiptKey(testWorkID, "wx-settle:"+id))
			r.deliver.WithExchangeAudience(later)
			if err := r.deliver.deliverExchange(ctx, testWorkID, id); err != nil {
				t.Fatalf("the repeated delivery: %v", err)
			}
			if x, _ := r.st.states[testWorkID].Exchange(id); x.State != work.ExchangeDelivered || x.Reason != "" {
				t.Fatalf("the sender keeps %+v, want delivered", x)
			}
			if len(later.asked) != 0 {
				t.Fatalf("Core was asked again: %+v", later.asked)
			}
		})
	}
}

// TestAReceiptCarriesTheWordsOfARefusalOnlyWithAConfirmedAudience (IMPL-072 A8, D-148 item 9; review a8-4 P1): a receipt carries the state of the
// exchange and a code of the delivery always; the words of the cooperator that refused it pass only when Core confirms the audience of both works
// now, and otherwise the state passes without them; no answer keeps the receipt; a receipt the other work has already taken asks nothing.
func TestAReceiptCarriesTheWordsOfARefusalOnlyWithAConfirmedAudience(t *testing.T) {
	const sender = "00000000-0000-4000-8000-0000000000b2"
	id := "wx-" + strings.Repeat("d", 32)
	for name, tc := range map[string]struct {
		core    *audienceStub
		reason  string
		failed  bool
		refused bool
	}{
		"allowed":      {core: &audienceStub{}, reason: "Out of scope.", refused: true},
		"not personal": {core: &audienceStub{outcomes: map[string]string{sender: workbridgev1.ExchangeAudienceNotPersonal}}, reason: "", refused: true},
		"no answer":    {core: &audienceStub{err: errors.New("core unreachable")}, failed: true},
	} {
		t.Run(name, func(t *testing.T) {
			r, _ := cooperatorRig(t)
			ctx := context.Background()
			recv := r.st.states[testWorkID]
			recv.Exchanges = []work.Exchange{{ID: id, PeerWorkID: sender, Kind: work.ExchangeRequest, Text: "Build it.", AuthorID: work.CooperatorID, State: work.ExchangeRefused, Reason: "Out of scope.", AtMs: 1, Seq: 1}}
			r.st.states[testWorkID] = recv
			src := recv
			src.Work.ID = sender
			src.Exchanges = []work.Exchange{{ID: id, Out: true, PeerWorkID: testWorkID, Kind: work.ExchangeRequest, Text: "Build it.", AuthorID: work.CooperatorID, State: work.ExchangeDelivered, AtMs: 1, Seq: 1}}
			r.st.states[sender] = src
			r.deliver.WithExchangeAudience(tc.core)
			err := r.deliver.deliverReceipt(ctx, testWorkID, id)
			if tc.failed {
				if x, _ := r.st.states[sender].Exchange(id); err == nil || x.State != work.ExchangeDelivered {
					t.Fatalf("no answer: %v %+v", err, x)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			x, _ := r.st.states[sender].Exchange(id)
			if x.State != work.ExchangeRefused || x.Reason != tc.reason {
				t.Fatalf("the sender keeps %+v, want refused with %q", x, tc.reason)
			}
			asked := len(tc.core.asked)
			if err := r.deliver.deliverReceipt(ctx, testWorkID, id); err != nil || len(tc.core.asked) != asked {
				t.Fatalf("a receipt taken already: %v, asked %d times", err, len(tc.core.asked))
			}
		})
	}
	// A code of the delivery is no words: it passes without a question.
	r, _ := cooperatorRig(t)
	recv := r.st.states[testWorkID]
	recv.Exchanges = []work.Exchange{{ID: id, PeerWorkID: sender, Kind: work.ExchangeRequest, Text: "x", AuthorID: work.CooperatorID, State: work.ExchangeShown, AtMs: 1, Seq: 1}}
	r.st.states[testWorkID] = recv
	src := recv
	src.Work.ID = sender
	src.Exchanges = []work.Exchange{{ID: id, Out: true, PeerWorkID: testWorkID, Kind: work.ExchangeRequest, Text: "x", AuthorID: work.CooperatorID, State: work.ExchangeDelivered, AtMs: 1, Seq: 1}}
	r.st.states[sender] = src
	core := &audienceStub{err: errors.New("core unreachable")}
	r.deliver.WithExchangeAudience(core)
	if err := r.deliver.deliverReceipt(context.Background(), testWorkID, id); err != nil || len(core.asked) != 0 {
		t.Fatalf("a receipt without words: %v, asked %+v", err, core.asked)
	}
	if x, _ := r.st.states[sender].Exchange(id); x.State != work.ExchangeShown {
		t.Fatalf("the sender keeps %+v", x)
	}
}
