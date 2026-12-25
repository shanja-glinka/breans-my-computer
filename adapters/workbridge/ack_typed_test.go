package workbridge

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// typedAckCommand returns the typed command of work-1 as Core stored it, and the receipt of its input.
func typedAckCommand(t *testing.T) (workbridgev1.Command, workbridgev1.WorkInputAck) {
	t.Helper()
	args := json.RawMessage(`{"text":"question"}`)
	dispatch, err := workbridgev1.Command{CommandID: "cmd-3", WorkID: "work-1", Op: workbridgev1.OpAcceptMessage, Args: args}.DispatchDigest()
	if err != nil {
		t.Fatal(err)
	}
	input := workbridgev1.WorkInput{
		Header: wire.V1(),
		Scope:  workleasev1.WorkScope{OwnerID: "owner", WorkID: "work-1", ContainerID: "container", ConversationID: "conversation", BindingEpoch: 1, RouteEpoch: 1},
		Origin: workleasev1.InputOrigin{
			InputID: "input-3", SourceKind: workleasev1.OwnerMessage, SourceMessageID: "source-3",
			OriginalAuthor: "owner", OwnerID: "owner", WorkSeq: 3, RightGeneration: 1,
		},
		CommandID: "cmd-3", WorkContractVersion: workbridgev1.WorkCommandVersion, DispatchDigest: dispatch,
	}
	if input.Digest, err = input.InputDigest(); err != nil {
		t.Fatal(err)
	}
	cmd := workbridgev1.Command{
		CommandID: "cmd-3", WorkID: "work-1", Op: workbridgev1.OpAcceptMessage, Args: args,
		CreatedAt: "2026-11-02T10:00:00Z", DeliveryCount: 1, WorkInput: &input,
	}
	receipt := workbridgev1.WorkInputAck{Header: wire.V1(), Scope: input.Scope, InputID: input.Origin.InputID, WorkSeq: input.Origin.WorkSeq, Digest: input.Digest}
	return cmd, receipt
}

// TestAckCommandSendsTheReceiptThatMatchesTheStoredCommand checks that the acknowledgement of a typed command reaches Core with the
// receipt of its input, and that Core's matcher accepts it for the command it stored.
func TestAckCommandSendsTheReceiptThatMatchesTheStoredCommand(t *testing.T) {
	cmd, receipt := typedAckCommand(t)
	var req workbridgev1.HostAckRequest
	srv, fc := newFakeCore(t, func(w http.ResponseWriter, c call) {
		raw, err := json.Marshal(c.body)
		if err == nil {
			err = json.Unmarshal(raw, &req)
		}
		if err != nil {
			t.Errorf("decode the ack: %v", err)
		}
		machinehttp.WriteJSON(w, http.StatusOK, workbridgev1.AckResponse{Header: wire.V1(), CommandID: cmd.CommandID, State: "accepted"})
	})
	ack := workstate.CommandAck{CommandID: cmd.CommandID, WorkID: cmd.WorkID, Outcome: workstate.AckAccepted, Input: &receipt}
	if err := newBridge(t, srv, fixedStates{}).AckCommand(context.Background(), ack); err != nil {
		t.Fatalf("ack: %v", err)
	}
	if got := fc.calls[0].body["workContractVersion"]; got != float64(workbridgev1.WorkCommandVersion) {
		t.Fatalf("ack carries workContractVersion %v, want %d", got, workbridgev1.WorkCommandVersion)
	}
	if !req.MatchesTypedCommand(cmd) {
		t.Fatalf("ack %+v does not match the stored command %+v", req, cmd)
	}
}

// TestAckCommandWithoutInputKeepsTheOrdinaryBody checks that an acknowledgement of an ordinary command is sent as before: it carries
// neither the typed version nor a receipt.
func TestAckCommandWithoutInputKeepsTheOrdinaryBody(t *testing.T) {
	srv, fc := newFakeCore(t, func(w http.ResponseWriter, _ call) {
		machinehttp.WriteJSON(w, http.StatusOK, workbridgev1.AckResponse{Header: wire.V1(), CommandID: "cmd-1", State: "accepted"})
	})
	ack := workstate.CommandAck{CommandID: "cmd-1", WorkID: "work-1", Outcome: workstate.AckAccepted}
	if err := newBridge(t, srv, fixedStates{}).AckCommand(context.Background(), ack); err != nil {
		t.Fatalf("ack: %v", err)
	}
	want, err := json.Marshal(workbridgev1.HostAckRequest{Header: wire.V1(), CommandID: "cmd-1", WorkID: "work-1", Outcome: workstate.AckAccepted})
	if err != nil {
		t.Fatal(err)
	}
	var wantBody map[string]any
	if err := json.Unmarshal(want, &wantBody); err != nil {
		t.Fatal(err)
	}
	if got := fc.calls[0].body; !reflect.DeepEqual(got, wantBody) {
		t.Fatalf("ordinary ack body %v, want %v", got, wantBody)
	}
}
