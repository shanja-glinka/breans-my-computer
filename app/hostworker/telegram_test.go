package hostworker

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// tgSecretToken stands for the token link of a QR login: no answer of the service may carry it.
const tgSecretToken = "tg://login?token=SECRET-TOKEN-VALUE"

// tgFakeClient answers the calls the tests make; any other method of the port panics through the nil embedded interface.
type tgFakeClient struct {
	ports.TelegramClient
	configured   bool
	loggedIn     bool
	sendErr      error
	sendCalls    []ports.TelegramSend
	forwardCalls []ports.TelegramForward
	forwardErr   error
	// forwardPartial makes a failing forward still return its first message, as an accepted forward whose answer lacks some ids does.
	forwardPartial bool
	history        []ports.TelegramMessage
	dialogs        ports.TelegramDialogPage
	// resolved holds the peers Resolve knows by their reference; any other reference is not found. resolveCalls counts the lookups.
	resolved     map[string]ports.TelegramPeer
	resolveCalls int
	// The queries and the writes that change a chat, kept in the order they came.
	dialogQueries []ports.TelegramDialogQuery
	mediaCalls    []ports.TelegramSendMedia
	editCalls     []string
	editErr       error
	markCalls     []int
	reactCalls    []int
	deleteCalls   [][]int
}

func (f *tgFakeClient) Status(context.Context) (ports.TelegramStatus, error) {
	return ports.TelegramStatus{Configured: f.configured, LoggedIn: f.loggedIn, Self: ports.TelegramPeer{Ref: "user:1", Kind: ports.TelegramPeerUser, Title: "Me"}}, nil
}

func (f *tgFakeClient) StartQRLogin(context.Context) (string, error) { return "login-1", nil }

func (f *tgFakeClient) LoginState(string) (ports.TelegramLoginState, error) {
	return ports.TelegramLoginState{State: ports.TelegramLoginWaitingScan, TokenURL: tgSecretToken, Expires: time.Date(2099, 12, 8, 12, 0, 0, 0, time.UTC)}, nil
}

func (f *tgFakeClient) Dialogs(_ context.Context, q ports.TelegramDialogQuery) (ports.TelegramDialogPage, error) {
	f.dialogQueries = append(f.dialogQueries, q)
	return f.dialogs, nil
}

func (f *tgFakeClient) SendMedia(_ context.Context, m ports.TelegramSendMedia) (ports.TelegramSent, error) {
	f.mediaCalls = append(f.mediaCalls, m)
	return ports.TelegramSent{MessageID: 8, PeerRef: "user:1"}, nil
}

func (f *tgFakeClient) Edit(_ context.Context, _ string, _ int, text string) error {
	f.editCalls = append(f.editCalls, text)
	return f.editErr
}

func (f *tgFakeClient) MarkRead(_ context.Context, _ string, maxID int) error {
	f.markCalls = append(f.markCalls, maxID)
	return nil
}

func (f *tgFakeClient) React(_ context.Context, _ string, id int, _ string) error {
	f.reactCalls = append(f.reactCalls, id)
	return nil
}

func (f *tgFakeClient) Delete(_ context.Context, _ string, ids []int, _ bool) error {
	f.deleteCalls = append(f.deleteCalls, ids)
	return nil
}

func (f *tgFakeClient) Resolve(_ context.Context, ref string) (ports.TelegramPeer, error) {
	f.resolveCalls++
	if peer, ok := f.resolved[ref]; ok {
		return peer, nil
	}
	return ports.TelegramPeer{}, ports.ErrTelegramPeerNotFound
}

func (f *tgFakeClient) History(context.Context, string, ports.TelegramHistoryQuery) ([]ports.TelegramMessage, error) {
	return f.history, nil
}

func (f *tgFakeClient) Send(_ context.Context, s ports.TelegramSend) (ports.TelegramSent, error) {
	f.sendCalls = append(f.sendCalls, s)
	if f.sendErr != nil {
		return ports.TelegramSent{}, f.sendErr
	}
	return ports.TelegramSent{MessageID: 7, PeerRef: "user:1"}, nil
}

func (f *tgFakeClient) Forward(_ context.Context, fw ports.TelegramForward) ([]ports.TelegramSent, error) {
	f.forwardCalls = append(f.forwardCalls, fw)
	if f.forwardErr != nil {
		if f.forwardPartial {
			return []ports.TelegramSent{{MessageID: 100, PeerRef: fw.ToPeer}, {MessageID: 0, PeerRef: fw.ToPeer}}, f.forwardErr
		}
		return nil, f.forwardErr
	}
	out := make([]ports.TelegramSent, 0, len(fw.MessageIDs))
	for i := range fw.MessageIDs {
		out = append(out, ports.TelegramSent{MessageID: 100 + i, PeerRef: fw.ToPeer})
	}
	return out, nil
}

// tgFakeGate grants every call with random id 42 unless refuse is set, and keeps the receipts it is given.
type tgFakeGate struct {
	refuse    error
	reportErr error
	// prior, when set, is the recorded outcome the gate answers every grant with.
	prior *ports.TelegramWriteReceipt
	// onAuthorize, when set, runs inside each grant, as another call of the host would between the grant and the run.
	onAuthorize func()
	calls       []ports.TelegramWriteCall
	receipts    []ports.TelegramWriteReceipt
}

func (g *tgFakeGate) Authorize(_ context.Context, c ports.TelegramWriteCall) (ports.TelegramWriteGrant, error) {
	g.calls = append(g.calls, c)
	if g.onAuthorize != nil {
		g.onAuthorize()
	}
	if g.refuse != nil {
		return ports.TelegramWriteGrant{}, g.refuse
	}
	return ports.TelegramWriteGrant{GrantID: "grant-1", RandomID: 42, Prior: g.prior}, nil
}

func (g *tgFakeGate) Report(_ context.Context, _ ports.TelegramWriteGrant, r ports.TelegramWriteReceipt) error {
	g.receipts = append(g.receipts, r)
	return g.reportErr
}

func tgConnected() *tgFakeClient {
	return &tgFakeClient{configured: true, loggedIn: true}
}

// tgSendArgs is the arguments of a plain send to the owner's saved messages.
var tgSendArgs = json.RawMessage(`{"peer":"me","text":"hi"}`)

func TestUnconfiguredClientAnswersEveryToolWithTheNotConfiguredText(t *testing.T) {
	gate := &tgFakeGate{}
	svc := NewTelegramTools(&tgFakeClient{configured: false}, gate)
	for _, name := range ports.TelegramToolNames() {
		_, err := svc.Call(t.Context(), name, "thread:turn:1", json.RawMessage(`{}`))
		if err == nil || err.Error() != telegramNotConfiguredText {
			t.Fatalf("%s: got %v", name, err)
		}
	}
	if len(gate.calls) != 0 {
		t.Fatalf("an unconfigured client reached the gate %d times", len(gate.calls))
	}
}

func TestNilClientAnswersNotConfigured(t *testing.T) {
	_, err := NewTelegramTools(nil, nil).Call(t.Context(), ports.TelegramToolStatus, "k", nil)
	if err == nil || err.Error() != telegramNotConfiguredText {
		t.Fatalf("nil client: %v", err)
	}
}

func TestNilGateRefusesWritesAndKeepsReads(t *testing.T) {
	svc := NewTelegramTools(tgConnected(), nil)
	_, err := svc.Call(t.Context(), ports.TelegramToolSend, "k", tgSendArgs)
	if err == nil || err.Error() != telegramWritesOffText {
		t.Fatalf("write without gate: %v", err)
	}
	text, err := svc.Call(t.Context(), ports.TelegramToolDialogs, "k", nil)
	if err != nil || !strings.Contains(text, "dialogs") {
		t.Fatalf("read without gate: %q %v", text, err)
	}
}

func TestLoginReturnsTheIDAndStateNeverTheTokenLink(t *testing.T) {
	svc := NewTelegramTools(&tgFakeClient{configured: true}, &tgFakeGate{})
	text, err := svc.Call(t.Context(), ports.TelegramToolLogin, "k", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "login-1") || !strings.Contains(text, "waiting_scan") {
		t.Fatalf("login answer lacks id or state: %s", text)
	}
	if strings.Contains(text, "SECRET-TOKEN-VALUE") || strings.Contains(text, "tg://") {
		t.Fatalf("login answer carries the token link: %s", text)
	}
}

func TestSendConfirmsWithTheGrantRandomIDAndTheMessageID(t *testing.T) {
	client, gate := tgConnected(), &tgFakeGate{}
	text, err := NewTelegramTools(client, gate).Call(t.Context(), ports.TelegramToolSend, "thread:turn:1", tgSendArgs)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, `"message_ids":[7]`) {
		t.Fatalf("answer lacks the message id: %s", text)
	}
	if len(client.sendCalls) != 1 || client.sendCalls[0].RandomID != 42 || client.sendCalls[0].Text != "hi" {
		t.Fatalf("send calls: %+v", client.sendCalls)
	}
	if len(gate.calls) != 1 || !strings.HasPrefix(gate.calls[0].ActionKey, "thread:turn:1:telegram_send:") || gate.calls[0].Peer != "me" || gate.calls[0].ArgsDigest == "" {
		t.Fatalf("gate call: %+v", gate.calls)
	}
	if len(gate.receipts) != 1 || gate.receipts[0].Status != ports.TelegramWriteConfirmed || len(gate.receipts[0].MessageIDs) != 1 || gate.receipts[0].MessageIDs[0] != 7 {
		t.Fatalf("receipt: %+v", gate.receipts)
	}
}

// TestSendShowsItsTextToTheGate checks that the text of a send reaches the gate as the text the owner is shown in the mark of the write.
func TestSendShowsItsTextToTheGate(t *testing.T) {
	client, gate := tgConnected(), &tgFakeGate{}
	if _, err := NewTelegramTools(client, gate).Call(t.Context(), ports.TelegramToolSend, "thread:turn:1", tgSendArgs); err != nil {
		t.Fatal(err)
	}
	if len(gate.calls) != 1 || gate.calls[0].Text != "hi" {
		t.Fatalf("the gate was told to show %+v, want the text of the send", gate.calls)
	}
}

func TestDuplicateSendIsConfirmedWithoutIDs(t *testing.T) {
	client, gate := tgConnected(), &tgFakeGate{}
	client.sendErr = ports.ErrTelegramDuplicate
	text, err := NewTelegramTools(client, gate).Call(t.Context(), ports.TelegramToolSend, "k", tgSendArgs)
	if err != nil || !strings.Contains(text, "already_sent") {
		t.Fatalf("duplicate: %q %v", text, err)
	}
	if len(gate.receipts) != 1 || gate.receipts[0].Status != ports.TelegramWriteConfirmed || gate.receipts[0].MessageIDs != nil {
		t.Fatalf("duplicate receipt: %+v", gate.receipts)
	}
}

func TestUnknownOutcomeIsReportedUnknownAndNotRetried(t *testing.T) {
	client, gate := tgConnected(), &tgFakeGate{}
	client.sendErr = ports.ErrTelegramUnavailable
	_, err := NewTelegramTools(client, gate).Call(t.Context(), ports.TelegramToolSend, "k", tgSendArgs)
	if err == nil {
		t.Fatal("unknown outcome answered as success")
	}
	if len(client.sendCalls) != 1 {
		t.Fatalf("the send was repeated %d times", len(client.sendCalls))
	}
	if len(gate.receipts) != 1 || gate.receipts[0].Status != ports.TelegramWriteUnknown {
		t.Fatalf("receipt: %+v", gate.receipts)
	}
}

func TestRefusedBeforeSendIsReportedFailed(t *testing.T) {
	client, gate := tgConnected(), &tgFakeGate{}
	client.sendErr = ports.ErrTelegramPeerNotFound
	_, err := NewTelegramTools(client, gate).Call(t.Context(), ports.TelegramToolSend, "k", json.RawMessage(`{"peer":"nobody","text":"hi"}`))
	if !errors.Is(err, ports.ErrTelegramPeerNotFound) {
		t.Fatalf("error: %v", err)
	}
	if len(gate.receipts) != 1 || gate.receipts[0].Status != ports.TelegramWriteFailed || gate.receipts[0].Error == "" {
		t.Fatalf("receipt: %+v", gate.receipts)
	}
}

func TestAuthorizeRefusalSendsNothing(t *testing.T) {
	client, gate := tgConnected(), &tgFakeGate{refuse: errors.New("the owner did not approve")}
	_, err := NewTelegramTools(client, gate).Call(t.Context(), ports.TelegramToolSend, "k", tgSendArgs)
	if err == nil || len(client.sendCalls) != 0 || len(gate.receipts) != 0 {
		t.Fatalf("refused call: err %v, sends %d, receipts %d", err, len(client.sendCalls), len(gate.receipts))
	}
}

func TestWriteWhileLoggedOutIsRefusedBeforeTheGate(t *testing.T) {
	client, gate := &tgFakeClient{configured: true}, &tgFakeGate{}
	_, err := NewTelegramTools(client, gate).Call(t.Context(), ports.TelegramToolSend, "k", tgSendArgs)
	if !errors.Is(err, ports.ErrTelegramNotLoggedIn) || len(gate.calls) != 0 {
		t.Fatalf("logged out write: %v, gate calls %d", err, len(gate.calls))
	}
}

func TestForwardUsesOneRandomIDPerMessage(t *testing.T) {
	client, gate := tgConnected(), &tgFakeGate{}
	_, err := NewTelegramTools(client, gate).Call(t.Context(), ports.TelegramToolForward, "k", json.RawMessage(`{"from_peer":"chat:1","message_ids":[5,6],"to_peer":"me","sign":true}`))
	if err != nil {
		t.Fatal(err)
	}
	// The signed line takes the grant's random id; each forwarded message the next one. The line follows the forward.
	if len(client.sendCalls) != 1 || client.sendCalls[0].RandomID != 42 {
		t.Fatalf("signed line of the forward: %+v", client.sendCalls)
	}
	if len(client.forwardCalls) != 1 || len(client.forwardCalls[0].RandomIDs) != 2 || client.forwardCalls[0].RandomIDs[0] != 43 || client.forwardCalls[0].RandomIDs[1] != 44 {
		t.Fatalf("forward random ids: %+v", client.forwardCalls)
	}
	if len(gate.receipts) != 1 || len(gate.receipts[0].MessageIDs) != 3 {
		t.Fatalf("forward receipt: %+v", gate.receipts)
	}
}

func TestStrictArgumentsRefuseUnknownFieldsBeforeAnyCall(t *testing.T) {
	client, gate := tgConnected(), &tgFakeGate{}
	_, err := NewTelegramTools(client, gate).Call(t.Context(), ports.TelegramToolSend, "k", json.RawMessage(`{"peer":"me","text":"x","extra":1}`))
	if !errors.Is(err, ports.ErrTelegramInvalidInput) || len(gate.calls) != 0 || len(client.sendCalls) != 0 {
		t.Fatalf("unknown field: %v, gate %d, sends %d", err, len(gate.calls), len(client.sendCalls))
	}
}

func TestUnknownToolIsRefused(t *testing.T) {
	if _, err := NewTelegramTools(tgConnected(), &tgFakeGate{}).Call(t.Context(), "telegram_nope", "k", nil); err == nil {
		t.Fatal("unknown tool accepted")
	}
}

func TestHistoryTruncatesEachTextTo4000Characters(t *testing.T) {
	client := tgConnected()
	client.history = []ports.TelegramMessage{{ID: 9, Text: strings.Repeat("я", 5000), Date: time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)}}
	text, err := NewTelegramTools(client, &tgFakeGate{}).Call(t.Context(), ports.TelegramToolHistory, "k", json.RawMessage(`{"peer":"user:1"}`))
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Messages []struct {
			ID            int    `json:"id"`
			Text          string `json:"text"`
			TextTruncated bool   `json:"text_truncated"`
		} `json:"messages"`
	}
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Messages) != 1 || len([]rune(out.Messages[0].Text)) != 4000 || !out.Messages[0].TextTruncated {
		t.Fatalf("history view: %+v", out)
	}
}

func TestReportFailureAfterASentMessageKeepsTheAnswer(t *testing.T) {
	client, gate := tgConnected(), &tgFakeGate{reportErr: errors.New("gate down")}
	text, err := NewTelegramTools(client, gate).Call(t.Context(), ports.TelegramToolSend, "k", tgSendArgs)
	if err != nil || !strings.Contains(text, "not_recorded") {
		t.Fatalf("sent message with unrecorded receipt: %q %v", text, err)
	}
}

func TestWriteActionKeyFollowsTheArgumentsNotTheCall(t *testing.T) {
	client, gate := tgConnected(), &tgFakeGate{}
	svc := NewTelegramTools(client, gate)
	for _, args := range []json.RawMessage{json.RawMessage(`{"peer":"me","text":"hi"}`), json.RawMessage(`{ "text" : "hi", "peer": "me" }`)} {
		if _, err := svc.Call(t.Context(), ports.TelegramToolSend, "thread:turn:1", args); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := svc.Call(t.Context(), ports.TelegramToolSend, "thread:turn:1", json.RawMessage(`{"peer":"me","text":"ho"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Call(t.Context(), ports.TelegramToolSend, "thread:turn:2", tgSendArgs); err != nil {
		t.Fatal(err)
	}
	if len(gate.calls) != 4 {
		t.Fatalf("gate calls %d", len(gate.calls))
	}
	equal := gate.calls[0].ActionKey
	if gate.calls[1].ActionKey != equal {
		t.Fatalf("equal arguments got two keys: %s and %s", equal, gate.calls[1].ActionKey)
	}
	if gate.calls[2].ActionKey == equal {
		t.Fatal("different arguments share one key")
	}
	if gate.calls[3].ActionKey == equal {
		t.Fatal("the same arguments in another turn share a key")
	}
	if !strings.HasPrefix(equal, "thread:turn:1:telegram_send:") {
		t.Fatalf("key does not carry the scope and the tool: %s", equal)
	}
	if gate.calls[1].ArgsDigest != gate.calls[0].ArgsDigest {
		t.Fatal("equal arguments have different digests")
	}
}

func TestWriteWithoutScopeIsRefused(t *testing.T) {
	client, gate := tgConnected(), &tgFakeGate{}
	_, err := NewTelegramTools(client, gate).Call(t.Context(), ports.TelegramToolSend, "", tgSendArgs)
	if !errors.Is(err, ports.ErrTelegramInvalidInput) || len(gate.calls) != 0 || len(client.sendCalls) != 0 {
		t.Fatalf("write without scope: %v, gate %d, sends %d", err, len(gate.calls), len(client.sendCalls))
	}
}

func TestOfferedToolsWithholdWritesWhileTheGateIsNil(t *testing.T) {
	if got := NewTelegramTools(tgConnected(), nil).OfferedTools(); !slices.Equal(got, ports.TelegramReadToolNames()) {
		t.Fatalf("offered without gate: %v", got)
	}
	if got := NewTelegramTools(tgConnected(), &tgFakeGate{}).OfferedTools(); !slices.Equal(got, ports.TelegramToolNames()) {
		t.Fatalf("offered with gate: %v", got)
	}
	if got := (*TelegramTools)(nil).OfferedTools(); got != nil {
		t.Fatalf("nil service offers %v", got)
	}
}
