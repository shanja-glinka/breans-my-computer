package worksqlite_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestTransitionWritesPayloadTimeAndDigestAtomically checks that the journal event of a command keeps its payload, the
// time of the transaction and the digest of its bytes, and that a reopened store returns the same bytes and digest,
// so every push of the event carries the same content.
func TestTransitionWritesPayloadTimeAndDigestAtomically(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	w := sampleWork()
	st := work.State{Work: w, NextSeq: 2}
	events := []work.Event{{Seq: 1, Kind: work.EventWorkRegistered, CommandRef: "reg-1", Origin: threadcore.OriginSystem}}
	if _, _, err := store.Apply(ctx, w.ID, "reg-1", "fp-1", fixedTransition(st, events, nil)); err != nil {
		t.Fatalf("apply: %v", err)
	}
	got, err := store.JournalEvents(ctx, w.ID, 1, 10)
	if err != nil {
		t.Fatalf("journal: %v", err)
	}
	if len(got) != 1 || len(got[0].Payload) == 0 || !strings.Contains(string(got[0].Payload), `"work":`) {
		t.Fatalf("event has no payload carrying the work: %+v", got)
	}
	if want := testClock().Now().UTC().Format(time.RFC3339Nano); got[0].At != want {
		t.Fatalf("event time %q, want %q", got[0].At, want)
	}
	if len(got[0].Digest) != 64 {
		t.Fatalf("digest %q is not a sha256", got[0].Digest)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := openStore(t, dir)
	defer closeStore(t, reopened)
	again, err := reopened.JournalEvents(ctx, w.ID, 1, 10)
	if err != nil {
		t.Fatalf("journal after reopen: %v", err)
	}
	if len(again) != 1 || again[0].Digest != got[0].Digest || string(again[0].Payload) != string(got[0].Payload) {
		t.Fatalf("re-read event differs: %+v and %+v", again, got)
	}
}

// TestWriteBaselineChunksAStateLargerThanFourMiB checks that the baseline of a work whose texts exceed 4 MiB is a
// series of snapshot events with consecutive sequence numbers, framed by baseline_start and baseline_end, that each
// event stays within the payload bound, and that every message is carried exactly once.
func TestWriteBaselineChunksAStateLargerThanFourMiB(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	defer closeStore(t, store)
	w := sampleWork()
	st := work.State{Work: w, NextSeq: 2}
	events := []work.Event{{Seq: 1, Kind: work.EventWorkRegistered, CommandRef: "reg-1", Origin: threadcore.OriginSystem}}
	if _, _, err := store.Apply(ctx, w.ID, "reg-1", "fp-1", fixedTransition(st, events, nil)); err != nil {
		t.Fatalf("register: %v", err)
	}
	long := strings.Repeat("x", workbridgev1.MaxTextBytes)
	const messages = 70
	for i := range messages {
		cur, err := store.Load(ctx, w.ID)
		if err != nil {
			t.Fatalf("load: %v", err)
		}
		seq := cur.NextSeq
		id := fmt.Sprintf("m-%02d", i)
		cur.Messages = append(cur.Messages, work.Message{ID: id, AuthorID: "human", Text: long, Seq: seq})
		cur.NextSeq = seq + 1
		ev := []work.Event{{Seq: seq, Kind: work.EventMessageAccepted, CommandRef: id, Origin: threadcore.OriginHuman}}
		if _, _, err := store.Apply(ctx, w.ID, id, "fp-"+id, fixedTransition(cur, ev, nil)); err != nil {
			t.Fatalf("message %d: %v", i, err)
		}
	}
	before, err := store.Load(ctx, w.ID)
	if err != nil {
		t.Fatalf("load before baseline: %v", err)
	}
	start, err := store.WriteBaseline(ctx, w.ID)
	if err != nil {
		t.Fatalf("baseline: %v", err)
	}
	if start != before.NextSeq {
		t.Fatalf("baseline starts at %d, want the next sequence %d", start, before.NextSeq)
	}
	got, err := store.JournalEvents(ctx, w.ID, start, 1000)
	if err != nil {
		t.Fatalf("journal: %v", err)
	}
	if len(got) < 7 || got[0].Kind != workbridgev1.EventBaselineStart || got[len(got)-1].Kind != workbridgev1.EventBaselineEnd {
		t.Fatalf("baseline is not framed: %d events", len(got))
	}
	snapshots, carried := 0, 0
	for i, e := range got {
		if e.Seq != start+int64(i) {
			t.Fatalf("event %d has seq %d, want %d", i, e.Seq, start+int64(i))
		}
		if len(e.Payload) > workbridgev1.MaxEventPayloadBytes {
			t.Fatalf("event %d payload of %d bytes exceeds the bound", e.Seq, len(e.Payload))
		}
		if e.Kind == "baseline_snapshot" {
			snapshots++
			carried += strings.Count(string(e.Payload), `"id":"m-`)
		}
	}
	if snapshots < 5 {
		t.Fatalf("%d snapshot events for more than 4 MiB of texts, want at least 5", snapshots)
	}
	if carried != messages {
		t.Fatalf("snapshots carry %d messages, want %d", carried, messages)
	}
	after, err := store.Load(ctx, w.ID)
	if err != nil {
		t.Fatalf("load after baseline: %v", err)
	}
	if after.NextSeq != start+int64(len(got)) {
		t.Fatalf("next sequence %d, want %d", after.NextSeq, start+int64(len(got)))
	}
	status, err := store.Projection(ctx, w.ID)
	if err != nil || status.State != "" {
		t.Fatalf("projection state after baseline: %+v, %v", status, err)
	}
}

// TestClarifyEmitsTheMessageAssociationWithoutItsText checks review B3b-machine F5 at the journal: a clarification that
// links a kept message to an item writes the message again with its new item and without its text, which Core keeps
// once, and the stored state keeps the link.
func TestClarifyEmitsTheMessageAssociationWithoutItsText(t *testing.T) {
	ctx := context.Background()
	store := openStore(t, dataDir(t))
	defer closeStore(t, store)
	w := sampleWork()
	reg := []work.Event{{Seq: 1, Kind: work.EventWorkRegistered, CommandRef: "reg-1", Origin: threadcore.OriginSystem}}
	if _, _, err := store.Apply(ctx, w.ID, "reg-1", "fp-reg", fixedTransition(work.State{Work: w, NextSeq: 2}, reg, nil)); err != nil {
		t.Fatalf("register: %v", err)
	}
	unclear := work.Message{ID: "m-1", AuthorID: "human", Text: "unclear text", Seq: 2, NeedsClarification: true}
	accepted := []work.Event{{Seq: 2, Kind: work.EventMessageNeedsClarification, CommandRef: "msg-1", Origin: threadcore.OriginHuman}}
	if _, _, err := store.Apply(ctx, w.ID, "msg-1", "fp-msg", fixedTransition(work.State{Work: w, Messages: []work.Message{unclear}, NextSeq: 3}, accepted, nil)); err != nil {
		t.Fatalf("kept message: %v", err)
	}
	clarified := unclear
	clarified.ItemID, clarified.NeedsClarification = "item-1", false
	clarify := []work.Event{{Seq: 3, Kind: work.EventMessageClarified, ItemID: "item-1", CommandRef: "clar-1", Origin: threadcore.OriginHuman}}
	if _, _, err := store.Apply(ctx, w.ID, "clar-1", "fp-clar", fixedTransition(work.State{Work: w, Messages: []work.Message{clarified}, NextSeq: 4}, clarify, nil)); err != nil {
		t.Fatalf("clarify: %v", err)
	}

	got, err := store.JournalEvents(ctx, w.ID, 3, 1)
	if err != nil || len(got) != 1 {
		t.Fatalf("clarification event: %+v, %v", got, err)
	}
	var p workbridgev1.Payload
	if err := json.Unmarshal(got[0].Payload, &p); err != nil {
		t.Fatalf("payload: %v", err)
	}
	if len(p.Messages) != 1 || p.Messages[0].ID != "m-1" || p.Messages[0].ItemID != "item-1" || p.Messages[0].NeedsClarification {
		t.Fatalf("clarification payload messages %+v: the new association is missing", p.Messages)
	}
	if p.Messages[0].Text != nil {
		t.Fatalf("clarification payload repeats the message text: %+v", p.Messages[0].Text)
	}
	kept, err := store.JournalEvents(ctx, w.ID, 2, 1)
	if err != nil || len(kept) != 1 {
		t.Fatalf("kept event: %+v, %v", kept, err)
	}
	var first workbridgev1.Payload
	if err := json.Unmarshal(kept[0].Payload, &first); err != nil || len(first.Messages) != 1 || first.Messages[0].Text == nil {
		t.Fatalf("the kept message was not written with its text: %+v, %v", first.Messages, err)
	}
	st, err := store.Load(ctx, w.ID)
	if err != nil || len(st.Messages) != 1 || st.Messages[0].ItemID != "item-1" {
		t.Fatalf("stored state %+v, %v: the association was not stored", st.Messages, err)
	}
}

// TestTailIsTheLastJournalSequence checks the tail the push compares Core's position with: the last stored sequence, 0
// for a work without events, and ErrUnknownWork for a work the store does not hold.
func TestTailIsTheLastJournalSequence(t *testing.T) {
	ctx := context.Background()
	store := openStore(t, dataDir(t))
	defer closeStore(t, store)
	if _, err := store.Tail(ctx, "no-such-work"); !errors.Is(err, workstate.ErrUnknownWork) {
		t.Fatalf("tail of an unknown work: %v", err)
	}
	w := sampleWork()
	reg := []work.Event{{Seq: 1, Kind: work.EventWorkRegistered, CommandRef: "reg-1", Origin: threadcore.OriginSystem}}
	if _, _, err := store.Apply(ctx, w.ID, "reg-1", "fp-reg", fixedTransition(work.State{Work: w, NextSeq: 2}, reg, nil)); err != nil {
		t.Fatalf("register: %v", err)
	}
	if tail, err := store.Tail(ctx, w.ID); err != nil || tail != 1 {
		t.Fatalf("tail after one event %d, %v; want 1", tail, err)
	}
}
