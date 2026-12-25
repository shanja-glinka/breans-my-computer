package workapi

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestIDsAndReasonsOfTheRequestAreBoundedBeforeAnyUseCase checks that an id longer than workv1.MaxIDBytes, an
// id with a control character and a reason longer than workv1.MaxReasonBytes are refused before any use case
// runs, and that the bound itself is accepted.
func TestIDsAndReasonsOfTheRequestAreBoundedBeforeAnyUseCase(t *testing.T) {
	cmds := &fakeCommands{res: workruntime.CommandResult{Receipt: workstate.Receipt{WorkID: "w1", CommandID: "c1", Applied: true}}}
	reg := &fakeRegistrar{}
	client := NewClient(startServer(t, Deps{Commands: cmds, Registrar: reg, States: &fakeStates{}, Catalog: &fakeCatalog{}}), 5*time.Second)
	ctx := context.Background()

	long := strings.Repeat("a", workv1.MaxIDBytes+1)
	edge := strings.Repeat("a", workv1.MaxIDBytes)
	assign := func(payload string) json.RawMessage { return json.RawMessage(payload) }
	refused := []workv1.Request{
		{Op: "assign", WorkID: long, CommandID: "c1", Actor: "owner", Payload: assign(`{"item_id":"i1","assignee_id":"alice"}`)},
		{Op: "assign", WorkID: "w1", CommandID: long, Actor: "owner", Payload: assign(`{"item_id":"i1","assignee_id":"alice"}`)},
		{Op: "assign", WorkID: "w1", CommandID: "c1", Actor: long, Payload: assign(`{"item_id":"i1","assignee_id":"alice"}`)},
		{Op: "assign", WorkID: "w1", CommandID: "c1", Actor: "own\x01er", Payload: assign(`{"item_id":"i1","assignee_id":"alice"}`)},
		{Op: "assign", WorkID: "w1", CommandID: "c1", Actor: "owner", Payload: assign(`{"item_id":"` + long + `","assignee_id":"alice"}`)},
		{Op: "assign", WorkID: "w1", CommandID: "c1", Actor: "owner", Payload: assign(`{"item_id":"i1","assignee_id":"` + long + `"}`)},
		{Op: "delegate", WorkID: "w1", CommandID: "c1", Actor: "owner", Payload: assign(`{"execution_request_id":"e1","child_item_id":"` + long + `","target_id":"alice","goal":"g"}`)},
		{Op: "stop", WorkID: "w1", CommandID: "c1", Actor: "owner", Payload: assign(`{"item_id":"i1","reason":"` + strings.Repeat("r", workv1.MaxReasonBytes+1) + `"}`)},
		{Op: "reconcile", WorkID: "w1", CommandID: "c1", Actor: "owner", Payload: assign(`{"item_id":"i1","execution_request_id":"e1","finding":"done","reason":"a\u0000b"}`)},
	}
	for i, req := range refused {
		resp, err := client.Do(ctx, req)
		if err != nil || resp.Error == nil || resp.Error.Code != workv1.CodeInvalidRequest {
			t.Errorf("refused request %d: %+v, %v; want invalid_request", i, resp, err)
		}
	}
	if n := cmds.count(); n != 0 {
		t.Fatalf("refused requests reached the command use case %d times", n)
	}

	accepted := []workv1.Request{
		{Op: "assign", WorkID: "w1", CommandID: "c1", Actor: "owner", Payload: assign(`{"item_id":"` + edge + `","assignee_id":"` + edge + `"}`)},
		{Op: "stop", WorkID: "w1", CommandID: "c1", Actor: "owner", Payload: assign(`{"item_id":"i1","reason":"` + strings.Repeat("r", workv1.MaxReasonBytes) + `"}`)},
	}
	for i, req := range accepted {
		resp, err := client.Do(ctx, req)
		if err != nil || resp.Error != nil {
			t.Errorf("accepted request %d: %+v, %v", i, resp, err)
		}
	}
	if n := cmds.count(); n != len(accepted) {
		t.Fatalf("accepted requests reached the command use case %d times, want %d", n, len(accepted))
	}

	long2 := strings.Repeat("p", workv1.MaxIDBytes+1)
	badConfig := workv1.WorkConfig{ID: "w2", OwnerID: "owner", Participants: []workv1.Participant{{ID: long2}}, Limits: workv1.Limits{MaxParallelPerParticipant: 1, MaxAttempts: 1}}
	raw, err := json.Marshal(badConfig)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(ctx, workv1.Request{Op: workv1.OpRegisterWork, WorkID: "w2", CommandID: "r1", Payload: raw})
	if err != nil || resp.Error == nil || resp.Error.Code != workv1.CodeInvalidRequest {
		t.Fatalf("register with a long participant id: %+v, %v", resp, err)
	}
	if n := len(reg.registered()); n != 0 {
		t.Fatalf("a refused registration reached the registrar %d times", n)
	}
	goodConfig := workv1.WorkConfig{ID: "w2", OwnerID: "owner", Participants: []workv1.Participant{{ID: edge, AgentID: edge}}, Limits: workv1.Limits{MaxParallelPerParticipant: 1, MaxAttempts: 1}}
	raw, err = json.Marshal(goodConfig)
	if err != nil {
		t.Fatal(err)
	}
	resp, err = client.Do(ctx, workv1.Request{Op: workv1.OpRegisterWork, WorkID: "w2", CommandID: "r1", Payload: raw})
	if err != nil || resp.Error != nil {
		t.Fatalf("register with edge ids: %+v, %v", resp, err)
	}
}

// TestCommandAnswerNamesOnlyTheItemsItTouched checks that a command answer carries the views of the items the
// command named, and that an item named through a message or an execution request is found in the state the
// command left. A command answer carries no state.
func TestCommandAnswerNamesOnlyTheItemsItTouched(t *testing.T) {
	st := work.State{
		Work:     work.Work{ID: "w1", OwnerID: "owner"},
		Items:    []work.Item{{ID: "i1", Revision: 1}, {ID: "i2", Revision: 1}, {ID: "i3", Revision: 2}},
		Messages: []work.Message{{ID: "m1", AuthorID: "owner", ItemID: "i3", Seq: 9}},
		Attempts: []work.Attempt{{ID: "a1", ItemID: "i1", ExecutionRequestID: "e1"}},
	}
	cmds := &fakeCommands{res: workruntime.CommandResult{Receipt: workstate.Receipt{WorkID: "w1", CommandID: "c1", Applied: true}, State: st}}
	client := NewClient(startServer(t, Deps{Commands: cmds, Registrar: &fakeRegistrar{}, States: &fakeStates{}, Catalog: &fakeCatalog{}}), 5*time.Second)
	ctx := context.Background()

	accept, err := client.Do(ctx, workv1.Request{Op: workv1.OpAcceptMessage, WorkID: "w1", CommandID: "c1", Actor: "owner", Payload: json.RawMessage(`{"message_id":"m1","text":"hi"}`)})
	if err != nil || accept.Error != nil || len(accept.Touched) != 1 || accept.Touched[0].ID != "i3" || accept.State != nil {
		t.Fatalf("accept_message answer: %+v, %v", accept, err)
	}

	delegate, err := client.Do(ctx, workv1.Request{Op: workv1.OpDelegate, WorkID: "w1", CommandID: "c2", Actor: "owner", Payload: json.RawMessage(`{"execution_request_id":"e1","child_item_id":"i2","target_id":"alice","goal":"g"}`)})
	if err != nil || delegate.Error != nil || len(delegate.Touched) != 2 || delegate.Touched[0].ID != "i1" || delegate.Touched[1].ID != "i2" {
		t.Fatalf("delegate answer: %+v, %v", delegate, err)
	}
}
