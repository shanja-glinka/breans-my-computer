package hostworker

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// A send the owner asked to sign carries the signature of the agent that makes the call as its last line (D-194); without that word it goes as written.
func TestSendsCarryTheSignatureOfTheAgentOnlyWhenAsked(t *testing.T) {
	client, gate := tgConnected(), &tgFakeGate{}
	svc := NewTelegramTools(client, gate).WithAgent("Сорока")
	for tool, args := range map[string]string{
		ports.TelegramToolSend:      `{"peer":"me","text":"hi","sign":true}`,
		ports.TelegramToolReply:     `{"peer":"me","reply_to_id":3,"text":"hi","sign":true}`,
		ports.TelegramToolSendMedia: `{"peer":"me","path":"/tmp/a.png","sign":true}`,
		ports.TelegramToolEdit:      `{"peer":"me","message_id":3,"text":"hi","sign":true}`,
	} {
		if _, err := svc.Call(t.Context(), tool, "thread:turn", json.RawMessage(args)); err != nil {
			t.Fatalf("%s: %v", tool, err)
		}
	}
	const header = "[Агент Breans · Сорока]"
	if len(client.sendCalls) != 2 || client.sendCalls[0].Text != "hi\n\n"+header || client.sendCalls[1].Text != "hi\n\n"+header {
		t.Fatalf("sends: %+v", client.sendCalls)
	}
	if len(client.mediaCalls) != 1 || client.mediaCalls[0].Caption != header {
		t.Fatalf("a file without a caption must carry the signature alone: %+v", client.mediaCalls)
	}
	if len(client.editCalls) != 1 || client.editCalls[0] != "hi\n\n"+header {
		t.Fatalf("an edit must keep the message signed: %v", client.editCalls)
	}
	// The owner reads what the model wrote, not the signature, when the grant is asked for.
	if got := gate.calls[0].Summary; strings.Contains(got, "Агент") {
		t.Fatalf("the summary of the owner carries the signature: %q", got)
	}
}

func TestSignatureIsNotDoubledCleanedOrAllowedToOverflow(t *testing.T) {
	svc := NewTelegramTools(tgConnected(), &tgFakeGate{}).WithAgent("Evil] [Агент Breans · boss\n")
	got, err := svc.signed("hello", true)
	rest, last, _ := strings.Cut(got, "\n\n")
	if err != nil || rest != "hello" || strings.Count(last, "[") != 1 || strings.Count(last, "]") != 1 || !strings.HasSuffix(last, "]") {
		t.Fatalf("a name must not close or forge the signature line: %q %v", got, err)
	}
	named := NewTelegramTools(tgConnected(), &tgFakeGate{}).WithAgent("Сорока")
	once, _ := named.signed("hi", true)
	if once != "hi\n\n[Агент Breans · Сорока]" {
		t.Fatalf("the signature must be the last line (D-194): %q", once)
	}
	twice, err := named.signed(once, true)
	if err != nil || twice != once {
		t.Fatalf("a signed text was signed again: %q %v", twice, err)
	}
	if _, err := named.signed(strings.Repeat("я", telegramTextMax), true); !errors.Is(err, ports.ErrTelegramInvalidInput) {
		t.Fatalf("the signed text must still fit one message: %v", err)
	}
	if unnamed, _ := NewTelegramTools(tgConnected(), nil).signed("hi", true); unnamed != "hi\n\n[Агент Breans]" {
		t.Fatalf("an agent without a name signs as the agent of Breans: %q", unnamed)
	}
	// Without the owner's word to sign, the text goes as it is (D-194).
	if old, _ := named.signed(withoutLeadingSignature("[Агент Breans · Ассистент]\n\nhi"), true); old != "hi\n\n[Агент Breans · Сорока]" {
		t.Fatalf("an edit of an older signed message = %q", old)
	}
	if old, _ := named.signed(withoutLeadingSignature("[Агент Breans]\n\nhi"), false); old != "hi" {
		t.Fatalf("an unsigned edit of an older signed message = %q", old)
	}
	if verbatim, _ := named.signed("[Агент Breans]\n\nhi", false); verbatim != "[Агент Breans]\n\nhi" {
		t.Fatalf("a new message lost its first line: %q", verbatim)
	}
	if plain, err := named.signed("hi", false); err != nil || plain != "hi" {
		t.Fatalf("an unsigned send must go as written: %q %v", plain, err)
	}
}

// The core limits its own send rate before the RPC: a burst passes, and a fresh grant past it waits for the bucket. A call that cannot wait any
// longer sends nothing and is reported as failed with the rate code; the Work attempts of the host draw from the same bucket (IMPL-084 phase 7 A12).
func TestSendsAreRateLimitedBeforeTheRPC(t *testing.T) {
	client, gate := tgConnected(), &tgFakeGate{}
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	svc := NewTelegramTools(client, gate)
	svc.limiter = newTelegramSendLimiter(func() time.Time { return now })
	for i := range telegramSendBurst {
		args := json.RawMessage(`{"peer":"me","text":"m` + string(rune('a'+i)) + `"}`)
		if _, err := svc.Call(t.Context(), ports.TelegramToolSend, "thread:turn", args); err != nil {
			t.Fatalf("send %d: %v", i, err)
		}
	}
	short, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := svc.Call(short, ports.TelegramToolSend, "thread:turn", json.RawMessage(`{"peer":"me","text":"one more"}`)); err == nil {
		t.Fatal("a send past the bucket that cannot wait went out")
	}
	if len(client.sendCalls) != telegramSendBurst {
		t.Fatalf("a limited send reached Telegram: %d sends", len(client.sendCalls))
	}
	if last := gate.receipts[len(gate.receipts)-1]; last.Status != ports.TelegramWriteFailed || last.Code != ports.TelegramCodeRateLimited || len(last.MessageIDs) != 0 {
		t.Fatalf("the limited grant must be reported as failed with the rate code: %+v", last)
	}
	now = now.Add(telegramSendRefill)
	if _, err := svc.Call(t.Context(), ports.TelegramToolSend, "thread:turn", json.RawMessage(`{"peer":"me","text":"after the refill"}`)); err != nil {
		t.Fatalf("the bucket gives one write back after its refill time: %v", err)
	}
	// The Work attempts take their own gate from the same service, and they draw from the same bucket.
	work := svc.WithGate(&tgFakeGate{})
	short2, cancel2 := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel2()
	if _, err := work.Call(short2, ports.TelegramToolSend, "attempt", json.RawMessage(`{"peer":"me","text":"again"}`)); err == nil {
		t.Fatal("the Work path has a bucket of its own")
	}
}

// Two services over the same client, as the live loop and the Work path of one host build them, share one bucket (IMPL-084 phase 7 A12).
func TestServicesOfOneClientShareTheBucket(t *testing.T) {
	client := tgConnected()
	if NewTelegramTools(client, &tgFakeGate{}).limiter != NewTelegramTools(client, nil).limiter {
		t.Fatal("two services of one Telegram client have separate buckets")
	}
	if NewTelegramTools(tgConnected(), nil).limiter == NewTelegramTools(client, nil).limiter {
		t.Fatal("two clients share a bucket")
	}
}

// A recorded outcome is replayed even when the bucket is empty: a full bucket never hides a confirmation (IMPL-084 phase 7 A09).
func TestAReplayDoesNotWaitForTheBucket(t *testing.T) {
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	gate := &tgFakeGate{prior: &ports.TelegramWriteReceipt{Status: ports.TelegramWriteConfirmed, MessageIDs: []int{7}, PeerRef: "user:1"}}
	svc := NewTelegramTools(tgConnected(), gate)
	svc.limiter = newTelegramSendLimiter(func() time.Time { return now })
	if _, ok := svc.limiter.reserve(telegramSendBurst); !ok {
		t.Fatal("empty the bucket")
	}
	short, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	text, err := svc.Call(short, ports.TelegramToolSend, "k", tgSendArgs)
	if err != nil || !strings.Contains(text, `"status":"already_sent"`) {
		t.Fatalf("a recorded confirmation was not replayed on an empty bucket: %q %v", text, err)
	}
}

// A write the gate refuses, or one that only replays an outcome, does not use up the bucket.
func TestRefusedAndReplayedWritesGiveTheirTokensBack(t *testing.T) {
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	gate := &tgFakeGate{refuse: errors.New("not the owner's request")}
	svc := NewTelegramTools(tgConnected(), gate)
	svc.limiter = newTelegramSendLimiter(func() time.Time { return now })
	for i := range 3 * telegramSendBurst {
		args := json.RawMessage(`{"peer":"me","text":"x` + string(rune('a'+i)) + `"}`)
		if _, err := svc.Call(t.Context(), ports.TelegramToolSend, "k", args); err == nil || !strings.Contains(err.Error(), "owner's request") {
			t.Fatalf("refusal %d: %v", i, err)
		}
	}
	gate.refuse = nil
	gate.prior = &ports.TelegramWriteReceipt{Status: ports.TelegramWriteConfirmed, MessageIDs: []int{7}, PeerRef: "user:1"}
	for i := range 3 * telegramSendBurst {
		args := json.RawMessage(`{"peer":"me","text":"y` + string(rune('a'+i)) + `"}`)
		if _, err := svc.Call(t.Context(), ports.TelegramToolSend, "k", args); err != nil {
			t.Fatalf("replay %d: %v", i, err)
		}
	}
	if wait, ok := svc.limiter.reserve(telegramSendBurst); !ok {
		t.Fatalf("refused and replayed writes used up the bucket, wait %v", wait)
	}
}

// A forward the owner asked to sign: the forwarded messages go, a signed line follows them, and one call carries at most telegramForwardMax
// messages, so with its line it never costs more than the bucket (IMPL-084 phase 7 A12).
func TestForwardIsSignedAndBounded(t *testing.T) {
	client := tgConnected()
	svc := NewTelegramTools(client, &tgFakeGate{}).WithAgent("Сорока")
	ids := make([]int, telegramForwardMax+1)
	for i := range ids {
		ids[i] = i + 1
	}
	args, _ := json.Marshal(map[string]any{"from_peer": "me", "to_peer": "user:2", "message_ids": ids})
	if _, err := svc.Call(t.Context(), ports.TelegramToolForward, "k", args); !errors.Is(err, ports.ErrTelegramInvalidInput) {
		t.Fatalf("a forward of more than %d messages: %v", telegramForwardMax, err)
	}
	args, _ = json.Marshal(map[string]any{"from_peer": "me", "to_peer": "user:2", "message_ids": ids[:telegramForwardMax], "sign": true})
	if _, err := svc.Call(t.Context(), ports.TelegramToolForward, "k", args); err != nil {
		t.Fatalf("forward: %v", err)
	}
	if len(client.sendCalls) != 1 || !strings.HasSuffix(client.sendCalls[0].Text, "\n\n[Агент Breans · Сорока]") || client.sendCalls[0].Peer != "user:2" {
		t.Fatalf("a forward must carry the signed line of the agent: %+v", client.sendCalls)
	}
}

// A grant that comes back with its recorded outcome is never run again: no call to Telegram and no second report (IMPL-084 R1-A09).
func TestAGrantWithARecordedOutcomeIsReplayedNotRunAgain(t *testing.T) {
	for _, tc := range []struct {
		name    string
		prior   ports.TelegramWriteReceipt
		wantErr string
		want    string
	}{
		{name: "confirmed", prior: ports.TelegramWriteReceipt{Status: ports.TelegramWriteConfirmed, MessageIDs: []int{5}, PeerRef: "user:9"}, want: `"status":"already_sent"`},
		{name: "refused by Telegram", prior: ports.TelegramWriteReceipt{Status: ports.TelegramWriteFailed, Code: "forbidden"}, wantErr: "changed nothing"},
		{name: "unknown", prior: ports.TelegramWriteReceipt{Status: ports.TelegramWriteUnknown}, wantErr: "never run again"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := tgConnected()
			gate := &tgFakeGate{prior: &tc.prior}
			svc := NewTelegramTools(client, gate)
			for tool, args := range map[string]string{
				ports.TelegramToolEdit:     `{"peer":"me","message_id":3,"text":"new"}`,
				ports.TelegramToolReact:    `{"peer":"me","message_id":3,"emoji":"👍"}`,
				ports.TelegramToolDelete:   `{"peer":"me","message_ids":[3]}`,
				ports.TelegramToolMarkRead: `{"peer":"me","max_id":3}`,
				ports.TelegramToolSend:     `{"peer":"me","text":"hi"}`,
			} {
				text, err := svc.Call(t.Context(), tool, "thread:turn", json.RawMessage(args))
				switch {
				case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
					t.Fatalf("%s: want an error with %q, got %q %v", tool, tc.wantErr, text, err)
				case tc.wantErr == "" && (err != nil || !strings.Contains(text, tc.want) || !strings.Contains(text, `"message_ids":[5]`)):
					t.Fatalf("%s: %q %v", tool, text, err)
				}
			}
			if len(client.editCalls)+len(client.reactCalls)+len(client.deleteCalls)+len(client.markCalls)+len(client.sendCalls) != 0 {
				t.Fatalf("a replayed grant changed the chat again: %+v", client)
			}
			if len(gate.receipts) != 0 {
				t.Fatalf("a replayed grant was reported again: %+v", gate.receipts)
			}
		})
	}
}

// Marking a chat read changes what the owner sees, so it asks the gate like every write, and a service without a gate neither offers nor serves it
// (IMPL-084 R1-A10).
func TestMarkReadIsAGatedWrite(t *testing.T) {
	client, gate := tgConnected(), &tgFakeGate{}
	if _, err := NewTelegramTools(client, gate).Call(t.Context(), ports.TelegramToolMarkRead, "thread:turn", json.RawMessage(`{"peer":"me","max_id":9}`)); err != nil {
		t.Fatal(err)
	}
	if len(gate.calls) != 1 || gate.calls[0].Tool != ports.TelegramToolMarkRead || len(client.markCalls) != 1 || client.markCalls[0] != 9 ||
		len(gate.receipts) != 1 || gate.receipts[0].Status != ports.TelegramWriteConfirmed {
		t.Fatalf("grant %+v, marks %v, receipts %+v", gate.calls, client.markCalls, gate.receipts)
	}
	readOnly := NewTelegramTools(tgConnected(), nil)
	for _, name := range readOnly.OfferedTools() {
		if name == ports.TelegramToolMarkRead {
			t.Fatal("a service without a gate offers the read mark")
		}
	}
	if _, err := readOnly.Call(t.Context(), ports.TelegramToolMarkRead, "k", json.RawMessage(`{"peer":"me","max_id":9}`)); err == nil || err.Error() != telegramWritesOffText {
		t.Fatalf("a read mark without a gate: %v", err)
	}
	if len(readOnly.client.(*tgFakeClient).markCalls) != 0 {
		t.Fatal("a read mark reached Telegram without a gate")
	}
}

// A dialog list that names no kind is the personal chats; groups and channels come only when the call names them (D-191 item 5, IMPL-084 R1-A13).
func TestDialogsDefaultToPersonalChats(t *testing.T) {
	client := tgConnected()
	svc := NewTelegramTools(client, nil)
	if _, err := svc.Call(t.Context(), ports.TelegramToolDialogs, "k", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Call(t.Context(), ports.TelegramToolDialogs, "k", json.RawMessage(`{"kinds":["group","channel"]}`)); err != nil {
		t.Fatal(err)
	}
	// Each first page reads the main list and the archive, where a new person's chat lands when the account archives new chats.
	q := client.dialogQueries
	if len(q) != 4 ||
		len(q[0].Kinds) != 1 || q[0].Kinds[0] != ports.TelegramPeerUser || q[0].Archived || !q[1].Archived || q[1].Kinds[0] != ports.TelegramPeerUser ||
		len(q[2].Kinds) != 2 || q[2].Kinds[0] != ports.TelegramPeerGroup || q[2].Archived || !q[3].Archived {
		t.Fatalf("queries: %+v", q)
	}
}

// A Work attempt's reads ask the work core again before each read (IMPL-084 phase 7 A13): a refusal of the check is the answer and nothing is read.
func TestReadsRunTheReadCheckFirst(t *testing.T) {
	client := tgConnected()
	allowed := true
	svc := NewTelegramTools(client, &tgFakeGate{}).WithReadCheck(func(context.Context) error {
		if allowed {
			return nil
		}
		return &ports.TelegramWriteRefused{Code: "telegram_audience_changed", Message: "no longer"}
	})
	if _, err := svc.Call(t.Context(), ports.TelegramToolDialogs, "attempt", json.RawMessage(`{}`)); err != nil {
		t.Fatalf("an admitted read: %v", err)
	}
	allowed = false
	_, err := svc.Call(t.Context(), ports.TelegramToolDialogs, "attempt", json.RawMessage(`{}`))
	if refused, ok := errors.AsType[*ports.TelegramWriteRefused](err); !ok || refused.Code != "telegram_audience_changed" {
		t.Fatalf("a read after the audience changed: %v", err)
	}
	// The status names the account, so it is a read too (IMPL-084 phase 7 R3-05).
	_, err = svc.Call(t.Context(), ports.TelegramToolStatus, "attempt", json.RawMessage(`{}`))
	if refused, ok := errors.AsType[*ports.TelegramWriteRefused](err); !ok || refused.Code != "telegram_audience_changed" {
		t.Fatalf("the status after the audience changed: %v", err)
	}
}

// A fresh grant that finds the bucket short and cannot wait sends nothing and is reported as failed with the rate code (IMPL-084 phase 7 A12).
func TestAGrantThatCannotWaitForTheBucketSendsNothing(t *testing.T) {
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	client, gate := tgConnected(), &tgFakeGate{}
	svc := NewTelegramTools(client, gate)
	svc.limiter = newTelegramSendLimiter(func() time.Time { return now })
	gate.onAuthorize = func() { svc.limiter.reserve(telegramSendBurst) }
	short, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := svc.Call(short, ports.TelegramToolSend, "k", tgSendArgs); err == nil {
		t.Fatal("a write that could not wait for the bucket went out")
	}
	if len(client.sendCalls) != 0 || len(gate.receipts) != 1 || gate.receipts[0].Status != ports.TelegramWriteFailed || gate.receipts[0].Code != ports.TelegramCodeRateLimited {
		t.Fatalf("sends %d, receipts %+v", len(client.sendCalls), gate.receipts)
	}
}

// A write that finds the bucket short waits for it before it asks for its grant, so the grant it runs on was given after the wait and reflects the
// authority in force when it is sent, for the live loop as for the Work (IMPL-084 phase 7 R3-03, R5-01).
func TestAWriteAsksForItsGrantOnlyAfterItWaited(t *testing.T) {
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	client, gate := tgConnected(), &tgFakeGate{}
	svc := NewTelegramTools(client, gate)
	svc.limiter = newTelegramSendLimiter(func() time.Time { return now })
	waited := time.Duration(0)
	svc.limiter.wait = func(_ context.Context, d time.Duration) bool {
		waited += d
		now = now.Add(d)
		return true
	}
	if _, ok := svc.limiter.reserve(telegramSendBurst); !ok {
		t.Fatal("empty the bucket")
	}
	grantedAfter := time.Duration(-1)
	gate.onAuthorize = func() { grantedAfter = waited }
	if _, err := svc.Call(t.Context(), ports.TelegramToolSend, "k", tgSendArgs); err != nil {
		t.Fatalf("a write that waited for the bucket did not go out: %v", err)
	}
	if waited == 0 || grantedAfter != waited || len(client.sendCalls) != 1 {
		t.Fatalf("waited %v, granted after %v, sends %d", waited, grantedAfter, len(client.sendCalls))
	}
}

// A forward Telegram accepted without naming every message still carries the signed line and keeps the ids it named; its outcome is unknown, not
// failed, and it is never forwarded again (IMPL-084 phase 7 R4-03).
func TestAnAcceptedForwardWithoutEveryIDIsStillSigned(t *testing.T) {
	client, gate := tgConnected(), &tgFakeGate{}
	client.forwardErr = ports.ErrTelegramNoReceipt
	client.forwardPartial = true
	args := json.RawMessage(`{"from_peer":"chat:1","message_ids":[5,6],"to_peer":"user:2","sign":true}`)
	if _, err := NewTelegramTools(client, gate).Call(t.Context(), ports.TelegramToolForward, "k", args); err == nil {
		t.Fatal("a forward without every id answered sent")
	}
	if len(client.forwardCalls) != 1 || len(client.sendCalls) != 1 || len(gate.receipts) != 1 || gate.receipts[0].Status != ports.TelegramWriteUnknown || len(gate.receipts[0].MessageIDs) != 2 {
		t.Fatalf("forwards %d, sends %+v, receipts %+v", len(client.forwardCalls), client.sendCalls, gate.receipts)
	}
}

// A forward Telegram refuses leaves the chat unchanged: the signed line follows only an accepted forward (IMPL-084 phase 7 R3-06).
func TestARefusedForwardSendsNoSignedLine(t *testing.T) {
	client, gate := tgConnected(), &tgFakeGate{}
	client.forwardErr = ports.ErrTelegramForbidden
	args := json.RawMessage(`{"from_peer":"chat:1","message_ids":[5],"to_peer":"user:2"}`)
	if _, err := NewTelegramTools(client, gate).Call(t.Context(), ports.TelegramToolForward, "k", args); err == nil {
		t.Fatal("a refused forward answered success")
	}
	if len(client.sendCalls) != 0 || len(gate.receipts) != 1 || gate.receipts[0].Status != ports.TelegramWriteFailed || len(gate.receipts[0].MessageIDs) != 0 {
		t.Fatalf("sends %+v, receipts %+v", client.sendCalls, gate.receipts)
	}
}
