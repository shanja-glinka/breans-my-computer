package worksqlite_test

import (
	"context"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestTheExchangesOfAWorkSurviveTheStore (IMPL-072 A8): an exchange sent by the cooperator is written once, its settlement updates only its state, a
// received request moves forward to accepted with its task and never back, and all of it reads back after a restart.
func TestTheExchangesOfAWorkSurviveTheStore(t *testing.T) {
	ctx := context.Background()
	r := &nativeRig{dir: dataDir(t)}
	r.store = openStore(t, r.dir)
	w := work.Work{
		ID: workID, OwnerID: "owner", ConfigRevision: "wx-config", RepresentativeID: "lead", Coop: true,
		Participants: []work.Participant{{ID: "lead", AgentID: "agent-lead", Roles: []string{"member"}, DefaultRole: "member"}, {ID: work.CooperatorID, AgentID: "system:cooperator", Kind: work.ParticipantCooperator}},
		Roles:        []work.RoleSpec{{Key: "member"}}, Limits: work.Limits{MaxParallelPerParticipant: 1, MaxAttempts: 5, ContinuesPerItem: 5},
	}
	r.apply(t, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.RegisterWork(work.RegisterWorkInput{CommandRef: "wx-register", Origin: threadcore.OriginSystem, Work: w})
	})
	for _, set := range []func(context.Context, string) error{r.store.SetCoop, r.store.SetHandoff} {
		if err := set(ctx, workID); err != nil {
			t.Fatal(err)
		}
	}
	// The answer of Core about the audience turns the exchange off and on again; only it changes the flag (IMPL-072 A8, D-148 item 9).
	for _, allowed := range []bool{true, false, true} {
		if err := r.store.SetExchange(ctx, workID, allowed); err != nil {
			t.Fatal(err)
		}
		if st, err := r.store.Load(ctx, workID); err != nil || st.Work.Exchange != allowed {
			t.Fatalf("the exchange after the answer %v: %v %v", allowed, st.Work.Exchange, err)
		}
	}
	r.addTask(t, "coord-1", work.CooperatorID)
	r.start(t, work.CooperatorID, "wx-a1", "wx-ex1")
	st := r.apply(t, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.SendToWork(work.SendToWorkInput{CommandRef: "wx-send", Origin: threadcore.OriginAgent, ExecutionRequestID: "wx-ex1", TargetWorkID: "00000000-0000-4000-8000-0000000000b2", Kind: work.ExchangeRequest, Text: "Build the client.", NowMs: 5_000})
	})
	id := st.Exchanges[0].ID
	r.apply(t, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.SettleExchange(work.SettleExchangeInput{CommandRef: "wx-settle", Origin: threadcore.OriginSystem, ExchangeID: id, Reason: work.ExchangeNotHere})
	})
	// A request of another work is received, shown and taken as a task: its state moves forward and the task is kept with it (IMPL-072 A8 step 4).
	in := work.Exchange{ID: "wx-" + strings.Repeat("d", 32), Kind: work.ExchangeRequest, Text: "Write the docs.", AuthorID: work.CooperatorID, SourceItemID: "their-task", SourceTitle: "Document the API"}
	r.apply(t, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.ReceiveExchange(work.ReceiveExchangeInput{CommandRef: "wx-recv", Origin: threadcore.OriginSystem, FromWorkID: "00000000-0000-4000-8000-0000000000b2", FromOwnerID: "owner", Exchange: in, NowMs: 6_000})
	})
	r.apply(t, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.ConfirmExchange(work.ConfirmExchangeInput{CommandRef: "wx-conf", Origin: threadcore.OriginSystem, FromWorkID: "00000000-0000-4000-8000-0000000000b2", ExchangeID: in.ID, Allowed: true})
	})
	r.apply(t, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.NoteExchangeReceipt(work.ExchangeReceiptInput{CommandRef: "wx-rcpt", Origin: threadcore.OriginSystem, FromWorkID: "00000000-0000-4000-8000-0000000000b2", ExchangeID: in.ID, State: work.ExchangeShown})
	})
	r.apply(t, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.AcceptExchange(work.ExchangeActionInput{CommandRef: "wx-accept", Origin: threadcore.OriginAgent, ExecutionRequestID: "wx-ex1", ExchangeID: in.ID, ItemID: "item-wx"})
	})
	// A request the second question about the audience refused is closed without its words (review a8-6 P1, migration 0040).
	closed := work.Exchange{ID: "wx-" + strings.Repeat("f", 32), Kind: work.ExchangeRequest, Text: "Words of a group.", AuthorID: work.CooperatorID, SourceTitle: "Their group task"}
	r.apply(t, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.ReceiveExchange(work.ReceiveExchangeInput{CommandRef: "wx-recv-2", Origin: threadcore.OriginSystem, FromWorkID: "00000000-0000-4000-8000-0000000000b2", FromOwnerID: "owner", Exchange: closed, NowMs: 6_100})
	})
	if st, err := r.store.Load(ctx, workID); err != nil || st.Exchanges[2].State != work.ExchangePending || st.Exchanges[2].Text != closed.Text {
		t.Fatalf("the pending exchange: %+v %v", st.Exchanges, err)
	}
	r.apply(t, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.ConfirmExchange(work.ConfirmExchangeInput{CommandRef: "wx-conf-2", Origin: threadcore.OriginSystem, FromWorkID: "00000000-0000-4000-8000-0000000000b2", ExchangeID: closed.ID, Reason: work.ExchangeNotPersonal})
	})
	// A state that moves back is refused by the store, whatever the domain returned.
	if _, _, err := r.store.Apply(ctx, workID, "wx-back", "wx-back", func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		next := s
		next.Exchanges = append([]work.Exchange(nil), s.Exchanges...)
		next.Exchanges[1].State = work.ExchangeShown
		return next, nil, nil, nil
	}); err == nil {
		t.Fatal("an exchange moved back")
	}
	// Nothing of a pending exchange, nor of one the audience closed, left the computer: the journal never carried its words.
	events, err := r.store.JournalEvents(ctx, workID, 1, 500)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range events {
		if strings.Contains(string(e.Payload), "Words of a group.") || strings.Contains(string(e.Payload), "Their group task") {
			t.Fatalf("event %d carries the words of a closed exchange: %s", e.Seq, e.Payload)
		}
	}
	closeStore(t, r.store)
	reopened := openStore(t, r.dir)
	defer closeStore(t, reopened)
	got, err := reopened.Load(ctx, workID)
	if err != nil || len(got.Exchanges) != 3 {
		t.Fatalf("exchanges after the restart: %+v %v", got.Exchanges, err)
	}
	if x := got.Exchanges[2]; x.State != work.ExchangeRefused || x.Reason != work.ExchangeNotPersonal || x.Text != "" || x.SourceTitle != "" {
		t.Fatalf("the closed exchange after the restart: %+v", x)
	}
	if x := got.Exchanges[1]; x.Out || x.State != work.ExchangeAccepted || x.ItemID != "item-wx" || x.SourceTitle != "Document the API" {
		t.Fatalf("the received request after the restart: %+v", x)
	}
	if _, ok := got.Item("item-wx"); !ok {
		t.Fatal("the task of the request is lost")
	}
	if x := got.Exchanges[0]; x.ID != id || !x.Out || x.State != work.ExchangeRefused || x.Reason != work.ExchangeNotHere || x.Text != "Build the client." {
		t.Fatalf("exchange after the restart: %+v", x)
	}
}

// TestTheExportWithholdsTheWordsOfExchangesWhileCoreDoesNotAllowThem (IMPL-072 A8, D-148 item 9; review a8-5 P2): an event written while Core
// allowed the exchange of the work keeps the words in the journal, and the push reads it without them once Core took the exchange back: no text, no
// title of the source task; the state and the digest of the event stay. When Core allows the exchange again the words travel again.
func TestTheExportWithholdsTheWordsOfExchangesWhileCoreDoesNotAllowThem(t *testing.T) {
	ctx := context.Background()
	r := &nativeRig{dir: dataDir(t)}
	r.store = openStore(t, r.dir)
	defer closeStore(t, r.store)
	w := work.Work{
		ID: workID, OwnerID: "owner", ConfigRevision: "wx-config", RepresentativeID: "lead", Coop: true,
		Participants: []work.Participant{{ID: "lead", AgentID: "agent-lead", Roles: []string{"member"}, DefaultRole: "member"}, {ID: work.CooperatorID, AgentID: "system:cooperator", Kind: work.ParticipantCooperator}},
		Roles:        []work.RoleSpec{{Key: "member"}}, Limits: work.Limits{MaxParallelPerParticipant: 1, MaxAttempts: 5, ContinuesPerItem: 5},
	}
	r.apply(t, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.RegisterWork(work.RegisterWorkInput{CommandRef: "wx-register", Origin: threadcore.OriginSystem, Work: w})
	})
	for _, set := range []func(context.Context, string) error{r.store.SetCoop, r.store.SetHandoff} {
		if err := set(ctx, workID); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.store.SetExchange(ctx, workID, true); err != nil {
		t.Fatal(err)
	}
	r.addTask(t, "coord-1", work.CooperatorID)
	r.start(t, work.CooperatorID, "wx-a1", "wx-ex1")
	r.apply(t, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.SendToWork(work.SendToWorkInput{CommandRef: "wx-send", Origin: threadcore.OriginAgent, ExecutionRequestID: "wx-ex1", TargetWorkID: "00000000-0000-4000-8000-0000000000b2", Kind: work.ExchangeRequest, Text: "Private words.", NowMs: 5_000})
	})
	in := work.Exchange{ID: "wx-" + strings.Repeat("e", 32), Kind: work.ExchangeRequest, Text: "Their words.", AuthorID: work.CooperatorID, SourceItemID: "their-task", SourceTitle: "Their secret task"}
	r.apply(t, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.ReceiveExchange(work.ReceiveExchangeInput{CommandRef: "wx-recv", Origin: threadcore.OriginSystem, FromWorkID: "00000000-0000-4000-8000-0000000000b2", FromOwnerID: "owner", Exchange: in, NowMs: 6_000})
	})
	r.apply(t, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.ConfirmExchange(work.ConfirmExchangeInput{CommandRef: "wx-conf", Origin: threadcore.OriginSystem, FromWorkID: "00000000-0000-4000-8000-0000000000b2", ExchangeID: in.ID, Allowed: true})
	})
	// The request becomes a task: the task carries its origin, and its goal (the request) is words of the other work (review a8-6 P1).
	r.apply(t, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.AcceptExchange(work.ExchangeActionInput{CommandRef: "wx-accept", Origin: threadcore.OriginAgent, ExecutionRequestID: "wx-ex1", ExchangeID: in.ID, ItemID: "item-wx"})
	})
	words := []string{"Private words.", "Their words.", "Their secret task"}
	read := func() (string, map[int64]string) {
		t.Helper()
		events, err := r.store.JournalEvents(ctx, workID, 1, 500)
		if err != nil {
			t.Fatal(err)
		}
		var all strings.Builder
		digests := map[int64]string{}
		for _, e := range events {
			all.Write(e.Payload)
			digests[e.Seq] = e.Digest
		}
		return all.String(), digests
	}
	allowed, before := read()
	if !strings.Contains(allowed, `"fromExchange":"`+in.ID+`","fromWorkId":"00000000-0000-4000-8000-0000000000b2"`) {
		t.Fatal("the task made of the request does not carry its origin")
	}
	for _, w := range words {
		if !strings.Contains(allowed, w) {
			t.Fatalf("the journal of an allowed work lost %q", w)
		}
	}
	if err := r.store.SetExchange(ctx, workID, false); err != nil {
		t.Fatal(err)
	}
	withheld, after := read()
	for _, w := range words {
		if strings.Contains(withheld, w) {
			t.Fatalf("the export of a work Core no more allows keeps %q", w)
		}
	}
	if !strings.Contains(withheld, `"state":"received"`) || !strings.Contains(withheld, `"state":"sent"`) {
		t.Fatalf("the state of the exchanges is lost: %s", withheld)
	}
	for seq, d := range before {
		if after[seq] != d {
			t.Fatalf("the digest of seq %d changed", seq)
		}
	}
	if err := r.store.SetExchange(ctx, workID, true); err != nil {
		t.Fatal(err)
	}
	if again, _ := read(); again != allowed {
		t.Fatal("the words do not travel again once Core allows the exchange")
	}
}
