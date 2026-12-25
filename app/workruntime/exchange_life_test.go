package workruntime

import (
	"context"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestTheLifeOfAnExchangeGoesToTheSenderAsReceipts (IMPL-072 A8 step 4, T25): a received request becomes shown once the cursor of the cooperator
// passed its record, whatever command of the work comes next; accept_exchange of coop4 makes it a task and ends the turn as a continue; each step is
// an exchange_receipt of the outbox, whose delivery moves the copy of the sending work forward, and a repeated delivery changes nothing.
func TestTheLifeOfAnExchangeGoesToTheSenderAsReceipts(t *testing.T) {
	r, exec := handoffRig(t, work.SchemaKindCoop4)
	ctx := context.Background()
	sender := "00000000-0000-4000-8000-0000000000b2"
	id := "wx-" + strings.Repeat("c", 32)
	st := r.st.states[testWorkID]
	st.Work.Exchange = true
	x := work.Exchange{ID: id, Out: true, PeerWorkID: testWorkID, Kind: work.ExchangeRequest, Text: "Build the API client.", AuthorID: work.CooperatorID, State: work.ExchangeDelivered, AtMs: 1, Seq: 1}
	got, evs, _, err := st.ReceiveExchange(work.ReceiveExchangeInput{CommandRef: "recv", Origin: threadcore.OriginSystem, FromWorkID: sender, FromOwnerID: st.Work.OwnerID, Exchange: x, NowMs: 2})
	if err != nil {
		t.Fatal(err)
	}
	got, cevs, _, err := got.ConfirmExchange(work.ConfirmExchangeInput{CommandRef: "conf", Origin: threadcore.OriginSystem, FromWorkID: sender, ExchangeID: id, Allowed: true})
	if err != nil {
		t.Fatal(err)
	}
	evs = append(evs, cevs...)
	got, _ = got.Settle(st, evs, work.SettleInput{CommandRef: "recv", Origin: threadcore.OriginSystem})
	src := got
	src.Work.ID, src.Exchanges = sender, []work.Exchange{x}
	r.st.states[sender] = src
	receipts := func() int {
		n := 0
		for _, p := range r.pending(t) {
			if p.Outgoing.Kind == work.OutgoingExchangeReceipt && p.WorkID == testWorkID && p.Outgoing.ExecutionRequestID == id {
				n++
			}
		}
		return n
	}

	// The cooperator was shown the record: the next command of the work, whatever it is, marks the exchange shown and asks for a receipt.
	for i := range got.Work.Participants {
		if got.Work.Participants[i].ID == work.CooperatorID {
			got.Work.Participants[i].InboxCursor = 1 << 40
		}
	}
	r.st.states[testWorkID] = got
	p, err := bind("Noop", map[string]string{"ref": "noop"}, "", func(s work.State) (work.State, []work.Event, []work.Outgoing, error) { return s, nil, nil, nil })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := commit(ctx, r.st, testWorkID, "noop", p.settle(settleEnv{ref: "noop", origin: threadcore.OriginSystem})); err != nil {
		t.Fatal(err)
	}
	if x, _ := r.st.states[testWorkID].Exchange(id); x.State != work.ExchangeShown || receipts() != 1 {
		t.Fatalf("shown: %+v, %d receipts", x, receipts())
	}
	if err := r.deliver.deliverReceipt(ctx, testWorkID, id); err != nil {
		t.Fatal(err)
	}
	if x, _ := r.st.states[sender].Exchange(id); x.State != work.ExchangeShown {
		t.Fatalf("the sender keeps %+v", x)
	}

	// accept_exchange of the cooperator makes the task, ends its turn as a continue and asks for the next receipt.
	h := &workbridgev1.ActionHandoff{Done: "Took the request.", Next: "Assign it."}
	if _, err := r.report(t, exec, action(t, workbridgev1.Action{Action: workbridgev1.ActionAcceptExchange, ExchangeID: id, Handoff: h})); err != nil {
		t.Fatal(err)
	}
	if att := r.attemptOf(t, exec); att.Outcome != work.OutcomeContinued {
		t.Fatalf("accept_exchange ended %q (%q %q)", att.Outcome, att.FailureReason, att.RefusalCode)
	}
	ax, _ := r.st.states[testWorkID].Exchange(id)
	if it, ok := r.st.states[testWorkID].Item(ax.ItemID); ax.State != work.ExchangeAccepted || !ok || !strings.Contains(it.Goal, "Build the API client.") || receipts() != 2 {
		t.Fatalf("accepted: %+v %+v, %d receipts", ax, it, receipts())
	}
	for range 2 {
		if err := r.deliver.deliverReceipt(ctx, testWorkID, id); err != nil {
			t.Fatal(err)
		}
	}
	if x, _ := r.st.states[sender].Exchange(id); x.State != work.ExchangeAccepted {
		t.Fatalf("the sender keeps %+v", x)
	}
	// A receipt to a work that left this store ends quietly.
	delete(r.st.states, sender)
	if err := r.deliver.deliverReceipt(ctx, testWorkID, id); err != nil {
		t.Fatalf("a receipt to a work that is gone: %v", err)
	}
	// A schema before coop4 has none of the actions of the life of an exchange.
	for _, name := range []string{workbridgev1.ActionAcceptExchange, workbridgev1.ActionAcceptExchangeResult, workbridgev1.ActionRefuseExchange} {
		if err := allowedBySchema(work.SchemaKindCoop3, workbridgev1.Action{Action: name, ExchangeID: id}); err == nil {
			t.Errorf("coop3 takes %s", name)
		}
	}
}
