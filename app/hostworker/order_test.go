package hostworker

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
)

// strictSettle is how long a test lets a session settle before it checks that a strict input has not moved.
const strictSettle = 40 * time.Millisecond

// strictClaim is the protected claim of one input of session s1 with its seq and the prior input it waits for (IMPL-083 phase 5 R3-03).
func strictClaim(t *testing.T, hostCommandID, inputID string, seq int64, prior string) loopv1.InputArgs {
	t.Helper()
	a := protectedClaim(t, hostCommandID, 7)
	a.Input.CommandID, a.Input.Seq, a.Input.Text = inputID, seq, "text "+inputID
	a.StrictOrder, a.PriorCommandID = true, prior
	return a
}

// startStrictLoops starts a host whose protected inputs are served by the guarded agent.
func startStrictLoops(t *testing.T, barrier *fakeBarrier, server guardedServer, reports *loopReports) *AssistantLoops {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	loops := NewAssistantLoops(AssistantLoopsConfig{
		Launcher: guardedLauncher{server: server}, Link: barrier, Report: reports.report, Root: t.TempDir(),
		Server: func(context.Context, string) (ports.AgentServerSpec, func() error, error) {
			return ports.AgentServerSpec{}, nil, nil
		},
		WriteFence: func(string) bool { return true }, Log: slog.New(slog.DiscardHandler),
	})
	if err := loops.Start(ctx); err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); _ = loops.Close() })
	return loops
}

// sessionOf returns the running session of a host by its key.
func sessionOf(t *testing.T, loops *AssistantLoops, key string) *loopSession {
	t.Helper()
	loops.mu.Lock()
	defer loops.mu.Unlock()
	s := loops.sessions[key]
	if s == nil {
		t.Fatalf("no session %s", key)
	}
	return s
}

// startedAt is the position of the first call that starts or steers the input, or -1.
func startedAt(calls []string, inputID string) int {
	for i, c := range calls {
		if strings.HasPrefix(c, "start_turn:"+inputID+":") || c == "steer:"+inputID {
			return i
		}
	}
	return -1
}

// TestStrictInputWaitsForItsPriorInput: a strict input whose prior input is missing is not given, however long it waits; once the
// prior input arrives it is given after it.
func TestStrictInputWaitsForItsPriorInput(t *testing.T) {
	barrier := &fakeBarrier{ttl: 1000}
	server := guardedServer{newFakeAgentServer()}
	reports := &loopReports{by: map[string][]loopv1.InputResult{}}
	loops := startStrictLoops(t, barrier, server, reports)
	c := strictClaim(t, "hc-c", "c-input", 2, "b-input")
	sendProtectedClaim(t, loops, c, loopv1.CommandInputTools)
	eventually(t, "c queued", func() bool { return reports.last("hc-c").Status == loopv1.StatusQueued })
	time.Sleep(10 * strictSettle)
	if got := reports.last("hc-c").Status; got != loopv1.StatusQueued {
		t.Fatalf("c went %s before its prior input arrived", got)
	}
	b := strictClaim(t, "hc-b", "b-input", 1, "")
	sendProtectedClaim(t, loops, b, loopv1.CommandInputTools)
	eventually(t, "b delivered", func() bool { return reports.last("hc-b").Status == loopv1.StatusDelivered })
	// c joins the turn of b by steer when b's turn is still running, and starts its own turn otherwise.
	eventually(t, "c given", func() bool {
		st := reports.last("hc-c").Status
		return st == loopv1.StatusDelivered || st == loopv1.StatusSteered
	})
	calls := server.history()
	if ib, ic := startedAt(calls, "b-input"), startedAt(calls, "c-input"); ib < 0 || ic < 0 || ib > ic {
		t.Fatalf("agent calls %v: b at %d, c at %d", calls, ib, ic)
	}
}

// TestStrictQueuedReportNamesTheDigestOfTheReceivedArguments: the queued report of a strict input carries the canonical digest of
// the arguments the host received and the receipt ID of its host command.
func TestStrictQueuedReportNamesTheDigestOfTheReceivedArguments(t *testing.T) {
	barrier := &fakeBarrier{ttl: 1000}
	server := guardedServer{newFakeAgentServer()}
	reports := &loopReports{by: map[string][]loopv1.InputResult{}}
	loops := startStrictLoops(t, barrier, server, reports)
	c := strictClaim(t, "hc-c", "c-input", 2, "b-input")
	raw, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	want, err := loopv1.ArgsDigest(raw)
	if err != nil {
		t.Fatal(err)
	}
	sendProtectedClaim(t, loops, c, loopv1.CommandInputTools)
	eventually(t, "c queued", func() bool { return reports.last("hc-c").Status == loopv1.StatusQueued })
	if got := reports.last("hc-c"); got.Inbox == nil || got.Inbox.ArgsDigest != want || got.Inbox.ReceiptID != "inbox-hc-c" {
		t.Fatalf("queued report %+v, want receipt of digest %q", got, want)
	}
}

// TestRepeatedStrictHandoutStartsNothingAndReceiptsAgain: a handout issued again is the same input, and the host answers it with
// its receipt again.
func TestRepeatedStrictHandoutStartsNothingAndReceiptsAgain(t *testing.T) {
	barrier := &fakeBarrier{ttl: 1000}
	server := guardedServer{newFakeAgentServer()}
	reports := &loopReports{by: map[string][]loopv1.InputResult{}}
	loops := startStrictLoops(t, barrier, server, reports)
	c := strictClaim(t, "hc-c", "c-input", 2, "b-input")
	sendProtectedClaim(t, loops, c, loopv1.CommandInputTools)
	eventually(t, "c queued", func() bool { return reports.last("hc-c").Status == loopv1.StatusQueued })
	sendProtectedClaim(t, loops, c, loopv1.CommandInputTools)
	eventually(t, "receipt again", func() bool {
		reports.mu.Lock()
		defer reports.mu.Unlock()
		n := 0
		for _, r := range reports.by["hc-c"] {
			if r.Inbox != nil {
				n++
			}
		}
		return n >= 2
	})
	s := sessionOf(t, loops, "s1")
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.st.Inputs) != 1 || s.st.Inputs["c-input"] == nil || s.st.Inputs["c-input"].Given {
		t.Fatalf("inputs after the repeat: %d, given %v", len(s.st.Inputs), s.st.Inputs["c-input"] != nil && s.st.Inputs["c-input"].Given)
	}
}

// TestUnsavedStrictInputReceivesNoReceipt: an input the host has not saved on disk reports its state without a receipt.
func TestUnsavedStrictInputReceivesNoReceipt(t *testing.T) {
	barrier := &fakeBarrier{ttl: 1000}
	server := guardedServer{newFakeAgentServer()}
	reports := &loopReports{by: map[string][]loopv1.InputResult{}}
	loops := startStrictLoops(t, barrier, server, reports)
	c := strictClaim(t, "hc-c", "c-input", 2, "b-input")
	sendProtectedClaim(t, loops, c, loopv1.CommandInputTools)
	eventually(t, "c queued", func() bool { return reports.last("hc-c").Status == loopv1.StatusQueued })
	s := sessionOf(t, loops, "s1")
	s.mu.Lock()
	in := s.st.Inputs["c-input"]
	in.unsaved, in.Reported = true, ""
	s.mu.Unlock()
	loops.report(s, "c-input")
	if got := reports.last("hc-c"); got.Status != loopv1.StatusQueued || got.Inbox != nil {
		t.Fatalf("unsaved input reported %+v", got)
	}
}

// queuedStrict is a strict input of a session test, queued and taken at the given time.
func queuedStrict(id string, seq int64, prior string, taken time.Time) *loopInput {
	return &loopInput{
		Args:   loopv1.InputArgs{Input: loopv1.Input{CommandID: id, Seq: seq}, StrictOrder: true, PriorCommandID: prior},
		Status: loopv1.StatusQueued, Taken: taken,
	}
}

// TestNextHoldsAStrictInputForItsPriorInput is the order rule of a session without a server: a strict input waits for its prior
// input to reach the agent or to end; no gap of seq is waited for.
func TestNextHoldsAStrictInputForItsPriorInput(t *testing.T) {
	long := time.Now().Add(-time.Hour)
	cases := []struct {
		name  string
		setup func(s *loopSession)
		want  string
		note  string
	}{
		{name: "prior missing", setup: func(_ *loopSession) {}, want: ""},
		// The lowest open input is the prior input itself: it is eligible, so it goes first and c waits behind it.
		{name: "prior queued", setup: func(s *loopSession) {
			s.st.Inputs["b"] = queuedStrict("b", 1, "", long)
		}, want: "b"},
		{name: "prior given and checked", setup: func(s *loopSession) {
			b := queuedStrict("b", 1, "", long)
			b.Given, b.Check, b.Status = true, true, loopv1.StatusDelivered
			s.st.Inputs["b"] = b
		}, want: ""},
		{name: "prior given and confirmed", setup: func(s *loopSession) {
			b := queuedStrict("b", 1, "", long)
			b.Given, b.Status = true, loopv1.StatusDelivered
			s.st.Inputs["b"] = b
		}, want: "c"},
		{name: "prior done", setup: func(s *loopSession) {
			s.st.Done["b"] = time.Now()
		}, want: "c"},
		{name: "prior ended", setup: func(s *loopSession) {
			b := queuedStrict("b", 1, "", long)
			b.Status = loopv1.StatusUndelivered
			s.st.Inputs["b"] = b
		}, want: "c"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := &loopSession{st: loopState{LastSeq: 1, Inputs: map[string]*loopInput{}, Done: map[string]time.Time{}}}
			s.st.Inputs["c"] = queuedStrict("c", 2, "b", long)
			tc.setup(s)
			got, note := s.next()
			if tc.want == "" && got != nil {
				t.Fatalf("gave %s before its prior input", got.Args.Input.CommandID)
			}
			if got != nil && got.Args.Input.CommandID == "c" && tc.want != "c" {
				t.Fatal("c went before its prior input")
			}
			if tc.want != "" && (got == nil || got.Args.Input.CommandID != tc.want) {
				t.Fatalf("gave %+v, want %s", got, tc.want)
			}
			if got != nil && got.Args.Input.CommandID == "c" && note != "" {
				t.Fatalf("note %q for c, which is in order after its prior input", note)
			}
		})
	}
}

// TestNextNeverOvertakesAnOpenStrictInput: while the lowest queued input is strict and waits, a later input waits behind it.
func TestNextNeverOvertakesAnOpenStrictInput(t *testing.T) {
	long := time.Now().Add(-time.Hour)
	s := &loopSession{st: loopState{LastSeq: 1, Inputs: map[string]*loopInput{}, Done: map[string]time.Time{}}}
	s.st.Inputs["c"] = queuedStrict("c", 2, "b", long)
	s.st.Inputs["d"] = queuedStrict("d", 3, "c", long)
	if got, _ := s.next(); got != nil {
		t.Fatalf("gave %s past an open strict input", got.Args.Input.CommandID)
	}
}

// TestNextGapOfSeqIsNotWaitedFor: an input after a gap of seq is given at once with the gap note: the Orchestrator closes the gap by the
// strict order, so the host keeps no gap timer (IMPL-084 phase 4-ORD).
func TestNextGapOfSeqIsNotWaitedFor(t *testing.T) {
	now := time.Now()
	s := &loopSession{st: loopState{LastSeq: 1, Inputs: map[string]*loopInput{}, Done: map[string]time.Time{}}}
	s.st.Inputs["c"] = queuedStrict("c", 3, "", now)
	if got, note := s.next(); got == nil || got.Args.Input.CommandID != "c" || note != loopNoteGap {
		t.Fatalf("input after a gap: %+v, %q", got, note)
	}
}

// TestHostRefusesAnInputWithoutTheStrictOrder: an input kind that arrives without its strict order is refused as invalid and queued
// nowhere; the strict order is the only order of a protected input (IMPL-084 phase 4-ORD).
func TestHostRefusesAnInputWithoutTheStrictOrder(t *testing.T) {
	barrier := &fakeBarrier{ttl: 1000}
	server := guardedServer{newFakeAgentServer()}
	reports := &loopReports{by: map[string][]loopv1.InputResult{}}
	loops := startStrictLoops(t, barrier, server, reports)
	plain := protectedClaim(t, "hc-plain", 7)
	plain.StrictOrder = false // the input kind without its strict order, which the host refuses
	raw, err := json.Marshal(plain)
	if err != nil {
		t.Fatal(err)
	}
	var answers []ports.HostCommandUpdate
	router := CommandRouter{Loops: loops, Default: unexpectedHandler{t: t}}
	router.Handle(t.Context(), ports.HostCommand{ID: plain.HostCommandID, Kind: loopv1.CommandInputTools, PrincipalID: "p", Args: raw}, func(u ports.HostCommandUpdate) {
		answers = append(answers, u)
	})
	if len(answers) != 1 || answers[0].State != ports.CommandFailed || answers[0].Reason != "invalid_args" {
		t.Fatalf("input without the strict order answered %+v, want one invalid_args failure", answers)
	}
	loops.mu.Lock()
	s := loops.sessions["s1"]
	loops.mu.Unlock()
	if s != nil {
		s.mu.Lock()
		n := len(s.st.Inputs)
		s.mu.Unlock()
		if n != 0 {
			t.Fatalf("a refused input was queued: %d inputs", n)
		}
	}
	strict := plain
	strict.StrictOrder = true
	sendProtectedClaim(t, loops, strict, loopv1.CommandInputTools)
	eventually(t, "strict input accepted", func() bool {
		st := reports.last("hc-plain").Status
		return st == loopv1.StatusQueued || st == loopv1.StatusDelivered
	})
}
