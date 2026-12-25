package worksqlite

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestSignalMembersAppearOnlyWhenSet (10E-3): the signals, the hold, its end, the progress of the cooperator, the reason of a
// failed attempt and the time of a question are written when the transition carries them, and a transition that carries none
// is the bytes it was.
func TestSignalMembersAppearOnlyWhenSet(t *testing.T) {
	prev, next := legacyPair()
	raw, err := encodeChanges(changedPayload(prev, true, next))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{`"signals"`, `"hold"`, `"holdEnded"`, `"progress"`, `"askedAtMs"`} {
		if strings.Contains(string(raw), name) {
			t.Errorf("a member of the signals leaked into the payload of a plain transition: %s\n%s", name, raw)
		}
	}

	next.Attempts[0].Outcome, next.Attempts[0].FailureReason = work.OutcomeFailed, "tool crashed"
	next.Questions = []work.Question{{ID: "q1", ItemID: "i1", AskedBy: "p1", Text: "which?", AddressedTo: "p2", Seq: 5, AskedAtMs: 777}}
	next.Signals = []work.Signal{{ID: "sig:3.0", Kind: work.SignalRepeatedFailure, ItemID: "i1", BasisSeq: 3, To: "p1", Detail: "tool crashed", Seq: 3}}
	next.Hold = &work.WorkHold{Reason: work.WorkHoldLimits, UntilMs: 99, Seq: 3}
	next.Progress = &work.CoopProgress{Idle: 1, Paused: true, Kinds: []work.SignalKind{work.SignalNoProgress}, LastAttempt: "a1"}
	raw, err = encodeChanges(changedPayload(prev, true, next))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"failureReason":"tool crashed"`, `"askedAtMs":777`,
		`"signals":[{"id":"sig:3.0","kind":"repeated_failure","itemId":"i1","basisSeq":3,"to":"p1","detail":"tool crashed","seq":3}]`,
		`"hold":{"reason":"limits_exhausted","untilMs":99,"seq":3}`,
		`"progress":{"idle":1,"paused":true,"pauseReason":"no_progress","kinds":["no_progress"],"lastAttempt":"a1"}`,
	} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("payload lacks %s:\n%s", want, raw)
		}
	}
	if strings.Contains(string(raw), "holdEnded") {
		t.Errorf("a hold that begins is no end of a hold:\n%s", raw)
	}

	// Only what the transition added is written: the signal of the previous state is not repeated, and the end of a hold is
	// marked and carries no hold.
	later := next
	later.Signals = append(append([]work.Signal(nil), next.Signals...), work.Signal{ID: "sig:5.0", Kind: work.SignalOverdue, BasisSeq: 5, Seq: 5})
	later.Hold = nil
	raw, err = encodeChanges(changedPayload(next, true, later))
	if err != nil {
		t.Fatal(err)
	}
	var p workbridgev1.Payload
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatal(err)
	}
	if len(p.Signals) != 1 || p.Signals[0].ID != "sig:5.0" || p.Hold != nil || !p.HoldEnded || p.Progress != nil {
		t.Fatalf("payload = %+v, want the new signal and the end of the hold", p)
	}
}

// TestPayloadRefusesMoreSignalsThanCoreTakes: a list of signals above the bound of Core is refused on this side too, so the
// command writes nothing instead of leaving an event Core would never accept.
func TestPayloadRefusesMoreSignalsThanCoreTakes(t *testing.T) {
	sp := emptyStatePayload()
	for i := range workbridgev1.MaxPayloadListEntries + 1 {
		sp.Signals = append(sp.Signals, signalPayload{ID: "s" + strconv.Itoa(i), Kind: string(work.SignalOverdue)})
	}
	if _, err := encodeChanges(sp); !errors.Is(err, errPayloadBound) {
		t.Fatalf("encode of %d signals: %v, want the bound of Core", len(sp.Signals), err)
	}
}

// TestSnapshotChunksCarrySignalsHoldAndProgress: a baseline holds every signal, the hold and the progress, and cuts the
// signals by number at the bound of Core, so each chunk is one Core accepts.
func TestSnapshotChunksCarrySignalsHoldAndProgress(t *testing.T) {
	_, next := legacyPair()
	chunks, err := snapshotChunks(next)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"signals", "hold", "progress"} {
		if strings.Contains(string(chunks[0]), name) {
			t.Fatalf("the chunk of a state without them has a %s member:\n%s", name, chunks[0])
		}
	}
	const total = workbridgev1.MaxPayloadListEntries + 5
	for i := range total {
		next.Signals = append(next.Signals, work.Signal{ID: "sig:" + strconv.Itoa(i), Kind: work.SignalOverdue, BasisSeq: int64(i), Seq: int64(i)})
	}
	next.Hold = &work.WorkHold{Reason: work.WorkHoldLimits, UntilMs: 5, Seq: 1}
	next.Progress = &work.CoopProgress{Idle: 3, LastAttempt: "a1"}
	chunks, err = snapshotChunks(next)
	if err != nil {
		t.Fatal(err)
	}
	var signals, holds, progresses int
	for _, c := range chunks {
		var p workbridgev1.Payload
		if err := json.Unmarshal(c, &p); err != nil {
			t.Fatal(err)
		}
		if len(p.Signals) > workbridgev1.MaxPayloadListEntries || len(c) > snapshotBudget+4<<10 {
			t.Fatalf("a chunk holds %d signals in %d bytes", len(p.Signals), len(c))
		}
		signals += len(p.Signals)
		if p.Hold != nil {
			holds++
		}
		if p.Progress != nil {
			progresses++
		}
	}
	if signals != total || holds != 1 || progresses != 1 || len(chunks) < 2 {
		t.Fatalf("%d signals, %d holds, %d progresses in %d chunks", signals, holds, progresses, len(chunks))
	}
}

func TestEqualHoldAndProgress(t *testing.T) {
	h := &work.WorkHold{Reason: work.WorkHoldLimits, UntilMs: 1}
	moved := *h
	moved.UntilMs = 2
	if holdEqual(h, &moved) || holdEqual(h, nil) || !holdEqual(nil, nil) || !holdEqual(h, &work.WorkHold{Reason: work.WorkHoldLimits, UntilMs: 1}) {
		t.Fatal("holdEqual")
	}
	p := &work.CoopProgress{Idle: 1, Kinds: []work.SignalKind{work.SignalOverdue}}
	if progressEqual(p, &work.CoopProgress{Idle: 1}) || progressEqual(p, nil) || !progressEqual(nil, nil) || !progressEqual(p, &work.CoopProgress{Idle: 1, Kinds: []work.SignalKind{work.SignalOverdue}}) {
		t.Fatal("progressEqual")
	}
	a, b := work.Attempt{ID: "a"}, work.Attempt{ID: "a", FailureReason: "x"}
	if attemptScalarsEqual(a, b) {
		t.Fatal("a failure reason is a change of the attempt")
	}
}

// TestMovedSeqIsNotSent (F-010): MovedSeq is kept by the host for the rule about repeated observations, so the payload of a
// progress is the bytes it was with and without it, and a transition that changes only it names no progress to Core.
func TestMovedSeqIsNotSent(t *testing.T) {
	if progressEqual(&work.CoopProgress{MovedSeq: 1}, &work.CoopProgress{}) {
		t.Fatal("progressEqual ignores MovedSeq")
	}
	prev, next := legacyPair()
	prev.Progress = &work.CoopProgress{Idle: 2, LastAttempt: "a1"}
	next.Progress = &work.CoopProgress{Idle: 2, LastAttempt: "a1", MovedSeq: 9}
	if sp := changedPayload(prev, true, next); sp.Progress != nil {
		t.Fatalf("a change of only MovedSeq named a progress: %+v", sp.Progress)
	}
	next.Progress.Idle = 3
	sp := changedPayload(prev, true, next)
	if sp.Progress == nil {
		t.Fatal("a change of Idle named no progress")
	}
	withSeq, err := json.Marshal(sp.Progress)
	if err != nil {
		t.Fatal(err)
	}
	p := progressOf(work.CoopProgress{Idle: 3, LastAttempt: "a1"})
	without, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if string(withSeq) != string(without) || strings.Contains(string(withSeq), "oved") {
		t.Fatalf("progress payload %s, want the one without MovedSeq %s", withSeq, without)
	}
}
