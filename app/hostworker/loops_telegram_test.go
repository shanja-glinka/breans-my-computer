package hostworker

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
)

type effectReport struct {
	command, trace string
	evidence       orchv1.ComputerEffectEvidence
}

// telegramLink is a loop link that grants Telegram writes like Orchestrator does, and keeps the reports of their effects.
type telegramLink struct {
	fakeLoopLink
	rmu         sync.Mutex
	refuse      *loopv1.ActReceipt
	reports     []effectReport
	failReports int
	reportErr   error
}

func (l *telegramLink) Act(_ context.Context, in loopv1.ActRequest) (loopv1.ActReceipt, error) {
	l.mu.Lock()
	l.acts = append(l.acts, in)
	l.mu.Unlock()
	if l.refuse != nil {
		return *l.refuse, nil
	}
	return loopv1.ActReceipt{
		Header: wire.V1(), Status: loopv1.ActApplied, Text: "Authorized.",
		TelegramGrantID: "telegram:" + in.ActionKey, TelegramEffectKey: "effect:" + in.ActionKey, TelegramEffectFence: 1, TelegramRandomID: 42,
	}, nil
}

func (l *telegramLink) ReportEffect(_ context.Context, command, trace string, evidence orchv1.ComputerEffectEvidence) error {
	l.rmu.Lock()
	defer l.rmu.Unlock()
	if l.failReports > 0 {
		l.failReports--
		return errors.New("orchestrator unreachable")
	}
	if l.reportErr != nil {
		return l.reportErr
	}
	l.reports = append(l.reports, effectReport{command: command, trace: trace, evidence: evidence})
	return nil
}

func (l *telegramLink) reported() []effectReport {
	l.rmu.Lock()
	defer l.rmu.Unlock()
	return append([]effectReport(nil), l.reports...)
}

func startTelegramLoops(t *testing.T, root string, link ports.LoopLink, client ports.TelegramClient) *AssistantLoops {
	t.Helper()
	loops := NewAssistantLoops(AssistantLoopsConfig{Link: link, Root: root, Log: slog.New(slog.DiscardHandler)})
	loops.UseTelegram(client, nil)
	loops.telegramGate.retry = 5 * time.Millisecond
	loops.telegramGate.heldWait = 5 * time.Millisecond
	ctx, cancel := context.WithCancel(t.Context())
	if err := loops.Start(ctx); err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); _ = loops.Close() })
	return loops
}

func telegramBase() loopv1.ActRequest {
	return loopv1.ActRequest{
		Header: wire.V1(), SessionID: "s1", ConversationID: "conv", AgentID: "agent", CommandIDs: []string{"first", "second"},
		Kind: loopv1.KindMessage, Trace: "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
	}
}

func journalEntries(t *testing.T, root string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(root, loopTelegramDir))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// undeliveredEntries lists the journal entries whose report Orchestrator has not taken; a delivered entry stays as the record of its outcome.
func undeliveredEntries(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	for _, name := range journalEntries(t, root) {
		// The atomic writer may rename a temporary file between ReadDir and ReadFile.
		if strings.HasSuffix(name, ".tmp") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(root, loopTelegramDir, name))
		if err != nil {
			t.Fatal(err)
		}
		var w loopTelegramWrite
		if err := json.Unmarshal(raw, &w); err != nil {
			t.Fatal(err)
		}
		if !w.Delivered {
			out = append(out, name)
		}
	}
	return out
}

func TestTelegramWriteAuthorizesThroughTheActionPathAndReportsItsMessageIDs(t *testing.T) {
	root, link, client := t.TempDir(), &telegramLink{}, tgConnected()
	loops := startTelegramLoops(t, root, link, client)
	text, err := loops.telegram.Call(withLoopTelegramBase(t.Context(), telegramBase()), ports.TelegramToolSend, "thread:turn", json.RawMessage(`{"peer":"@anna","text":"secret words"}`))
	if err != nil || !strings.Contains(text, "sent") {
		t.Fatalf("send: %q %v", text, err)
	}
	acts := link.all()
	if len(acts) != 1 || acts[0].Tool != ports.TelegramToolSend || !strings.HasPrefix(acts[0].ActionKey, "thread:turn:telegram_send:") ||
		len(acts[0].CommandIDs) != 2 || acts[0].SessionID != "s1" || acts[0].ConversationID != "conv" {
		t.Fatalf("act: %+v", acts)
	}
	var args loopv1.TelegramWriteArgs
	if json.Unmarshal(acts[0].Arguments, &args) != nil || args.Peer != "@anna" || args.ArgsDigest == "" || args.Text != "secret words" {
		t.Fatalf("the act does not carry the text the owner is shown: %s", acts[0].Arguments)
	}
	if len(client.sendCalls) != 1 || client.sendCalls[0].RandomID != 42 {
		t.Fatalf("the grant's random id was not used: %+v", client.sendCalls)
	}
	reports := link.reported()
	if len(reports) != 1 || reports[0].command != "first" || reports[0].trace != telegramBase().Trace ||
		reports[0].evidence.Status != orchv1.EffectConfirmed || reports[0].evidence.ReceiptID != "user:1:7" ||
		reports[0].evidence.EffectGrantID != "telegram:"+acts[0].ActionKey || reports[0].evidence.EffectFence != 1 || reports[0].evidence.Validate() != nil {
		t.Fatalf("reports: %+v", reports)
	}
	if left := undeliveredEntries(t, root); len(left) != 0 {
		t.Fatalf("a delivered report stayed undelivered: %v", left)
	}
	if kept := journalEntries(t, root); len(kept) != 1 {
		t.Fatalf("the outcome of a delivered write must stay in the journal for a repeat of its grant: %v", kept)
	}
}

func TestTelegramWriteRefusedByMessengerSendsNothing(t *testing.T) {
	root, client := t.TempDir(), tgConnected()
	link := &telegramLink{refuse: &loopv1.ActReceipt{Header: wire.V1(), Status: loopv1.ActRefused, Code: "telegram_send_held", Text: "Not sent yet."}}
	loops := startTelegramLoops(t, root, link, client)
	_, err := loops.telegram.Call(withLoopTelegramBase(t.Context(), telegramBase()), ports.TelegramToolSend, "thread:turn", tgSendArgs)
	if err == nil || !strings.Contains(err.Error(), "Not sent yet.") || !strings.Contains(err.Error(), "telegram_send_held") {
		t.Fatalf("refusal: %v", err)
	}
	if len(client.sendCalls) != 0 || len(link.reported()) != 0 || len(journalEntries(t, root)) != 0 {
		t.Fatal("a refused write was sent, reported or journaled")
	}
}

func TestTelegramWriteNeedsATurnAndALinkThatReports(t *testing.T) {
	client := tgConnected()
	loops := startTelegramLoops(t, t.TempDir(), &telegramLink{}, client)
	if _, err := loops.telegram.Call(t.Context(), ports.TelegramToolSend, "thread:turn", tgSendArgs); err == nil {
		t.Fatal("a write outside a turn was authorized")
	}
	plain := &fakeLoopLink{}
	other := startTelegramLoops(t, t.TempDir(), plain, client)
	if _, err := other.telegram.Call(withLoopTelegramBase(t.Context(), telegramBase()), ports.TelegramToolSend, "thread:turn", tgSendArgs); err == nil || err.Error() != telegramWritesOffText {
		t.Fatalf("a link that cannot report: %v", err)
	}
	if len(plain.all()) != 0 || len(client.sendCalls) != 0 {
		t.Fatal("a write went out through a link that cannot report it")
	}
}

func TestTelegramReportIsRetriedFromItsJournalUntilOrchestratorTakesIt(t *testing.T) {
	root, client := t.TempDir(), tgConnected()
	link := &telegramLink{failReports: 3}
	loops := startTelegramLoops(t, root, link, client)
	text, err := loops.telegram.Call(withLoopTelegramBase(t.Context(), telegramBase()), ports.TelegramToolSend, "thread:turn", tgSendArgs)
	if err != nil || !strings.Contains(text, "not_recorded") {
		t.Fatalf("a message that went out must be told as sent with an unrecorded receipt: %q %v", text, err)
	}
	if len(client.sendCalls) != 1 {
		t.Fatalf("sends: %d", len(client.sendCalls))
	}
	eventually(t, "the journaled report reached Orchestrator", func() bool { return len(link.reported()) == 1 && len(undeliveredEntries(t, root)) == 0 })
	if got := link.reported()[0].evidence; got.Status != orchv1.EffectConfirmed || got.ReceiptID != "user:1:7" {
		t.Fatalf("retried evidence: %+v", got)
	}
}

func TestTelegramReportRefusedForGoodEndsItsJournalEntry(t *testing.T) {
	root, client := t.TempDir(), tgConnected()
	link := &telegramLink{reportErr: orch.ErrStaleFence}
	loops := startTelegramLoops(t, root, link, client)
	if _, err := loops.telegram.Call(withLoopTelegramBase(t.Context(), telegramBase()), ports.TelegramToolSend, "thread:turn", tgSendArgs); err != nil {
		t.Fatal(err)
	}
	if left := undeliveredEntries(t, root); len(left) != 0 {
		t.Fatalf("a refused report would be retried forever: %v", left)
	}
}

func TestTelegramFailedSendIsReportedAsNotClickedWithTheSenderClosed(t *testing.T) {
	root, client := t.TempDir(), tgConnected()
	client.sendErr = ports.ErrTelegramPeerNotFound
	link := &telegramLink{}
	loops := startTelegramLoops(t, root, link, client)
	if _, err := loops.telegram.Call(withLoopTelegramBase(t.Context(), telegramBase()), ports.TelegramToolSend, "thread:turn", tgSendArgs); err == nil {
		t.Fatal("a refused send was told as sent")
	}
	reports := link.reported()
	if len(reports) != 1 || reports[0].evidence.Status != orchv1.EffectNotClicked || reports[0].evidence.StopProof != orchv1.StopSenderClosed || reports[0].evidence.Validate() != nil {
		t.Fatalf("reports: %+v", reports)
	}
}

func TestTelegramAuthorizedWriteWithoutAnOutcomeIsReportedUnknownAfterARestart(t *testing.T) {
	root, client := t.TempDir(), tgConnected()
	link := &telegramLink{}
	first := startTelegramLoops(t, root, link, client)
	grant, err := first.telegramGate.Authorize(withLoopTelegramBase(t.Context(), telegramBase()), ports.TelegramWriteCall{
		Tool: ports.TelegramToolSend, ActionKey: "thread:turn:telegram_send:digest", ArgsDigest: "digest", Peer: "me",
	})
	if err != nil || grant.RandomID != 42 || len(journalEntries(t, root)) != 1 {
		t.Fatalf("authorize: %+v %v, journal %v", grant, err, journalEntries(t, root))
	}
	// The host dies before the call ends: nothing was reported. The new run reports it as unknown and never sends it.
	second := startTelegramLoops(t, root, link, client)
	_ = second
	eventually(t, "the unknown outcome was reported", func() bool { return len(link.reported()) == 1 && len(undeliveredEntries(t, root)) == 0 })
	got := link.reported()[0]
	if got.command != "first" || got.evidence.Status != orchv1.EffectUnknown || got.evidence.EffectGrantID != grant.GrantID || got.evidence.ReceiptID != "" ||
		got.evidence.Validate() != nil {
		t.Fatalf("restart report: %+v", got)
	}
	if len(client.sendCalls) != 0 {
		t.Fatalf("a restart sent the write again: %+v", client.sendCalls)
	}
}

// A repeat of a grant the host already ran is answered from its journal: an edit, a reaction, a read mark and a delete carry no random id, so the
// second run would change the chat again. The outcome survives the report, a restart and a failed edit alike (IMPL-084 R1-A09).
func TestTelegramRepeatedGrantReplaysItsOutcomeAndNeverRunsAgain(t *testing.T) {
	root, link, client := t.TempDir(), &telegramLink{}, tgConnected()
	loops := startTelegramLoops(t, root, link, client)
	edit := json.RawMessage(`{"peer":"@anna","message_id":5,"text":"new words"}`)
	call := func(l *AssistantLoops) (string, error) {
		return l.telegram.Call(withLoopTelegramBase(t.Context(), telegramBase()), ports.TelegramToolEdit, "thread:turn", edit)
	}
	if text, err := call(loops); err != nil || !strings.Contains(text, "sent") {
		t.Fatalf("edit: %q %v", text, err)
	}
	text, err := call(loops)
	if err != nil || !strings.Contains(text, "already_sent") || !strings.Contains(text, `"message_ids":[5]`) {
		t.Fatalf("a repeat must answer with the recorded outcome: %q %v", text, err)
	}
	// The host restarts: the journal alone knows the outcome.
	second := startTelegramLoops(t, root, link, client)
	if text, err := call(second); err != nil || !strings.Contains(text, "already_sent") {
		t.Fatalf("a repeat after a restart: %q %v", text, err)
	}
	if len(client.editCalls) != 1 || len(link.reported()) != 1 {
		t.Fatalf("a repeat changed the chat or reported again: %d edits, %d reports", len(client.editCalls), len(link.reported()))
	}
}

func TestTelegramRepeatedGrantOfAnUnknownOutcomeStaysClosed(t *testing.T) {
	root, link, client := t.TempDir(), &telegramLink{}, tgConnected()
	client.editErr = errors.New("connection reset")
	loops := startTelegramLoops(t, root, link, client)
	edit := json.RawMessage(`{"peer":"@anna","message_id":5,"text":"new words"}`)
	ctx := withLoopTelegramBase(t.Context(), telegramBase())
	if _, err := loops.telegram.Call(ctx, ports.TelegramToolEdit, "thread:turn", edit); err == nil || !strings.Contains(err.Error(), "outcome is unknown") {
		t.Fatalf("an edit that was cut off must be told as unknown: %v", err)
	}
	client.editErr = nil
	if _, err := loops.telegram.Call(ctx, ports.TelegramToolEdit, "thread:turn", edit); err == nil || !strings.Contains(err.Error(), "never run again") {
		t.Fatalf("an unknown outcome must stay closed to the same call: %v", err)
	}
	if len(client.editCalls) != 1 {
		t.Fatalf("an unknown outcome was run again: %d edits", len(client.editCalls))
	}
	if reports := link.reported(); len(reports) != 1 || reports[0].evidence.Status != orchv1.EffectUnknown {
		t.Fatalf("reports: %+v", reports)
	}
}

// A grant given and never finished (the call is still running, or the host stopped in the middle) is unknown to its repeat as well.
func TestTelegramRepeatedGrantStillRunningIsClosedAsUnknown(t *testing.T) {
	root, link, client := t.TempDir(), &telegramLink{}, tgConnected()
	loops := startTelegramLoops(t, root, link, client)
	call := ports.TelegramWriteCall{Tool: ports.TelegramToolEdit, ActionKey: "thread:turn:telegram_edit:digest", ArgsDigest: "digest", Peer: "me"}
	ctx := withLoopTelegramBase(t.Context(), telegramBase())
	first, err := loops.telegramGate.Authorize(ctx, call)
	if err != nil || first.Prior != nil {
		t.Fatalf("the first grant has no prior outcome: %+v %v", first, err)
	}
	again, err := loops.telegramGate.Authorize(ctx, call)
	if err != nil || again.Prior == nil || again.Prior.Status != ports.TelegramWriteUnknown {
		t.Fatalf("a grant that has no outcome yet must come back as unknown: %+v %v", again, err)
	}
}

// The outcome of a delivered write is kept for the retention the decision sets, and dropped after it.
func TestTelegramDeliveredOutcomesAreKeptFourteenDays(t *testing.T) {
	root, client := t.TempDir(), tgConnected()
	var mu sync.Mutex
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	loops := NewAssistantLoops(AssistantLoopsConfig{Link: &telegramLink{}, Root: root, Log: slog.New(slog.DiscardHandler), Now: clock})
	loops.UseTelegram(client, nil)
	ctx, cancel := context.WithCancel(t.Context())
	if err := loops.Start(ctx); err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); _ = loops.Close() })
	base := withLoopTelegramBase(t.Context(), telegramBase())
	if _, err := loops.telegram.Call(base, ports.TelegramToolReact, "thread:turn", json.RawMessage(`{"peer":"@anna","message_id":5,"emoji":"👍"}`)); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	now = now.Add(telegramOutcomeRetention - time.Hour)
	mu.Unlock()
	if _, err := loops.telegram.Call(base, ports.TelegramToolReact, "thread:turn", json.RawMessage(`{"peer":"@anna","message_id":6,"emoji":"👍"}`)); err != nil {
		t.Fatal(err)
	}
	if kept := journalEntries(t, root); len(kept) != 2 {
		t.Fatalf("an outcome inside the retention was dropped: %v", kept)
	}
	mu.Lock()
	now = now.Add(2 * time.Hour)
	mu.Unlock()
	if _, err := loops.telegram.Call(base, ports.TelegramToolReact, "thread:turn", json.RawMessage(`{"peer":"@anna","message_id":7,"emoji":"👍"}`)); err != nil {
		t.Fatal(err)
	}
	if kept := journalEntries(t, root); len(kept) != 2 {
		t.Fatalf("the oldest outcome was kept past the retention (or a newer one dropped): %v", kept)
	}
}

func TestLoopToolCallServesTelegramOnlyFromTheFrozenCatalogue(t *testing.T) {
	for _, tt := range []struct {
		name    string
		profile string
		tool    string
		args    string
		wantOK  bool
		text    string
	}{
		{name: "not a tool", profile: loopv1.ToolProfileComputer, tool: "telegram_nope", args: "{}", text: "Unknown tool."},
		{name: "text catalogue", profile: loopv1.ToolProfileText, tool: loopv1.ToolTelegramStatus, args: "{}", text: "This tool is unavailable in this turn."},
		{name: "text catalogue write", profile: loopv1.ToolProfileText, tool: loopv1.ToolTelegramSend, args: `{"peer":"me","text":"hi"}`, text: "This tool is unavailable in this turn."},
		{name: "a read of the computer catalogue", profile: loopv1.ToolProfileComputer, tool: loopv1.ToolTelegramStatus, args: "{}", wantOK: true, text: "configured"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			barrier := &fakeBarrier{ttl: 1000}
			server := guardedServer{newFakeAgentServer()}
			reports := &loopReports{by: map[string][]loopv1.InputResult{}}
			loops, _ := startProtectedLoops(t, t.TempDir(), barrier, server, reports)
			client := tgConnected()
			loops.UseTelegram(client, nil)
			a := protectedClaim(t, "inbox", 1)
			a.Manifest = profileManifest(a.Manifest.SystemPrompt, a.Manifest.Executor, tt.profile)
			sendProtectedClaim(t, loops, a, loopv1.CommandInputTools)
			eventually(t, "delivered", func() bool { return reports.last(a.HostCommandID).Status == loopv1.StatusDelivered })
			active := reports.last(a.HostCommandID)
			got := loops.toolCall(t.Context(), ports.ToolCall{Tool: tt.tool, ThreadID: active.ThreadID, TurnID: active.TurnID, CallID: "call", Arguments: json.RawMessage(tt.args)})
			if got.Success != tt.wantOK || !strings.Contains(got.Text, tt.text) {
				t.Fatalf("%s: %+v", tt.name, got)
			}
			if len(barrier.all()) != 0 || len(client.sendCalls) != 0 {
				t.Fatalf("%s reached Messenger or Telegram: %d acts, %d sends", tt.name, len(barrier.all()), len(client.sendCalls))
			}
		})
	}
}

// A write Messenger holds behind an earlier one is asked again once; the second answer decides.
func TestTelegramWriteHeldByMessengerIsAskedOnceMore(t *testing.T) {
	root, client := t.TempDir(), tgConnected()
	link := &telegramLink{refuse: &loopv1.ActReceipt{Header: wire.V1(), Status: loopv1.ActRefused, Code: ports.TelegramCodeHeld, Text: "Not sent yet."}}
	loops := startTelegramLoops(t, root, link, client)
	_, err := loops.telegram.Call(withLoopTelegramBase(t.Context(), telegramBase()), ports.TelegramToolSend, "thread:turn", tgSendArgs)
	if err == nil || !strings.Contains(err.Error(), ports.TelegramCodeHeld) {
		t.Fatalf("refusal: %v", err)
	}
	link.mu.Lock()
	acts := len(link.acts)
	link.mu.Unlock()
	if acts != 2 || len(client.sendCalls) != 0 {
		t.Fatalf("a held write was asked %d times and sent %d", acts, len(client.sendCalls))
	}
	// Any other refusal is final at once.
	other := &telegramLink{refuse: &loopv1.ActReceipt{Header: wire.V1(), Status: loopv1.ActRefused, Code: "telegram_write_needs_owner_request", Text: "No."}}
	again := startTelegramLoops(t, t.TempDir(), other, tgConnected())
	if _, err := again.telegram.Call(withLoopTelegramBase(t.Context(), telegramBase()), ports.TelegramToolSend, "thread:turn", tgSendArgs); err == nil {
		t.Fatal("refusal expected")
	}
	other.mu.Lock()
	defer other.mu.Unlock()
	if len(other.acts) != 1 {
		t.Fatalf("another refusal was asked %d times", len(other.acts))
	}
}
