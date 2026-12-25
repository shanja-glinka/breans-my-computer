package hostworker

import (
	"os"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
)

// strictSessionInTurn is a session that works in turn-1 and holds the strict input c, which waits for the prior input b.
func strictSessionInTurn(b *loopInput) *loopSession {
	s := &loopSession{st: loopState{LastSeq: 1, ActiveTurn: "turn-1", Inputs: map[string]*loopInput{}, Done: map[string]time.Time{}}}
	s.st.Inputs["b"] = b
	s.st.Inputs["c"] = queuedStrict("c", 2, "b", time.Now().Add(-time.Hour))
	return s
}

// TestStrictInputWaitsForAnUnknownPriorOnlyOutsideItsTurn: a prior input in outcome_unknown is still open while the session works in a
// turn, given or not, and is settled once the turn ends (IMPL-083 phase 5 F11).
func TestStrictInputWaitsForAnUnknownPriorOnlyOutsideItsTurn(t *testing.T) {
	for _, given := range []bool{false, true} {
		b := queuedStrict("b", 1, "", time.Now().Add(-time.Hour))
		b.Status, b.Given = loopv1.StatusOutcomeUnknown, given
		s := strictSessionInTurn(b)
		if got, _ := s.next(); got != nil {
			t.Fatalf("given=%t: gave %s while the turn of its unknown prior runs", given, got.Args.Input.CommandID)
		}
		s.st.ActiveTurn = ""
		if got, _ := s.next(); got == nil || got.Args.Input.CommandID != "c" {
			t.Fatalf("given=%t: after the turn gave %+v, want c", given, got)
		}
	}
}

// TestReportedUnknownPriorIsNotPrunedInsideATurn: a reported input of an unknown outcome is not turned into a done mark while the
// session works in a turn, so the strict input after it still waits for the turn to end; once the turn ends it may go (IMPL-083 phase 5
// R2-ORCH-13).
func TestReportedUnknownPriorIsNotPrunedInsideATurn(t *testing.T) {
	b := queuedStrict("b", 1, "", time.Now().Add(-time.Hour))
	b.Status, b.Given, b.Reported = loopv1.StatusOutcomeUnknown, true, loopv1.StatusOutcomeUnknown
	s := strictSessionInTurn(b)
	if s.prunable(b) {
		t.Fatal("a reported unknown input was pruned while the turn runs")
	}
	if got, _ := s.next(); got != nil {
		t.Fatalf("gave %s while the turn of its unknown prior runs", got.Args.Input.CommandID)
	}
	s.st.ActiveTurn = ""
	if !s.prunable(b) {
		t.Fatal("a reported unknown input stays after the turn ended")
	}
	done := b
	done.Status, done.Reported = loopv1.StatusDone, loopv1.StatusDone
	s.st.ActiveTurn = "turn-1"
	if !s.prunable(done) {
		t.Fatal("a reported done input is kept inside a turn")
	}
}

// TestStrictInputKeepsTheRuleOfEndedPriorsInsideATurn: an undelivered or done prior still settles the strict input while the session
// works in a turn (IMPL-083 phase 5 F11).
func TestStrictInputKeepsTheRuleOfEndedPriorsInsideATurn(t *testing.T) {
	undelivered := queuedStrict("b", 1, "", time.Now().Add(-time.Hour))
	undelivered.Status = loopv1.StatusUndelivered
	if got, _ := strictSessionInTurn(undelivered).next(); got == nil || got.Args.Input.CommandID != "c" {
		t.Fatalf("undelivered prior inside a turn: gave %+v, want c", got)
	}
	done := strictSessionInTurn(queuedStrict("b", 1, "", time.Now()))
	delete(done.st.Inputs, "b")
	done.st.Done["b"] = time.Now()
	if got, _ := done.next(); got == nil || got.Args.Input.CommandID != "c" {
		t.Fatalf("done prior inside a turn: gave %+v, want c", got)
	}
}

func TestRetiredPriorStillWaitsForLocalTurn(t *testing.T) {
	b := queuedStrict("b", 1, "", time.Now())
	b.Status = loopv1.StatusOutcomeUnknown
	s := strictSessionInTurn(b)
	s.st.Inputs["c"].Args.PriorCommandID = ""
	if got, _ := s.next(); got != nil {
		t.Fatal("gave input while an earlier uncertain turn is live")
	}
	s.st.ActiveTurn = ""
	if got, _ := s.next(); got == nil {
		t.Fatal("held input after turn ended")
	}
}

func TestPruneKeepsReferencedPrior(t *testing.T) {
	now := time.Now()
	l := NewAssistantLoops(AssistantLoopsConfig{Root: t.TempDir(), Now: func() time.Time { return now }})
	if err := os.MkdirAll(l.stateDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	s := strictSessionInTurn(queuedStrict("b", 1, "", now))
	s.key = "test"
	delete(s.st.Inputs, "b")
	s.st.Done["b"] = now.Add(-2 * loopDoneKeep)
	l.prune(s)
	if got, _ := s.next(); got == nil {
		t.Fatal("cleanup stranded queued input")
	}
	delete(s.st.Inputs, "c")
	l.prune(s)
	if len(s.st.Done) != 0 {
		t.Fatal("expired unreferenced marker retained")
	}
}

func TestLostSteerFencesOnlyItsActiveTurn(t *testing.T) {
	b := queuedStrict("b", 1, "", time.Now())
	b.Check, b.Given = true, true
	s := strictSessionInTurn(b)
	s.st.Inputs["c"].Args.PriorCommandID = ""
	if got, _ := s.next(); got != nil {
		t.Fatal("unconfirmed steer skipped")
	}
	b.Check, b.Status, b.TurnID = false, loopv1.StatusOutcomeUnknown, "old-turn"
	if got, _ := s.next(); got == nil {
		t.Fatal("prior from an ended turn blocked the new turn")
	}
}

func TestIssuedInputChecksMissingPredecessor(t *testing.T) {
	for _, reason := range []string{loopv1.ReasonPriorRetired, loopv1.ReasonStaleBasis} {
		t.Run(reason, func(t *testing.T) {
			barrier := &fakeBarrier{ttl: 1000, basisRefusal: reason}
			l := NewAssistantLoops(AssistantLoopsConfig{Root: t.TempDir(), Link: barrier})
			if err := os.MkdirAll(l.stateDir(), 0o700); err != nil {
				t.Fatal(err)
			}
			a := strictClaim(t, "hc-c", "c-input", 2, "missing")
			if reason == loopv1.ReasonStaleBasis {
				l.interrupt(t.Context(), "principal", loopv1.InterruptArgs{SessionKey: a.SessionKey, CommandID: a.Input.CommandID, Reason: "cancelled"})
			}
			l.queue("principal", a, "digest")
			s := sessionOf(t, l, a.SessionKey)
			if !l.giveNext(t.Context(), s) {
				t.Fatal("issued input remained blocked")
			}
			if got, _ := s.next(); reason == loopv1.ReasonPriorRetired && got == nil || reason == loopv1.ReasonStaleBasis && s.st.Inputs[a.Input.CommandID].Status != loopv1.StatusUndelivered {
				t.Fatalf("unexpected queue after %s", reason)
			}
			if len(barrier.basisChecks) != 1 || barrier.basisChecks[0].MissingPrior != "missing" || len(barrier.writes) != 0 {
				t.Fatal("order recheck must not grant a write")
			}
		})
	}
}

// TestWithdrawalOvertakesAssignment covers concurrent claims even with no session or free turn.
func TestWithdrawalOvertakesAssignment(t *testing.T) {
	cfg := AssistantLoopsConfig{Root: t.TempDir()}
	l := NewAssistantLoops(cfg)
	if err := os.MkdirAll(l.stateDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	a := strictClaim(t, "hc-b", "b", 1, "")
	a.Input.Kind = loopv1.KindAssignment
	stop := loopv1.InterruptArgs{
		SessionKey: a.SessionKey, CommandID: a.Input.CommandID, Reason: "cancelled",
		Withdrawal: &loopv1.InboxWithdrawal{ConversationID: a.ConversationID, AgentID: a.AgentID},
	}
	if got := l.interrupt(t.Context(), "principal", stop); got != loopv1.InvalidateWithdrawn {
		t.Fatalf("early withdrawal: %s", got)
	}
	restarted := NewAssistantLoops(cfg)
	if err := restarted.loadState(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, host := range []*AssistantLoops{l, restarted} {
		s := sessionOf(t, host, a.SessionKey)
		s.st.ActiveTurn = "live"
		host.queue("principal", a, "digest")
		b := strictClaim(t, "hc-c", "c", 2, "b")
		host.queue("principal", b, "next")
		if got, _ := s.next(); got == nil || got.Args.Input.CommandID != "c" || s.st.Inputs["b"] != nil {
			t.Fatal("late cancelled assignment blocked the next message")
		}
	}
}
