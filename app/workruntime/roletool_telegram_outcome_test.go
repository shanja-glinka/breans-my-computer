package workruntime

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// outcomeStore is the store of a Work for the receipts of Telegram writes: the gate and the journal of the rig, and the commands of the
// domain applied to the state of the Work.
type outcomeStore struct {
	*telegramGateStore
	*memTools
}

type outcomeRig struct {
	telegramGateRig
	store *outcomeStore
}

// newOutcomeRig is the rig of a Telegram write with a representative and an open attempt on the root task of the owner's assignment.
func newOutcomeRig(t *testing.T) outcomeRig {
	t.Helper()
	rig := newTelegramGateRig(t)
	rig.store.state.Work.RepresentativeID = "agent"
	store := &outcomeStore{telegramGateStore: rig.store, memTools: rig.tools}
	rig.uc.store = store
	return outcomeRig{telegramGateRig: rig, store: store}
}

// state reads the Work as it is now.
func (r outcomeRig) state(t *testing.T) work.State {
	t.Helper()
	st, err := r.store.Load(t.Context(), "work")
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// authorize grants one write of the open attempt and returns its grant id.
func (r outcomeRig) authorize(t *testing.T, action string) string {
	t.Helper()
	grant, err := r.uc.TelegramAuthorize(t.Context(), telegramGateBinding(), telegramSend(action))
	if err != nil {
		t.Fatal(err)
	}
	return grant.GrantID
}

// report reports the receipt of a grant of the open attempt, to the peer @andrea.
func (r outcomeRig) report(t *testing.T, grantID, status string, ids ...int) error {
	t.Helper()
	return r.uc.TelegramReport(t.Context(), telegramGateBinding(), TelegramReportCall{GrantID: grantID, Status: status, MessageIDs: ids, Peer: "@andrea"})
}

// answer is the owner's answer to the question of a grant. The error is the domain's refusal, if it makes one.
func (r outcomeRig) answer(t *testing.T, grant, text string) error {
	t.Helper()
	ref := "answer-" + text
	_, _, err := r.store.Apply(t.Context(), "work", ref, "", func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.Answer(work.AnswerInput{
			CommandRef: ref, Origin: threadcore.OriginHuman, QuestionID: telegramQuestionID(grant),
			AnswerMessageID: "answer-msg", AuthorID: "owner", Text: text,
		})
	})
	return err
}

// sweep runs the Telegram sweep of the Work, which settles the grants whose receipt is late.
func (r outcomeRig) sweep(t *testing.T) {
	t.Helper()
	tick := &Tick{store: r.store, clock: r.clock}
	if err := tick.SweepTelegram(t.Context(), "work"); err != nil {
		t.Fatal(err)
	}
}

// lines lists the progress lines of the Work thread that the representative wrote for the owner.
func lines(st work.State) []work.PeerMessage {
	var out []work.PeerMessage
	for _, m := range st.PeerMessages {
		if m.From == "agent" && m.To == "owner" && m.Kind == work.PeerNote {
			out = append(out, m)
		}
	}
	return out
}

// outcomeCalls counts the journal rows with the outcome.
func (r outcomeRig) outcomeCalls(t *testing.T, outcome string) int {
	t.Helper()
	calls, err := r.tools.ToolCalls(t.Context(), "work")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, c := range calls {
		if c.Outcome == outcome {
			n++
		}
	}
	return n
}

func TestTelegramConfirmedReceiptLinesTheWorkOnce(t *testing.T) {
	rig := newOutcomeRig(t)
	grant := rig.authorize(t, "k-1")
	if err := rig.report(t, grant, TelegramStatusConfirmed, 7); err != nil {
		t.Fatal(err)
	}
	if err := rig.report(t, grant, TelegramStatusConfirmed, 7); err != nil {
		t.Fatal(err)
	}
	rig.clock.now = rig.clock.now.Add(time.Hour)
	rig.sweep(t)
	st := rig.state(t)
	got := lines(st)
	if len(got) != 1 {
		t.Fatalf("want one line of the receipt, got %d: %+v", len(got), got)
	}
	if got[0].ID != telegramNoteID(grant, TelegramStatusConfirmed) || got[0].ItemID != "assignment" {
		t.Fatalf("line of the receipt %+v", got[0])
	}
	if want := "Telegram: sent to @andrea (message 7)."; got[0].Text != want {
		t.Fatalf("line %q, want %q", got[0].Text, want)
	}
	wantParams := []work.ServiceParam{{Key: "peer", Value: "@andrea"}, {Key: "message_id", Value: "7"}}
	if got[0].ServiceAction != "telegram_sent" || !slices.Equal(got[0].ServiceParams, wantParams) {
		t.Fatalf("service code %q %+v, want telegram_sent %+v", got[0].ServiceAction, got[0].ServiceParams, wantParams)
	}
	if len(st.Questions) != 0 {
		t.Fatalf("a confirmed write asks nobody, got %d questions", len(st.Questions))
	}
}

func TestTelegramFailedReceiptLinesTheWork(t *testing.T) {
	rig := newOutcomeRig(t)
	grant := rig.authorize(t, "k-1")
	if err := rig.report(t, grant, TelegramStatusFailed); err != nil {
		t.Fatal(err)
	}
	if err := rig.report(t, grant, TelegramStatusFailed); err != nil {
		t.Fatal(err)
	}
	got := lines(rig.state(t))
	if len(got) != 1 || got[0].Text != "Telegram: failed to send to @andrea." {
		t.Fatalf("lines %+v", got)
	}
}

func TestTelegramFailedReceiptNamesTheSafeCode(t *testing.T) {
	rig := newOutcomeRig(t)
	grant := rig.authorize(t, "k-1")
	err := rig.uc.TelegramReport(t.Context(), telegramGateBinding(), TelegramReportCall{GrantID: grant, Status: TelegramStatusFailed, Peer: "@andrea", Code: "flood_wait"})
	if err != nil {
		t.Fatal(err)
	}
	got := lines(rig.state(t))
	if len(got) != 1 || got[0].Text != "Telegram: failed to send to @andrea (flood_wait)." {
		t.Fatalf("lines %+v", got)
	}
	wantParams := []work.ServiceParam{{Key: "peer", Value: "@andrea"}, {Key: "code", Value: "flood_wait"}}
	if got[0].ServiceAction != "telegram_failed" || !slices.Equal(got[0].ServiceParams, wantParams) {
		t.Fatalf("service code %q %+v, want telegram_failed %+v", got[0].ServiceAction, got[0].ServiceParams, wantParams)
	}
}

func TestTelegramUnknownReceiptAsksTheOwnerOnceAndWaitsForARunningTask(t *testing.T) {
	rig := newOutcomeRig(t)
	grant := rig.authorize(t, "k-1")
	// The attempt still runs: the question waits, and the next report or sweep asks.
	if err := rig.report(t, grant, TelegramStatusUnknown); err != nil {
		t.Fatal(err)
	}
	if st := rig.state(t); len(st.Questions) != 0 {
		t.Fatalf("a running task takes no question yet, got %d", len(st.Questions))
	}
	st := rig.state(t)
	st.Items[0].State = work.ItemSubmitted
	rig.store.state = st
	if err := rig.report(t, grant, TelegramStatusUnknown); err != nil {
		t.Fatal(err)
	}
	if err := rig.report(t, grant, TelegramStatusUnknown); err != nil {
		t.Fatal(err)
	}
	rig.sweep(t)
	st = rig.state(t)
	if len(st.Questions) != 1 {
		t.Fatalf("want one question, got %d", len(st.Questions))
	}
	q := st.Questions[0]
	if q.ID != telegramQuestionID(grant) || q.ItemID != "assignment" || q.AskedBy != "agent" || q.AddressedTo != "" {
		t.Fatalf("question %+v", q)
	}
	if len(q.Options) != 2 || q.Options[0].Value != "sent" || q.Options[1].Value != "not_sent" {
		t.Fatalf("options %+v", q.Options)
	}
	if !q.Choice || q.ServiceAction != "telegram_ask" {
		t.Fatalf("the question is not a choice with the code telegram_ask: %+v", q)
	}
	if got := st.Items[0]; got.State != work.ItemWaiting || got.WaitReason != work.WaitQuestion {
		t.Fatalf("the root task should wait for the answer, got %s/%s", got.State, got.WaitReason)
	}
	if len(lines(st)) != 0 {
		t.Fatalf("an unknown write writes no line, got %+v", lines(st))
	}
}

func TestTelegramUnknownOnAClosedTaskSettlesAsClosedAndAsksNobody(t *testing.T) {
	closed := map[string]func(it *work.Item){
		"done":    func(it *work.Item) { it.State = work.ItemDone },
		"stopped": func(it *work.Item) { it.State = work.ItemStopped },
		"failed":  func(it *work.Item) { it.State = work.ItemFailed },
	}
	for name, set := range closed {
		t.Run(name, func(t *testing.T) {
			rig := newOutcomeRig(t)
			grant := rig.authorize(t, "k-1")
			st := rig.state(t)
			set(&st.Items[0])
			rig.store.state = st
			if err := rig.report(t, grant, TelegramStatusUnknown); err != nil {
				t.Fatal(err)
			}
			rig.clock.now = rig.clock.now.Add(telegramHoldWindow)
			rig.sweep(t)
			rig.sweep(t)
			if n := rig.outcomeCalls(t, telegramOutcomeUnknownClosed); n != 1 {
				t.Fatalf("want the grant settled as closed once, got %d", n)
			}
			st = rig.state(t)
			if len(st.Questions) != 0 {
				t.Fatalf("a closed task takes no question, got %d", len(st.Questions))
			}
			closedLines := lines(st)
			if len(closedLines) != 1 || closedLines[0].ServiceAction != "telegram_closed" || closedLines[0].ID != telegramNoteID(grant, "closed") {
				t.Fatalf("a grant settled as closed tells the owner once with telegram_closed: %+v", closedLines)
			}
		})
	}
}

func TestTelegramGrantWithoutReceiptIsAskedAfterTheHoldWindowOnce(t *testing.T) {
	rig := newOutcomeRig(t)
	grant := rig.authorize(t, "k-1")
	st := rig.state(t)
	st.Items[0].State = work.ItemSubmitted
	rig.store.state = st
	rig.clock.now = rig.clock.now.Add(telegramHoldWindow - time.Second)
	rig.sweep(t)
	if n := rig.outcomeCalls(t, telegramOutcomeUnknown); n != 0 || len(rig.state(t).Questions) != 0 {
		t.Fatalf("inside the window nothing settles: unknown rows %d", n)
	}
	rig.clock.now = rig.clock.now.Add(time.Second)
	rig.sweep(t)
	rig.sweep(t)
	if n := rig.outcomeCalls(t, telegramOutcomeUnknown); n != 1 {
		t.Fatalf("want one unknown row, got %d", n)
	}
	st = rig.state(t)
	if len(st.Questions) != 1 || st.Questions[0].ID != telegramQuestionID(grant) {
		t.Fatalf("want one question of the grant, got %+v", st.Questions)
	}
	// The hold is over: the next write is granted once the attempt runs again.
	st = rig.state(t)
	st.Items[0].State, st.Items[0].WaitReason = work.ItemRunning, ""
	rig.store.state = st
	rig.authorize(t, "k-2")
}

func TestTelegramOwnerAnswerSettlesTheGrantWithoutSendingAgain(t *testing.T) {
	rig := newOutcomeRig(t)
	grant := rig.authorize(t, "k-1")
	st := rig.state(t)
	st.Items[0].State = work.ItemSubmitted
	rig.store.state = st
	rig.clock.now = rig.clock.now.Add(telegramHoldWindow)
	rig.sweep(t)
	if err := rig.answer(t, grant, "not_sent"); err != nil {
		t.Fatal(err)
	}
	if got := rig.state(t).Items[0]; got.State != work.ItemReady {
		t.Fatalf("the answer makes the root task ready, got %s", got.State)
	}
	rig.sweep(t)
	if n := rig.outcomeCalls(t, telegramOutcomeNotSent); n != 1 {
		t.Fatalf("want the grant settled as not sent once, got %d", n)
	}
	// Nothing is sent again: no new grant and no new settlement for the settled grant.
	rig.sweep(t)
	if n := rig.outcomeCalls(t, telegramOutcomeAuthorized); n != 1 {
		t.Fatalf("a settled grant must not be granted again, got %d grants", n)
	}
	if n := rig.outcomeCalls(t, telegramOutcomeNotSent); n != 1 {
		t.Fatalf("the settlement is recorded once, got %d", n)
	}
}

func TestTelegramFreeTextAnswerSettlesNothing(t *testing.T) {
	rig := newOutcomeRig(t)
	grant := rig.authorize(t, "k-1")
	st := rig.state(t)
	st.Items[0].State = work.ItemSubmitted
	rig.store.state = st
	rig.clock.now = rig.clock.now.Add(telegramHoldWindow)
	rig.sweep(t)
	// The question is a choice: the domain refuses the text, and no option id settles the grant.
	if err := rig.answer(t, grant, "maybe"); !errors.Is(err, work.ErrInvalid) {
		t.Fatalf("a free-text answer to the choice was not refused: %v", err)
	}
	rig.sweep(t)
	rig.sweep(t)
	if n := rig.outcomeCalls(t, telegramOutcomeNotSent) + rig.outcomeCalls(t, telegramOutcomeConfirmedByOwner); n != 0 {
		t.Fatalf("a free-text answer settled the grant %d times", n)
	}
	if n := rig.outcomeCalls(t, telegramOutcomeAuthorized); n != 1 {
		t.Fatalf("a free-text answer must not grant the write again, got %d grants", n)
	}
}

func TestTelegramSweepLeavesAReceivedGrantAlone(t *testing.T) {
	rig := newOutcomeRig(t)
	grant := rig.authorize(t, "k-1")
	if err := rig.report(t, grant, TelegramStatusConfirmed, 3); err != nil {
		t.Fatal(err)
	}
	rig.clock.now = rig.clock.now.Add(time.Hour)
	rig.sweep(t)
	if n := rig.outcomeCalls(t, telegramOutcomeUnknown); n != 0 || len(rig.state(t).Questions) != 0 {
		t.Fatalf("a confirmed grant is not unknown and asks nothing: %d unknown rows", n)
	}
}

func TestTelegramNoteLineNamesTheReceiptWithoutItsText(t *testing.T) {
	cases := []struct {
		status, peer, code string
		ids                []int
		want               string
	}{
		{TelegramStatusConfirmed, "", "", nil, "Telegram: sent."},
		{TelegramStatusConfirmed, "Andrea\nRossini", "", []int{5}, "Telegram: sent to Andrea Rossini (message 5)."},
		{TelegramStatusConfirmed, "@andrea", "", []int{7, 8}, "Telegram: sent to @andrea (messages 7, 8)."},
		{TelegramStatusConfirmed, "@andrea", "flood_wait", []int{9}, "Telegram: sent to @andrea (message 9)."},
		{TelegramStatusFailed, "@andrea", "", nil, "Telegram: failed to send to @andrea."},
		{TelegramStatusFailed, "@andrea", "flood_wait", nil, "Telegram: failed to send to @andrea (flood_wait)."},
		{TelegramStatusFailed, "", "peer_invalid", nil, "Telegram: failed to send (peer_invalid)."},
		{TelegramStatusFailed, "@andrea", "Flood Wait: <text>", nil, "Telegram: failed to send to @andrea."},
	}
	for _, c := range cases {
		if got := telegramNoteLine(c.status, c.peer, c.code, c.ids); got != c.want {
			t.Errorf("telegramNoteLine(%q, %q, %q, %v) = %q, want %q", c.status, c.peer, c.code, c.ids, got, c.want)
		}
	}
}

// TestTelegramAuthorizeKeepsThePeerOfTheGrantInTheJournal: the grant is journaled with the recipient it was authorized with, from the moment it is
// recorded, so a sweep later can name the recipient without the receipt.
func TestTelegramAuthorizeKeepsThePeerOfTheGrantInTheJournal(t *testing.T) {
	rig := newOutcomeRig(t)
	grant := rig.authorize(t, "k-journal")
	calls, err := rig.tools.ToolCalls(t.Context(), "work")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, c := range calls {
		if c.Digest == grant && c.Outcome == telegramOutcomeAuthorized {
			found = c.Peer == "@andrea"
		}
	}
	if !found {
		t.Fatalf("the grant is not journaled with its peer: %+v", calls)
	}
}

// TestTelegramUnknownReceiptAsksTheOwnerAboutTheRecipientOfTheGrant: the receipt names no peer, yet the question names the recipient the grant
// kept in the journal.
func TestTelegramUnknownReceiptAsksTheOwnerAboutTheRecipientOfTheGrant(t *testing.T) {
	rig := newOutcomeRig(t)
	grant := rig.authorize(t, "k-peer")
	st := rig.state(t)
	st.Items[0].State = work.ItemSubmitted
	rig.store.state = st
	if err := rig.uc.TelegramReport(t.Context(), telegramGateBinding(), TelegramReportCall{GrantID: grant, Status: TelegramStatusUnknown}); err != nil {
		t.Fatal(err)
	}
	st = rig.state(t)
	if len(st.Questions) != 1 || st.Questions[0].Text != "Did the Telegram message to @andrea go out?" {
		t.Fatalf("want the question about the recipient of the grant, got %+v", st.Questions)
	}
}

// TestTelegramGrantRecordedBeforeThePeerColumnIsAskedWithoutIt: a grant whose row was written before the peer column has no peer, and the owner
// is asked with the peer-less question.
func TestTelegramGrantRecordedBeforeThePeerColumnIsAskedWithoutIt(t *testing.T) {
	rig := newOutcomeRig(t)
	b := telegramGateBinding()
	if err := rig.tools.RecordToolCall(t.Context(), "work", b.Ref.ExecutionRequestID, "agent", "telegram_send", "old-grant", telegramOutcomeAuthorized, 1); err != nil {
		t.Fatal(err)
	}
	st := rig.state(t)
	st.Items[0].State = work.ItemSubmitted
	rig.store.state = st
	if err := rig.uc.TelegramReport(t.Context(), b, TelegramReportCall{GrantID: "old-grant", Status: TelegramStatusUnknown}); err != nil {
		t.Fatal(err)
	}
	st = rig.state(t)
	if len(st.Questions) != 1 || st.Questions[0].Text != "Did the Telegram message go out?" {
		t.Fatalf("want the peer-less question, got %+v", st.Questions)
	}
}
