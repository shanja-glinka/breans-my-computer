package hostworker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
)

// workGateCore is a work core behind the socket: it grants by action key, refuses by the scripted errors, and keeps what it was told.
type workGateCore struct {
	mu          sync.Mutex
	authorizeAt []string
	authErrs    []error
	reportErrs  []error
	reports     []workGateReport
}

type workGateReport struct {
	binding ports.WorkParticipantBinding
	grant   ports.TelegramWriteGrant
	receipt ports.TelegramWriteReceipt
}

func (c *workGateCore) TelegramAuthorize(_ context.Context, _ ports.WorkParticipantBinding, call ports.TelegramWriteCall) (ports.TelegramWriteGrant, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.authorizeAt = append(c.authorizeAt, call.ActionKey)
	if len(c.authErrs) > 0 {
		err := c.authErrs[0]
		c.authErrs = c.authErrs[1:]
		if err != nil {
			return ports.TelegramWriteGrant{}, err
		}
	}
	return ports.TelegramWriteGrant{GrantID: "work-" + call.ActionKey, RandomID: 77}, nil
}

func (c *workGateCore) TelegramReport(_ context.Context, b ports.WorkParticipantBinding, g ports.TelegramWriteGrant, r ports.TelegramWriteReceipt) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.reportErrs) > 0 {
		err := c.reportErrs[0]
		c.reportErrs = c.reportErrs[1:]
		if err != nil {
			return err
		}
	}
	c.reports = append(c.reports, workGateReport{binding: b, grant: g, receipt: r})
	return nil
}

func (c *workGateCore) taken() []workGateReport {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]workGateReport(nil), c.reports...)
}

func (c *workGateCore) authorizes() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.authorizeAt)
}

func workGateBinding() ports.WorkParticipantBinding {
	return ports.WorkParticipantBinding{Ref: workskillv1.AttemptRef{WorkID: "work", ExecutionRequestID: "ex-1"}, HostAttemptID: "attempt-1", HostFence: "1", HostGeneration: 4}
}

func newWorkGate(t *testing.T, core *workGateCore) (*workTelegramGate, *workTelegramJournal, string) {
	t.Helper()
	root := t.TempDir()
	j := newWorkTelegramJournal(root, core, slog.New(slog.DiscardHandler))
	j.retry = 5 * time.Millisecond
	gate := j.gate(workGateBinding())
	gate.heldWait = 5 * time.Millisecond
	return gate, j, root
}

func workJournalEntries(t *testing.T, root string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(root, workTelegramDir))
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

func workWriteCall() ports.TelegramWriteCall {
	return ports.TelegramWriteCall{Tool: ports.TelegramToolSend, ActionKey: "attempt-1:telegram_send:ab", ArgsDigest: "ab", Peer: "me", Summary: "send to me: hi"}
}

func eventuallyTrue(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// A write of a Work attempt is journaled when the work core grants it, sent with the grant's random id, and its receipt reaches the work core
// with the binding of the attempt; the delivered receipt ends the journal entry.
func TestWorkGateGrantsJournalsAndReportsTheReceipt(t *testing.T) {
	core := &workGateCore{}
	gate, _, root := newWorkGate(t, core)
	client := tgConnected()
	svc := NewTelegramTools(client, gate)
	out, err := svc.Call(t.Context(), ports.TelegramToolSend, "attempt-1", tgSendArgs)
	if err != nil {
		t.Fatal(err)
	}
	if len(client.sendCalls) != 1 || client.sendCalls[0].RandomID != 77 {
		t.Fatalf("the grant's random id was not used: %+v", client.sendCalls)
	}
	reports := core.taken()
	if len(reports) != 1 || reports[0].binding != workGateBinding() || reports[0].receipt.Status != ports.TelegramWriteConfirmed ||
		len(reports[0].receipt.MessageIDs) != 1 || reports[0].receipt.MessageIDs[0] != 7 || reports[0].grant.GrantID != "work-"+core.authorizeAt[0] {
		t.Fatalf("reports: %+v", reports)
	}
	var answer telegramWriteView
	if err := json.Unmarshal([]byte(out), &answer); err != nil || answer.Status != "sent" {
		t.Fatalf("answer %s: %v", out, err)
	}
	if left := workJournalEntries(t, root); len(left) != 0 {
		t.Fatalf("a delivered receipt left its journal entry: %v", left)
	}
}

// The write is journaled before it can be sent: when the call to Telegram never ends, the entry is on disk without an outcome.
func TestWorkGateJournalsBeforeTheSendAndKeepsNoText(t *testing.T) {
	core := &workGateCore{}
	gate, _, root := newWorkGate(t, core)
	if _, err := gate.Authorize(t.Context(), workWriteCall()); err != nil {
		t.Fatal(err)
	}
	entries := workJournalEntries(t, root)
	if len(entries) != 1 {
		t.Fatalf("journal: %v", entries)
	}
	raw, err := os.ReadFile(filepath.Join(root, workTelegramDir, entries[0]))
	if err != nil {
		t.Fatal(err)
	}
	var w workTelegramWrite
	if json.Unmarshal(raw, &w) != nil || w.Receipt != nil || w.RandomID != 77 || w.Binding != workGateBinding() {
		t.Fatalf("entry %s", raw)
	}
	if strings.Contains(string(raw), "send to me") {
		t.Fatalf("the text of the write was journaled: %s", raw)
	}
}

// A refusal of the work core reaches the model as it is and sends and journals nothing.
func TestWorkGateRefusalSendsNothing(t *testing.T) {
	core := &workGateCore{authErrs: []error{&ports.TelegramWriteRefused{Code: "telegram_write_needs_owner_request", Message: "Not sent. Ask the owner."}}}
	gate, _, root := newWorkGate(t, core)
	client := tgConnected()
	_, err := NewTelegramTools(client, gate).Call(t.Context(), ports.TelegramToolSend, "attempt-1", tgSendArgs)
	if refused, ok := errors.AsType[*ports.TelegramWriteRefused](err); !ok || refused.Code != "telegram_write_needs_owner_request" {
		t.Fatalf("refusal: %v", err)
	}
	if len(client.sendCalls) != 0 || len(core.taken()) != 0 || len(workJournalEntries(t, root)) != 0 {
		t.Fatal("a refused write was sent, reported or journaled")
	}
}

// A failure of the link to the work core is not a refusal: nothing is sent, and the model is told to check the chat.
func TestWorkGateLinkFailureSendsNothing(t *testing.T) {
	core := &workGateCore{authErrs: []error{errors.New("socket closed")}}
	gate, _, root := newWorkGate(t, core)
	client := tgConnected()
	_, err := NewTelegramTools(client, gate).Call(t.Context(), ports.TelegramToolSend, "attempt-1", tgSendArgs)
	if err == nil || len(client.sendCalls) != 0 || len(workJournalEntries(t, root)) != 0 {
		t.Fatalf("a failed link sent or journaled: %v %d", err, len(client.sendCalls))
	}
	if _, refused := errors.AsType[*ports.TelegramWriteRefused](err); refused {
		t.Fatal("a failed link was taken for a refusal")
	}
}

// A write held behind an earlier one is asked again once after the wait, and goes through when the hold is gone.
func TestWorkGateRetriesAHeldWriteOnce(t *testing.T) {
	held := &ports.TelegramWriteRefused{Code: ports.TelegramCodeHeld, Message: "wait"}
	core := &workGateCore{authErrs: []error{held, nil}}
	gate, _, _ := newWorkGate(t, core)
	if _, err := gate.Authorize(t.Context(), workWriteCall()); err != nil || core.authorizes() != 2 {
		t.Fatalf("a held write was not retried into a grant: %v after %d asks", err, core.authorizes())
	}
	// Held twice: the refusal reaches the model after exactly two asks.
	core = &workGateCore{authErrs: []error{held, held}}
	gate, _, _ = newWorkGate(t, core)
	_, err := gate.Authorize(t.Context(), workWriteCall())
	if refused, ok := errors.AsType[*ports.TelegramWriteRefused](err); !ok || refused.Code != ports.TelegramCodeHeld || core.authorizes() != 2 {
		t.Fatalf("a write held twice: %v after %d asks", err, core.authorizes())
	}
	// Any other refusal is final at once.
	core = &workGateCore{authErrs: []error{&ports.TelegramWriteRefused{Code: "tool_unavailable"}}}
	gate, _, _ = newWorkGate(t, core)
	if _, err := gate.Authorize(t.Context(), workWriteCall()); err == nil || core.authorizes() != 1 {
		t.Fatalf("another refusal was retried: %v after %d asks", err, core.authorizes())
	}
}

// The wait between the two asks ends with the call.
func TestWorkGateHeldRetryStopsWithTheCall(t *testing.T) {
	core := &workGateCore{authErrs: []error{&ports.TelegramWriteRefused{Code: ports.TelegramCodeHeld}}}
	gate, _, _ := newWorkGate(t, core)
	gate.heldWait = time.Hour
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := gate.Authorize(ctx, workWriteCall()); !errors.Is(err, context.Canceled) || core.authorizes() != 1 {
		t.Fatalf("the wait outlived the call: %v after %d asks", err, core.authorizes())
	}
}

// A receipt the work core cannot take now stays journaled and is delivered by the background retry.
func TestWorkGateKeepsAReceiptTheCoreDidNotTakeAndRetries(t *testing.T) {
	core := &workGateCore{reportErrs: []error{errors.New("core restarting")}}
	gate, j, root := newWorkGate(t, core)
	j.Recover(t.Context())
	client := tgConnected()
	if _, err := NewTelegramTools(client, gate).Call(t.Context(), ports.TelegramToolSend, "attempt-1", tgSendArgs); err != nil {
		t.Fatalf("a sent message must keep its answer: %v", err)
	}
	eventuallyTrue(t, "the retried receipt", func() bool { return len(core.taken()) == 1 })
	eventuallyTrue(t, "the journal entry to end", func() bool { return len(workJournalEntries(t, root)) == 0 })
	if got := core.taken()[0].receipt; got.Status != ports.TelegramWriteConfirmed || len(got.MessageIDs) != 1 {
		t.Fatalf("receipt after the retry: %+v", got)
	}
}

// A grant journaled without an outcome belongs to a host that died: after the restart it is reported as unknown, and nothing is sent again.
func TestWorkGateRecoveryReportsAnOpenGrantAsUnknownAndNeverResends(t *testing.T) {
	core := &workGateCore{}
	gate, first, root := newWorkGate(t, core)
	if _, err := gate.Authorize(t.Context(), workWriteCall()); err != nil {
		t.Fatal(err)
	}
	_ = first // the first process dies here: its journal entry has no outcome
	client := tgConnected()
	restarted := newWorkTelegramJournal(root, core, slog.New(slog.DiscardHandler))
	restarted.retry = 5 * time.Millisecond
	ctx, cancel := context.WithCancel(t.Context())
	restarted.Recover(ctx)
	eventuallyTrue(t, "the unknown report", func() bool { return len(core.taken()) == 1 })
	cancel()
	restarted.Wait()
	got := core.taken()[0]
	if got.receipt.Status != ports.TelegramWriteUnknown || got.binding != workGateBinding() || got.grant.GrantID != "work-"+workWriteCall().ActionKey {
		t.Fatalf("recovery report: %+v", got)
	}
	if len(client.sendCalls) != 0 || len(workJournalEntries(t, root)) != 0 {
		t.Fatalf("recovery sent %d messages and left %v", len(client.sendCalls), workJournalEntries(t, root))
	}
}

// A journal entry that is not a valid write is left alone and never reported.
func TestWorkGateRecoverySkipsInvalidEntries(t *testing.T) {
	core := &workGateCore{}
	root := t.TempDir()
	dir := filepath.Join(root, workTelegramDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bad.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	j := newWorkTelegramJournal(root, core, slog.New(slog.DiscardHandler))
	ctx, cancel := context.WithCancel(t.Context())
	j.Recover(ctx)
	cancel()
	j.Wait()
	if len(core.taken()) != 0 {
		t.Fatalf("an invalid entry was reported: %+v", core.taken())
	}
}

func TestWorkGateReportCarriesTheLabelAndTheCodeToTheCore(t *testing.T) {
	core := &workGateCore{}
	gate, _, _ := newWorkGate(t, core)
	grant, err := gate.Authorize(t.Context(), workWriteCall())
	if err != nil {
		t.Fatal(err)
	}
	if err := gate.Report(t.Context(), grant, ports.TelegramWriteReceipt{Status: ports.TelegramWriteFailed, PeerRef: "@andrea", Peer: "@andrea", Code: "forbidden"}); err != nil {
		t.Fatal(err)
	}
	reports := core.taken()
	if len(reports) != 1 || reports[0].receipt.Peer != "@andrea" || reports[0].receipt.Code != "forbidden" {
		t.Fatalf("reports: %+v", reports)
	}
}

func TestFailedSendNamesTheChatByItsUsernameAndItsCode(t *testing.T) {
	core := &workGateCore{}
	gate, _, _ := newWorkGate(t, core)
	client := tgConnected()
	client.sendErr = ports.ErrTelegramFloodWait
	svc := NewTelegramTools(client, gate)
	if _, err := svc.Call(t.Context(), ports.TelegramToolSend, "attempt-1", json.RawMessage(`{"peer":"@andrea","text":"hi"}`)); err == nil {
		t.Fatal("a failed send did not fail the call")
	}
	reports := core.taken()
	if len(reports) != 1 || reports[0].receipt.Status != ports.TelegramWriteFailed || reports[0].receipt.Code != "flood_wait" ||
		reports[0].receipt.Peer != "@andrea" || reports[0].receipt.PeerRef != "@andrea" {
		t.Fatalf("reports: %+v", reports)
	}
}

func TestChatKnownByItsReferenceIsLabelledByItsResolvedName(t *testing.T) {
	cases := []struct {
		name string
		peer ports.TelegramPeer
		want string
	}{
		{"title", ports.TelegramPeer{Ref: "user:42", Title: "Anna K", Username: "annak"}, "Anna K"},
		{"username", ports.TelegramPeer{Ref: "user:42", Username: "annak"}, "@annak"},
		{"neither", ports.TelegramPeer{Ref: "user:42"}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			core := &workGateCore{}
			gate, _, _ := newWorkGate(t, core)
			client := tgConnected()
			client.sendErr = ports.ErrTelegramForbidden
			client.resolved = map[string]ports.TelegramPeer{"user:42": c.peer}
			svc := NewTelegramTools(client, gate)
			if _, err := svc.Call(t.Context(), ports.TelegramToolSend, "attempt-1", json.RawMessage(`{"peer":"user:42","text":"hi"}`)); err == nil {
				t.Fatal("a refused send did not fail the call")
			}
			reports := core.taken()
			if len(reports) != 1 || reports[0].receipt.Peer != c.want || reports[0].receipt.Code != "forbidden" || reports[0].receipt.PeerRef != "user:42" {
				t.Fatalf("reports: %+v", reports)
			}
			if client.resolveCalls != 1 {
				t.Fatalf("the name was looked up %d times, want once", client.resolveCalls)
			}
		})
	}
}

func TestChatWhoseNameCannotBeResolvedHasNoLabelAndTheReceiptStillGoes(t *testing.T) {
	core := &workGateCore{}
	gate, _, _ := newWorkGate(t, core)
	client := tgConnected()
	client.sendErr = ports.ErrTelegramForbidden
	svc := NewTelegramTools(client, gate) // Resolve finds no peer: the lookup fails
	if _, err := svc.Call(t.Context(), ports.TelegramToolSend, "attempt-1", json.RawMessage(`{"peer":"user:42","text":"hi"}`)); err == nil {
		t.Fatal("a refused send did not fail the call")
	}
	reports := core.taken()
	if len(reports) != 1 || reports[0].receipt.Peer != "" || reports[0].receipt.Code != "forbidden" || reports[0].receipt.PeerRef != "user:42" {
		t.Fatalf("reports: %+v", reports)
	}
	if client.resolveCalls != 1 {
		t.Fatalf("a failed lookup was retried: %d calls", client.resolveCalls)
	}
}

func TestOwnerLabelIsTheNameCutToTheBound(t *testing.T) {
	got := telegramLabelOf("Andrea\nRossini" + strings.Repeat("ш", 80))
	if strings.ContainsAny(got, "\n\r") || utf8.RuneCountInString(got) != telegramLabelMax {
		t.Fatalf("label %q", got)
	}
}

func TestFailureCodeNamesOnlyTheSafeClasses(t *testing.T) {
	if got := telegramFailureCode(fmt.Errorf("wrapped: %w", ports.ErrTelegramFloodWait)); got != "flood_wait" {
		t.Fatalf("flood wait code %q", got)
	}
	if got := telegramFailureCode(errors.New("Flood Wait: <text>")); got != "" {
		t.Fatalf("an unknown error has the code %q", got)
	}
}

// A grant the journal already holds is never run again, and its entry is never overwritten: the repeat comes back with the outcome the journal has,
// unknown while the first run has none (IMPL-084 R1-A09).
func TestWorkGateAnswersARepeatedGrantWithItsPriorOutcome(t *testing.T) {
	core := &workGateCore{reportErrs: []error{errors.New("the work core is unreachable")}}
	gate, _, root := newWorkGate(t, core)
	call := ports.TelegramWriteCall{Tool: ports.TelegramToolEdit, ActionKey: "attempt-1:telegram_edit:d", Peer: "@anna", Summary: "edit a message"}
	first, err := gate.Authorize(t.Context(), call)
	if err != nil || first.Prior != nil {
		t.Fatalf("the first grant has no prior outcome: %+v %v", first, err)
	}
	running, err := gate.Authorize(t.Context(), call)
	if err != nil || running.Prior == nil || running.Prior.Status != ports.TelegramWriteUnknown {
		t.Fatalf("a grant without an outcome must come back as unknown: %+v %v", running, err)
	}
	if err := gate.Report(t.Context(), first, ports.TelegramWriteReceipt{Status: ports.TelegramWriteConfirmed, MessageIDs: []int{5}, PeerRef: "user:9"}); err == nil {
		t.Fatal("the report was taken by a work core that is unreachable")
	}
	done, err := gate.Authorize(t.Context(), call)
	if err != nil || done.Prior == nil || done.Prior.Status != ports.TelegramWriteConfirmed || len(done.Prior.MessageIDs) != 1 || done.Prior.MessageIDs[0] != 5 {
		t.Fatalf("a repeat must carry the outcome of the first run: %+v %v", done, err)
	}
	if entries := workJournalEntries(t, root); len(entries) != 1 {
		t.Fatalf("the repeat overwrote or added a journal entry: %v", entries)
	}
}
