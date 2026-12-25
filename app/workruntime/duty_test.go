package workruntime

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestDutyEventGoesToTheDutySlotOnce checks N7 and A24/A25: the event becomes one item for the participant that holds
// the duty role, authored by the reserved system author, and the same event sent again, also by a new process, creates
// no second item.
func TestDutyEventGoesToTheDutySlotOnce(t *testing.T) {
	r := newRig()
	r.registerRoles(t)
	duty := NewDuty(r.st)
	ctx := context.Background()
	req := DutyRequest{WorkID: testWorkID, EventID: "alert-17", Text: "disk is 95% full on host-3"}

	first, err := duty.Execute(ctx, req)
	if err != nil || !first.Receipt.Applied {
		t.Fatalf("duty: applied=%v err=%v", first.Receipt.Applied, err)
	}
	st := r.st.states[testWorkID]
	if len(st.Items) != 1 || len(st.Messages) != 1 {
		t.Fatalf("items %d messages %d, want one each", len(st.Items), len(st.Messages))
	}
	it := st.Items[0]
	if it.AssigneeID != "lead" || it.Role != "coordinator" || it.AuthorID != DutyAuthorID || it.Goal != req.Text || it.State != work.ItemReady {
		t.Fatalf("item = %+v", it)
	}
	if st.Messages[0].AuthorID != DutyAuthorID || st.Messages[0].AddressedTo != "lead" {
		t.Fatalf("message = %+v", st.Messages[0])
	}

	again, err := NewDuty(r.st).Execute(ctx, req)
	if err != nil || !again.Receipt.Replayed {
		t.Fatalf("repeat: replayed=%v err=%v", again.Receipt.Replayed, err)
	}
	if got := r.st.states[testWorkID]; len(got.Items) != 1 || len(got.Messages) != 1 {
		t.Fatalf("the repeat created a second item: %d items", len(got.Items))
	}

	if _, err := duty.Execute(ctx, DutyRequest{WorkID: testWorkID, EventID: "alert-18", Text: "another"}); err != nil {
		t.Fatal(err)
	}
	if got := r.st.states[testWorkID]; len(got.Items) != 2 {
		t.Fatalf("a new event made %d items, want 2", len(got.Items))
	}

	_, err = duty.Execute(ctx, DutyRequest{WorkID: testWorkID, EventID: "alert-17", Text: "a different text"})
	if !errors.Is(err, workstate.ErrFingerprintMismatch) {
		t.Fatalf("the same event with another text: %v, want a fingerprint mismatch", err)
	}
}

// TestDutyWithoutASlotIsRefused checks the clear refusal for a work in which no role is marked for duty, and the
// refusal of bad events, before anything is written.
func TestDutyWithoutASlotIsRefused(t *testing.T) {
	r := newRig()
	r.register(t)
	duty := NewDuty(r.st)
	applies := r.st.applies
	_, err := duty.Execute(context.Background(), DutyRequest{WorkID: testWorkID, EventID: "e1", Text: "x"})
	if !errors.Is(err, ErrNoDuty) || !errors.Is(err, work.ErrInvalid) || r.st.applies != applies {
		t.Fatalf("a work without a duty slot: %v (applies %d, was %d)", err, r.st.applies, applies)
	}

	r = newRig()
	r.registerRoles(t)
	duty = NewDuty(r.st)
	applies = r.st.applies
	for name, req := range map[string]DutyRequest{
		"no event id":   {WorkID: testWorkID, Text: "x"},
		"long event id": {WorkID: testWorkID, EventID: strings.Repeat("e", 200), Text: "x"},
		"no text":       {WorkID: testWorkID, EventID: "e2"},
		"unknown work":  {WorkID: "nowhere", EventID: "e2", Text: "x"},
	} {
		if _, err := duty.Execute(context.Background(), req); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if r.st.applies != applies {
		t.Fatalf("a refused event reached the store: %d applies, want %d", r.st.applies, applies)
	}
}

// TestReservedAuthorIsRefused checks that the author of duty events is not an owner, a representative, a participant
// or the actor of an ordinary command.
func TestReservedAuthorIsRefused(t *testing.T) {
	r := newRig()
	ctx := context.Background()
	for name, mutate := range map[string]func(*work.Work){
		"owner":          func(w *work.Work) { w.OwnerID = DutyAuthorID },
		"representative": func(w *work.Work) { w.RepresentativeID = DutyAuthorID },
		"participant": func(w *work.Work) {
			w.Participants = append(w.Participants, work.Participant{ID: DutyAuthorID, AgentID: "a"})
		},
	} {
		w := testWork()
		mutate(&w)
		_, err := r.reg.Execute(ctx, RegisterWorkRequest{CommandID: "register-" + name, Origin: threadcore.OriginSystem, Work: w})
		if !errors.Is(err, ErrReservedID) {
			t.Errorf("%s: %v, want the reserved id refusal", name, err)
		}
	}
	r.register(t)
	r.accept(t, "accept-1", "msg-1")
	_, err := r.command(t, "c-1", DutyAuthorID, threadcore.OriginHuman, acceptInput("msg-2"))
	if !errors.Is(err, ErrReservedID) {
		t.Fatalf("a command from the reserved author: %v", err)
	}
}
