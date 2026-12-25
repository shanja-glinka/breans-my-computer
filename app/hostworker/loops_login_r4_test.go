package hostworker

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/providerlogins"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
)

// IMPL-087 R4-02, D-192 item 13: the default login is already limited, so the turn runs on codex-work, which refuses it for its limit too. The
// refusal is recorded on codex-work before the circle is judged, so the input ends with the limit and its earliest reset — what the chat shows
// as «limit until …» — and not with a mixed cause; nothing was done, so it ends undelivered, not unknown.
func TestLiveLimitAfterALimitEndsWithTheEarliestReset(t *testing.T) {
	f := newLiveLoginFixture(t)
	reset := time.Now().Add(2 * time.Hour).Truncate(time.Second)
	f.setLogin(t, f.def.ID, true, &providerlogins.Health{State: providerlogins.StateLimited, Until: reset})
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	eventually(t, "the turn runs on codex-work", func() bool {
		bins := f.launcher.binaries()
		return len(bins) == 1 && bins[0] == "/bin/codex-work" && f.launcher.last().turnCount() == 1
	})
	failTurn(f.launcher.last(), "thread-1", ports.ErrorKindRateLimit)
	eventually(t, "c1 is reported ended", func() bool { return f.reports.last("c1").Status == loopv1.StatusUndelivered })
	reason := f.reports.last("c1").Reason
	at, ok := strings.CutPrefix(reason, ports.ProviderLimitCode+":")
	if !ok {
		t.Fatalf("c1 ended with %q, want the limit with its earliest reset", reason)
	}
	got, err := time.Parse(time.RFC3339, at)
	if err != nil || !got.After(time.Now()) || got.After(reset) {
		t.Fatalf("the limit of c1 ends at %q, want the earliest reset, at most %s", at, reset.UTC().Format(time.RFC3339))
	}
	if st := f.reg.Snapshot().Health[liveLoginB].State; st != providerlogins.StateLimited {
		t.Fatalf("codex-work health = %q after its limit, want limited", st)
	}
}

// IMPL-087 R4-02, D-192 item 13: every login is limited when the input arrives. No turn is started on a login the provider would refuse again:
// the input ends undelivered with the limit and the earliest reset among the logins, which the chat shows. Once a login is free again the next
// input runs on it as usual.
func TestLiveInputWhileEveryLoginIsLimitedEndsWithTheEarliestResetAndRunsAfterIt(t *testing.T) {
	f := newLiveLoginFixture(t)
	early := time.Now().Add(time.Hour).Truncate(time.Second)
	f.setLogin(t, f.def.ID, true, &providerlogins.Health{State: providerlogins.StateLimited, Until: early.Add(time.Hour)})
	f.setLogin(t, liveLoginB, true, &providerlogins.Health{State: providerlogins.StateLimited, Until: early})
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	eventually(t, "c1 is reported ended", func() bool { return f.reports.last("c1").Status == loopv1.StatusUndelivered })
	if got, want := f.reports.last("c1").Reason, ports.ProviderLimitCode+":"+early.UTC().Format(time.RFC3339); got != want {
		t.Fatalf("c1 ended with %q, want %q", got, want)
	}
	if bins := f.launcher.binaries(); len(bins) != 0 {
		t.Fatalf("servers %v, want no turn started on a limited login", bins)
	}
	f.setLogin(t, liveLoginB, true, &providerlogins.Health{State: providerlogins.StateReady})
	f.send(t, loopArgs("s1", "c2", 2, "d1"))
	eventually(t, "c2 delivered", func() bool { return f.status("c2") == loopv1.StatusDelivered })
	if bins := f.launcher.binaries(); len(bins) != 1 || bins[0] != "/bin/codex-work" {
		t.Fatalf("servers %v, want the turn of c2 on codex-work", bins)
	}
}

// everyInputLink is the link with the whole rule of Messenger: an action is applied only when every input it names was last reported under
// the thread and turn of its key (conversations.loopCommands); otherwise it is refused as forbidden.
type everyInputLink struct {
	*fakeBarrier
	reports  *loopReports
	refuseMu sync.Mutex
	refused  int
}

func (l *everyInputLink) Act(ctx context.Context, in loopv1.ActRequest) (loopv1.ActReceipt, error) {
	ok := len(in.CommandIDs) > 0
	l.reports.mu.Lock()
	for _, id := range in.CommandIDs {
		known := ""
		for _, r := range l.reports.by[id] {
			if r.TurnID != "" {
				known = r.ThreadID + ":" + r.TurnID + ":"
			}
		}
		ok = ok && known != "" && strings.HasPrefix(in.ActionKey, known)
	}
	l.reports.mu.Unlock()
	if !ok {
		l.refuseMu.Lock()
		l.refused++
		l.refuseMu.Unlock()
		return loopv1.ActReceipt{}, wire.NewError(wire.CodeForbidden, "")
	}
	return l.fakeBarrier.Act(ctx, in)
}

// IMPL-087 R4-01: a turn with an input steered into it is refused before any action and carried to the next login. The steered input is
// reported under the new thread and turn as well, so a say that answers both inputs names the turn Messenger knows for each of them.
func TestLiveCarriedTurnReportsItsSteeredInputUnderTheNewTurn(t *testing.T) {
	f := newLiveLoginFixture(t)
	f.launcher.distinct = true
	link := &everyInputLink{fakeBarrier: f.link, reports: f.reports}
	f.loops.cfg.Link = link
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	eventually(t, "c1 delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	f.send(t, loopArgs("s1", "c2", 2, "d1"))
	eventually(t, "c2 steered", func() bool { return f.status("c2") == loopv1.StatusSteered })
	failTurn(f.launcher.last(), "p1-thread-1", ports.ErrorKindProviderNetwork)
	eventually(t, "the turn runs on codex-work", func() bool {
		bins := f.launcher.binaries()
		return len(bins) == 2 && f.launcher.last().turnCount() == 1
	})
	second := f.launcher.last()
	eventually(t, "c2 joins the new turn", func() bool { return second.input("c2").ClientMessageID == "c2" })
	second.mu.Lock()
	turn := second.active["p2-thread-1"]
	second.mu.Unlock()
	eventually(t, "c2 is reported under the new turn", func() bool {
		r := f.reports.last("c2")
		return r.Status == loopv1.StatusSteered && r.ThreadID == "p2-thread-1" && r.TurnID == turn
	})
	args, err := json.Marshal(loopv1.SayArgs{Text: "both"})
	if err != nil {
		t.Fatal(err)
	}
	req := loopv1.ActRequest{
		SessionID: "s1", CommandIDs: []string{"c1", "c2"}, ActionKey: loopv1.ActionKey("p2-thread-1", turn, "call-1"), Tool: loopv1.ToolSay,
		Arguments: args, Kind: loopv1.KindMessage,
	}
	if receipt, err := link.Act(context.Background(), req); err != nil || receipt.Status != loopv1.ActApplied {
		t.Fatalf("a say of the carried turn for both inputs = %+v, %v; reports c1 %+v c2 %+v", receipt, err, f.reports.last("c1"), f.reports.last("c2"))
	}
	second.finish("p2-thread-1", "")
	eventually(t, "c1 done", func() bool { return f.status("c1") == loopv1.StatusDone })
}

// receiptRefusingLink answers every action with a refusal receipt and no transport error, as Messenger refuses a say whose replyTo names no
// visible message (reply_not_visible); a final text the host sends itself is refused too when final is set.
type receiptRefusingLink struct {
	*fakeBarrier
	final bool
}

func (l *receiptRefusingLink) Act(ctx context.Context, in loopv1.ActRequest) (loopv1.ActReceipt, error) {
	if in.HostFinal && !l.final {
		return l.fakeBarrier.Act(ctx, in)
	}
	return loopv1.ActReceipt{Status: loopv1.ActRefused, Code: "reply_not_visible", Text: "Use the position of a visible message in this conversation."}, nil
}

// IMPL-087 R4-04: a say Messenger answered with a refusal receipt reached nobody. The model reads the receipt's own text, which says how to fix
// the call, and a turn that showed the person nothing else ends with the refusal as its cause, not as a silent success.
func TestASayRefusedByItsReceiptEndsTheTurnWithItsCause(t *testing.T) {
	f := newLoopFixture(t, "", 0, nil)
	f.loops.cfg.Link = &receiptRefusingLink{fakeBarrier: f.link}
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	eventually(t, "delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	srv := f.launcher.last()
	res := srv.tools(context.Background(), ports.ToolCall{ThreadID: "thread-1", TurnID: "turn-1", CallID: "call-1", Tool: loopv1.ToolSay, Arguments: json.RawMessage(`{"text":"x","replyTo":9}`)})
	if res.Success || !strings.Contains(res.Text, "visible message") {
		t.Fatalf("the refused say reads %+v to the model, want the receipt's text", res)
	}
	srv.finish("thread-1", "")
	eventually(t, "c1 ended", func() bool { return f.status("c1") == loopv1.StatusOutcomeUnknown })
	if got := f.reports.last("c1").Reason; got != loopv1.ReasonReplyRefused {
		t.Fatalf("c1 ended with reason %q, want %q", got, loopv1.ReasonReplyRefused)
	}
}

// IMPL-087 R4-04: a final text Messenger answered with a refusal receipt is not published: the turn does not end done, it ends with the
// refusal as its cause.
func TestAFinalTextRefusedByItsReceiptIsNotPublished(t *testing.T) {
	f := newLoopFixture(t, "", 0, nil)
	f.loops.cfg.Link = &receiptRefusingLink{fakeBarrier: f.link, final: true}
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	eventually(t, "delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	f.launcher.last().finish("thread-1", "итог")
	eventually(t, "c1 ended", func() bool { return loopTerminal(f.status("c1")) })
	if st, reason := f.status("c1"), f.reports.last("c1").Reason; st == loopv1.StatusDone || reason != loopv1.ReasonReplyRefused {
		t.Fatalf("c1 ended %q with %q after its final text was refused, want %q", st, reason, loopv1.ReasonReplyRefused)
	}
	if err := finalOutcome(loopv1.ActReceipt{Status: loopv1.ActApplied}, nil); err != nil {
		t.Fatalf("an applied final text: %v", err)
	}
}

// turnUnknownFinalLink answers every final text with turn_unknown, as Messenger does for a turn whose report never reached it.
type turnUnknownFinalLink struct{ *fakeBarrier }

func (l *turnUnknownFinalLink) Act(ctx context.Context, in loopv1.ActRequest) (loopv1.ActReceipt, error) {
	if !in.HostFinal {
		return l.fakeBarrier.Act(ctx, in)
	}
	return loopv1.ActReceipt{Status: loopv1.ActRefused, Code: "turn_unknown", Text: "The inputs of this turn have not been confirmed yet. Retry this call."}, nil
}

// IMPL-087 r5 R4-04: every try of a final text was answered turn_unknown. The text was not published, so the turn does not end done without an
// answer: it ends with reply_refused, which the chat shows under the message.
func TestAFinalTextMessengerNeverKnewTheTurnOfEndsWithReplyRefused(t *testing.T) {
	f := newLoopFixture(t, "", 0, nil)
	f.loops.cfg.Link = &turnUnknownFinalLink{fakeBarrier: f.link}
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	eventually(t, "delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	f.launcher.last().finish("thread-1", "итог")
	// The final text is tried loopTurnUnknownTries times 300 ms apart before the turn ends: longer than eventually waits.
	deadline := time.Now().Add(10 * time.Second)
	for !loopTerminal(f.reports.last("c1").Status) {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting: c1 is reported ended")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if r := f.reports.last("c1"); r.Status != loopv1.StatusOutcomeUnknown || r.Reason != loopv1.ReasonReplyRefused {
		t.Fatalf("c1 ended %q with %q after Messenger never knew its turn, want %q with %q", r.Status, r.Reason, loopv1.StatusOutcomeUnknown, loopv1.ReasonReplyRefused)
	}
}
