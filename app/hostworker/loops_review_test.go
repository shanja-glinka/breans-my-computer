package hostworker

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
)

// TestFirstInputsOutOfOrderWaitForTheGap: a later input of a new session waits for the earlier input it names as its prior input, which
// is on its way, so the agent reads them in order (review F01; the strict order of IMPL-084 phase 4-ORD replaces the host's gap timer).
func TestFirstInputsOutOfOrderWaitForTheGap(t *testing.T) {
	f := newLoopFixture(t, "", 0, nil)
	second := loopArgs("s1", "c2", 2, "d1")
	second.PriorCommandID = "c1"
	f.send(t, second)
	time.Sleep(40 * time.Millisecond)
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	eventually(t, "both given", func() bool { return f.status("c1") != "" && f.status("c2") == loopv1.StatusSteered })
	if h := f.launcher.last().history(); !strings.HasPrefix(h[1], "start_turn:c1:") {
		t.Fatalf("calls %q", h)
	}
}

// TestATurnThatEndsDuringItsSteerKeepsTheSteeredInput: the end of a turn that the server sends while it answers a steer is applied
// after the steer's answer, so the steered input is part of the turn and is done with it (review F02).
func TestATurnThatEndsDuringItsSteerKeepsTheSteeredInput(t *testing.T) {
	f := newLoopFixture(t, "", 0, nil)
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	eventually(t, "delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	srv := f.launcher.last()
	srv.mu.Lock()
	srv.endInSteer = true
	srv.mu.Unlock()
	f.send(t, loopArgs("s1", "c2", 2, "d1"))
	eventually(t, "both done", func() bool { return f.status("c1") == loopv1.StatusDone && f.status("c2") == loopv1.StatusDone })
	if r := f.reports.last("c1"); r.Stages.TurnStartedMS == 0 {
		t.Fatalf("the turn's start, sent before StartTurn answered, was lost: %+v", r)
	}
}

// TestAnInputIsNotSentWhenItsGivenMarkCannotBeKept: when the state cannot be written the input is not sent (review F05).
func TestAnInputIsNotSentWhenItsGivenMarkCannotBeKept(t *testing.T) {
	root := t.TempDir()
	f := newLoopFixture(t, root, 0, nil)
	f.send(t, loopArgs("s1", "c0", 1, "d1"))
	eventually(t, "c0 delivered", func() bool { return f.status("c0") == loopv1.StatusDelivered })
	srv := f.launcher.last()
	srv.finish("thread-1", "")
	eventually(t, "c0 done", func() bool { return f.status("c0") == loopv1.StatusDone })
	dir := filepath.Join(root, "loop-state")
	f.send(t, loopArgs("s1", "c1", 2, "d1"))
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	turns := srv.turnCount()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if turns > 1 {
		t.Fatalf("an input was sent while its given mark could not be kept")
	}
	eventually(t, "c1 delivered once the state can be kept", func() bool { return f.status("c1") == loopv1.StatusDelivered })
}

// TestASayWhoseAnswerIsLostKeepsTheFinalTextUnpublished: a say that may have been published, though its answer was lost, is a visible
// action, so the turn's final text is not published as a second message (review F07).
func TestASayWhoseAnswerIsLostKeepsTheFinalTextUnpublished(t *testing.T) {
	f := newLoopFixture(t, "", 0, nil)
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	eventually(t, "delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	f.link.mu.Lock()
	f.link.lose = true
	f.link.mu.Unlock()
	srv := f.launcher.last()
	res := srv.tools(context.Background(), ports.ToolCall{ThreadID: "thread-1", TurnID: "turn-1", CallID: "call-1", Tool: loopv1.ToolSay, Arguments: json.RawMessage(`{"text":"привет"}`)})
	if res.Success {
		t.Fatalf("a lost answer was reported as success")
	}
	srv.finish("thread-1", "итог")
	eventually(t, "done", func() bool { return f.status("c1") == loopv1.StatusDone })
	for _, a := range f.link.all() {
		if a.HostFinal {
			t.Fatalf("the final text was published after a say that may have been: %+v", a)
		}
	}
}

// TestAPlanRunWaitsForItsOwnTurn: a run of an assignment is not steered into a conversation turn; it starts its own (review F24).
func TestAPlanRunWaitsForItsOwnTurn(t *testing.T) {
	f := newLoopFixture(t, "", 0, nil)
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	eventually(t, "delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	run := loopArgs("s1", "a1", 2, "d1")
	run.Input.Kind = loopv1.KindAssignment
	f.send(t, run)
	time.Sleep(200 * time.Millisecond)
	srv := f.launcher.last()
	if slices.Contains(srv.history(), "steer:a1") {
		t.Fatalf("the plan's run joined the conversation turn")
	}
	srv.finish("thread-1", "")
	eventually(t, "a1 in its own turn", func() bool { return f.status("a1") == loopv1.StatusDelivered })
}

// TestATurnPastItsBoundIsInterrupted: a turn longer than TurnMax is interrupted and its input reported with the reason (review F09).
func TestATurnPastItsBoundIsInterrupted(t *testing.T) {
	f := newLoopFixture(t, "", 0, nil)
	f.loops.cfg.TurnMax = 100 * time.Millisecond
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	eventually(t, "interrupted", func() bool { return f.status("c1") == loopv1.StatusDone })
	srv := f.launcher.last()
	srv.mu.Lock()
	interrupts := srv.interrupts
	srv.mu.Unlock()
	if r := f.reports.last("c1"); r.Reason != "turn_interrupted" || interrupts != 1 {
		t.Fatalf("result %+v interrupts %d", r, interrupts)
	}
}

// TestAReportIsSentAgainUntilConfirmed: a status Orchestrator did not confirm is sent again later (review F14).
func TestAReportIsSentAgainUntilConfirmed(t *testing.T) {
	var mu sync.Mutex
	fails := 1000
	f := newLoopFixture(t, "", 0, nil)
	inner := f.reports.report
	f.loops.cfg.Report = func(ctx context.Context, id string, u ports.HostCommandUpdate) error {
		mu.Lock()
		failing := fails > 0
		mu.Unlock()
		if failing {
			return errors.New("network down")
		}
		return inner(ctx, id, u)
	}
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	time.Sleep(300 * time.Millisecond)
	mu.Lock()
	fails = 0
	mu.Unlock()
	eventually(t, "reported after the network came back", func() bool { return f.status("c1") == loopv1.StatusDelivered })
}

// TestALegacyInputWithoutBasisIsDroppedAtStart: an input admitted before the basis existed is dropped from the restored state and
// reports nothing, since Orchestrator settled its retired command kind before this host started (Migration 00060).
func TestALegacyInputWithoutBasisIsDroppedAtStart(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "loop-state"), 0o700); err != nil {
		t.Fatal(err)
	}
	legacy := loopArgs("s1", "c1", 1, "d1")
	legacy.Basis = nil
	st := loopState{
		Key: "s1", ConversationID: "c", AgentID: "a", Principal: "p", Done: map[string]time.Time{},
		Inputs: map[string]*loopInput{"c1": {Args: legacy, Status: loopv1.StatusQueued}},
	}
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "loop-state", "s1.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	f := newLoopFixture(t, root, 0, nil)
	f.send(t, loopArgs("s1", "c2", 2, "d1"))
	eventually(t, "c2 delivered", func() bool { return f.status("c2") == loopv1.StatusDelivered })
	s := f.loops.session("s1", loopState{})
	s.mu.Lock()
	_, held := s.st.Inputs["c1"]
	s.mu.Unlock()
	if held {
		t.Fatal("the input without a basis is still held after the start")
	}
}

// TestAKeptRecordWithAnEmptyInputDoesNotStopTheHost: an entry kept as null is dropped at start (review F25).
func TestAKeptRecordWithAnEmptyInputDoesNotStopTheHost(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "loop-state"), 0o700); err != nil {
		t.Fatal(err)
	}
	raw := `{"key":"s1","conversationId":"c","agentId":"a","principal":"p","inputs":{"c1":null},"done":{}}`
	if err := os.WriteFile(filepath.Join(root, "loop-state", "s1.json"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	f := newLoopFixture(t, root, 0, nil)
	f.send(t, loopArgs("s1", "c2", 1, "d1"))
	eventually(t, "c2 delivered", func() bool { return f.status("c2") == loopv1.StatusDelivered })
}

// TestATurnWhoseEndNeverComesIsSettledAsLost: a turn the server said had ended, whose end notice never came, is settled with an
// unknown outcome instead of holding the session.
func TestATurnWhoseEndNeverComesIsSettledAsLost(t *testing.T) {
	f := newLoopFixture(t, "", 0, nil)
	f.loops.cfg.TurnEndWait = 200 * time.Millisecond
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	eventually(t, "delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	srv := f.launcher.last()
	srv.mu.Lock()
	srv.steerErr = ports.ErrNoActiveTurn
	srv.mu.Unlock()
	f.send(t, loopArgs("s1", "c2", 2, "d1"))
	eventually(t, "c1 settled as lost", func() bool { return f.status("c1") == loopv1.StatusOutcomeUnknown })
	eventually(t, "c2 in a turn of its own", func() bool { return f.status("c2") == loopv1.StatusDelivered })
}

type turnUnknownLink struct {
	fakeBarrier
	refusals int
}

func (l *turnUnknownLink) Act(ctx context.Context, in loopv1.ActRequest) (loopv1.ActReceipt, error) {
	l.mu.Lock()
	if l.refusals > 0 {
		l.refusals--
		l.acts = append(l.acts, in)
		l.mu.Unlock()
		return loopv1.ActReceipt{Status: loopv1.ActRefused, Code: "turn_unknown", Text: "turn not known yet"}, nil
	}
	l.mu.Unlock()
	return l.fakeBarrier.Act(ctx, in)
}

// TestAnActionForATurnNotKnownYetIsRepeatedUnderItsKey: Messenger's turn_unknown refusal is repeated with the same action key until the
// relay catches up, and the model sees the applied action.
func TestAnActionForATurnNotKnownYetIsRepeatedUnderItsKey(t *testing.T) {
	f := newLoopFixture(t, "", 0, nil)
	link := &turnUnknownLink{refusals: 2}
	link.ttl = 1000
	f.loops.cfg.Link = link
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	eventually(t, "delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	res := f.launcher.last().tools(context.Background(), ports.ToolCall{ThreadID: "thread-1", TurnID: "turn-1", CallID: "call-1", Tool: loopv1.ToolSay, Arguments: json.RawMessage(`{"text":"привет"}`)})
	acts := link.all()
	if !res.Success || len(acts) != 3 || acts[0].ActionKey != acts[2].ActionKey {
		t.Fatalf("result %+v acts %d", res, len(acts))
	}
}

type refusingLink struct{ fakeBarrier }

func (l *refusingLink) Act(ctx context.Context, in loopv1.ActRequest) (loopv1.ActReceipt, error) {
	if !in.HostFinal {
		l.mu.Lock()
		l.acts = append(l.acts, in)
		l.mu.Unlock()
		return loopv1.ActReceipt{Status: loopv1.ActRefused, Code: "format", Remarks: []string{"close the code block"}}, nil
	}
	return l.fakeBarrier.Act(ctx, in)
}

// TestARefusedSayLeavesTheFinalTextToBePublished: a say Messenger definitely refused is not a visible action, so the turn's final
// text still reaches the owner (review R2-03).
func TestARefusedSayLeavesTheFinalTextToBePublished(t *testing.T) {
	f := newLoopFixture(t, "", 0, nil)
	link := &refusingLink{fakeBarrier{ttl: 1000}}
	f.loops.cfg.Link = link
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	eventually(t, "delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	srv := f.launcher.last()
	srv.tools(context.Background(), ports.ToolCall{ThreadID: "thread-1", TurnID: "turn-1", CallID: "call-1", Tool: loopv1.ToolSay, Arguments: json.RawMessage(`{"text":"x"}`)})
	srv.finish("thread-1", "итог")
	eventually(t, "done", func() bool { return f.status("c1") == loopv1.StatusDone })
	var final bool
	for _, a := range link.all() {
		final = final || a.HostFinal
	}
	if !final {
		t.Fatalf("the final text was not published after a refused say")
	}
}

// TestAnEndJustBeforeTheServerExitsSettlesTheTurn: the end of a turn the server sent right before it exited is applied before the
// exit, so the turn is done, not lost (review R2-01).
func TestAnEndJustBeforeTheServerExitsSettlesTheTurn(t *testing.T) {
	f := newLoopFixture(t, "", 0, nil)
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	eventually(t, "delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	srv := f.launcher.last()
	srv.finish("thread-1", "")
	_ = srv.Close()
	eventually(t, "done", func() bool { return f.status("c1") == loopv1.StatusDone })
}

// TestAnInputTakenWhileTheStateCannotBeWrittenWaitsForTheWrite: an input whose first write failed is held, not reported and not given,
// and goes on once the state can be written (review R2-04).
func TestAnInputTakenWhileTheStateCannotBeWrittenWaitsForTheWrite(t *testing.T) {
	root := t.TempDir()
	f := newLoopFixture(t, root, 0, nil)
	f.send(t, loopArgs("s1", "c0", 1, "d1"))
	eventually(t, "c0 delivered", func() bool { return f.status("c0") == loopv1.StatusDelivered })
	srv := f.launcher.last()
	srv.finish("thread-1", "")
	eventually(t, "c0 done", func() bool { return f.status("c0") == loopv1.StatusDone })
	dir := filepath.Join(root, "loop-state")
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	f.send(t, loopArgs("s1", "c1", 2, "d1"))
	time.Sleep(300 * time.Millisecond)
	if st := f.status("c1"); st != "" || srv.turnCount() != 1 {
		t.Fatalf("an unsaved input was reported %q or given (turns %d)", st, srv.turnCount())
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	eventually(t, "c1 delivered after the write", func() bool { return f.status("c1") == loopv1.StatusDelivered })
}

// TestTheFinalTextNamesOnlyTheInputsTheModelTook: a steered input the turn never showed is not named by the turn's final action, so its
// receipt cannot make it look delivered (review F04).
func TestTheFinalTextNamesOnlyTheInputsTheModelTook(t *testing.T) {
	f := newLoopFixture(t, "", 0, nil)
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	eventually(t, "delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	srv := f.launcher.last()
	srv.mu.Lock()
	srv.dropSteer = true
	srv.mu.Unlock()
	f.send(t, loopArgs("s1", "c2", 2, "d1"))
	eventually(t, "steered", func() bool { return f.status("c2") == loopv1.StatusSteered })
	srv.finish("thread-1", "итог")
	eventually(t, "c1 done", func() bool { return f.status("c1") == loopv1.StatusDone })
	for _, a := range f.link.all() {
		if a.HostFinal && !slices.Equal(a.CommandIDs, []string{"c1"}) {
			t.Fatalf("final names %v", a.CommandIDs)
		}
	}
}

// TestACallOfAnEndedTurnActsOnNothing: a tool call that outlived its turn is refused, so it never writes a receipt under inputs of
// that turn (review F04, round 3).
func TestACallOfAnEndedTurnActsOnNothing(t *testing.T) {
	f := newLoopFixture(t, "", 0, nil)
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	eventually(t, "delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	srv := f.launcher.last()
	srv.finish("thread-1", "")
	eventually(t, "done", func() bool { return f.status("c1") == loopv1.StatusDone })
	res := srv.tools(context.Background(), ports.ToolCall{ThreadID: "thread-1", TurnID: "turn-1", CallID: "late", Tool: loopv1.ToolSay, Arguments: json.RawMessage(`{"text":"поздно"}`)})
	if res.Success || len(f.link.all()) != 0 {
		t.Fatalf("a call of an ended turn acted: %+v", res)
	}
}

// TestTheExitOfAReplacedServerLeavesTheNewTurnAlone: the exit notice of a server the session no longer uses does not end the turn of
// its replacement (review R3-01).
func TestTheExitOfAReplacedServerLeavesTheNewTurnAlone(t *testing.T) {
	f := newLoopFixture(t, "", 0, nil)
	s := f.loops.session("s1", loopState{Key: "s1", ConversationID: "conv-s1", AgentID: "agent", Principal: "p"})
	old := &loopServer{key: "codex\x00p", srv: newFakeAgentServer(), loaded: map[string]bool{}}
	s.mu.Lock()
	s.events = append(s.events, loopEvent{Kind: loopServerGone, gone: old})
	s.mu.Unlock()
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	eventually(t, "delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	time.Sleep(200 * time.Millisecond)
	if st := f.status("c1"); st != loopv1.StatusDelivered {
		t.Fatalf("the old server's exit touched the new turn: %q", st)
	}
	s.mu.Lock()
	active := s.st.ActiveTurn
	s.mu.Unlock()
	if active == "" {
		t.Fatalf("the running turn was cleared")
	}
}

// TestTheFinalTextWaitsForMessengerToKnowTheTurn: the final text is repeated while Messenger answers turn_unknown, and lands once it
// knows the turn (review R2-02).
func TestTheFinalTextWaitsForMessengerToKnowTheTurn(t *testing.T) {
	f := newLoopFixture(t, "", 0, nil)
	link := &turnUnknownLink{refusals: 3}
	link.ttl = 1000
	f.loops.cfg.Link = link
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	eventually(t, "delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	f.launcher.last().finish("thread-1", "итог")
	eventually(t, "done", func() bool { return f.status("c1") == loopv1.StatusDone })
	var applied int
	for _, a := range link.all() {
		if a.HostFinal {
			applied++
		}
	}
	if applied != 4 {
		t.Fatalf("final tries %d, want 3 refusals and 1 applied", applied)
	}
}

// TestTheFinalTextTriesOnceMoreAfterTheLastWait: when Messenger learns the turn during the last wait, the final text still lands
// (review R4-02).
func TestTheFinalTextTriesOnceMoreAfterTheLastWait(t *testing.T) {
	f := newLoopFixture(t, "", 0, nil)
	link := &turnUnknownLink{refusals: loopTurnUnknownTries}
	link.ttl = 1000
	f.loops.cfg.Link = link
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	eventually(t, "delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	f.launcher.last().finish("thread-1", "итог")
	deadline := time.Now().Add(10 * time.Second)
	for f.status("c1") != loopv1.StatusDone && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	var tries int
	for _, a := range link.all() {
		if a.HostFinal {
			tries++
		}
	}
	if tries != loopTurnUnknownTries+1 {
		t.Fatalf("final tries %d, want %d refusals and the applied one", tries, loopTurnUnknownTries)
	}
}
