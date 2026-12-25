package workruntime

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// audienceSeq answers each question about the audience with the next stub, the last one again once they run out.
type audienceSeq struct {
	stubs []*audienceStub
	calls int
}

func (a *audienceSeq) ExchangeAudience(ctx context.Context, workIDs ...string) ([]workbridgev1.ExchangeAudience, error) {
	s := a.stubs[min(a.calls, len(a.stubs)-1)]
	a.calls++
	return s.ExchangeAudience(ctx, workIDs...)
}

// TestTheSecondQuestionAboutTheAudienceDecidesTheDelivery (IMPL-072 A8, D-148 item 9; review a8-6 P1): the receiving work records the exchange as
// pending, and only the answer of Core asked after that record delivers it. A person who joined between the two answers closes it in the receiving
// work without its words, the sender gets refused with the code and nobody's cooperator gets the words; no second answer keeps it pending and the
// request in the outbox, and the next pass that gets an answer ends it.
func TestTheSecondQuestionAboutTheAudienceDecidesTheDelivery(t *testing.T) {
	const peer = "00000000-0000-4000-8000-0000000000b2"
	allowed := &audienceStub{}
	joined := &audienceStub{outcomes: map[string]string{peer: workbridgev1.ExchangeAudienceNotPersonal}}
	silent := &audienceStub{err: errors.New("core unreachable")}
	setup := func(t *testing.T, core *audienceSeq) (*rig, string) {
		t.Helper()
		r, exec := cooperatorRig(t)
		src := r.st.states[testWorkID]
		src.Work.Handoff, src.Work.Exchange = true, true
		other := src
		other.Work.ID, other.Exchanges = peer, nil
		r.st.states[peer] = other
		r.deliver.WithExchangeAudience(core).WithClock(&stepClock{now: time.UnixMilli(5_100)})
		next, _, outs, err := src.SendToWork(work.SendToWorkInput{CommandRef: "send", Origin: threadcore.OriginAgent, ExecutionRequestID: exec, TargetWorkID: peer, Kind: work.ExchangeRequest, Text: "Private words.", NowMs: 5_000})
		if err != nil || len(outs) != 1 {
			t.Fatalf("send: %v %+v", err, outs)
		}
		r.st.states[testWorkID] = next
		return r, outs[0].ExecutionRequestID
	}
	told := func(s work.State, id string) bool {
		return slices.ContainsFunc(s.Signals, func(g work.Signal) bool { return g.Kind == work.SignalWorkExchange && g.Detail == id })
	}

	t.Run("a person joined between the answers", func(t *testing.T) {
		core := &audienceSeq{stubs: []*audienceStub{allowed, joined}}
		r, id := setup(t, core)
		if err := r.deliver.deliverExchange(context.Background(), testWorkID, id); err != nil {
			t.Fatal(err)
		}
		got := r.st.states[peer]
		y, ok := got.Exchange(id)
		if !ok || y.State != work.ExchangeRefused || y.Reason != work.ExchangeNotPersonal || y.Text != "" || told(got, id) {
			t.Fatalf("the receiving work keeps %+v (told %v)", y, told(got, id))
		}
		if x, _ := r.st.states[testWorkID].Exchange(id); x.State != work.ExchangeRefused || x.Reason != work.ExchangeNotPersonal {
			t.Fatalf("the sender keeps %+v", x)
		}
		if core.calls != 2 {
			t.Fatalf("Core was asked %d times, want 2", core.calls)
		}
	})

	t.Run("no second answer", func(t *testing.T) {
		core := &audienceSeq{stubs: []*audienceStub{allowed, silent}}
		r, id := setup(t, core)
		if err := r.deliver.deliverExchange(context.Background(), testWorkID, id); err == nil {
			t.Fatal("no second answer ended the delivery")
		}
		got := r.st.states[peer]
		if y, _ := got.Exchange(id); y.State != work.ExchangePending || told(got, id) {
			t.Fatalf("the receiving work keeps %+v", y)
		}
		if x, _ := r.st.states[testWorkID].Exchange(id); x.State != work.ExchangeSent {
			t.Fatalf("the sender keeps %+v", x)
		}
		// The next pass asks again; the record is not repeated, and the answer delivers it.
		core.stubs = []*audienceStub{allowed}
		core.calls = 0
		if err := r.deliver.deliverExchange(context.Background(), testWorkID, id); err != nil {
			t.Fatal(err)
		}
		got = r.st.states[peer]
		if y, _ := got.Exchange(id); y.State != work.ExchangeReceived || y.Text != "Private words." || !told(got, id) || len(got.Exchanges) != 1 {
			t.Fatalf("the receiving work keeps %+v", got.Exchanges)
		}
		if x, _ := r.st.states[testWorkID].Exchange(id); x.State != work.ExchangeDelivered {
			t.Fatalf("the sender keeps %+v", x)
		}
		if core.calls != 1 {
			t.Fatalf("the pass after a recorded exchange asked Core %d times, want 1 (the second question only)", core.calls)
		}
	})
}
