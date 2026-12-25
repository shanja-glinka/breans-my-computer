package workbridge

import (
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

// visibleReceiptOf is a valid visible receipt of work-1 as Core stores it.
func visibleReceiptOf() workbridgev1.VisibleReceipt {
	return workbridgev1.VisibleReceipt{
		Header: wire.V1(),
		WorkID: "work-1", ContainerID: "container", ConversationID: "conversation", PublicationEpoch: 1, BindingSnapshotID: "binding",
		PublicationSeq: 3, CandidateSeq: 2, TextID: "text-2", Kind: workbridgev1.WorkFinal, MessageID: "message-2",
		RenderDigest: workleasev1.Digest([]byte("preview")), PublicationRevision: 1, ExecutionRequestID: "exec",
	}
}

// TestPollCommandsCarriesThePublicationVisibleToWorkcore checks that a visible publication Core hands out reaches the local core with its
// exact receipt.
func TestPollCommandsCarriesThePublicationVisibleToWorkcore(t *testing.T) {
	r := visibleReceiptOf()
	cmd := workbridgev1.Command{
		CommandID: "visible-test", WorkID: "work-1", Op: workbridgev1.WorkPublicationVisibleOp,
		Args: json.RawMessage("{}"), DeliveryCount: 1, PublicationVisible: &r,
	}
	srv, _ := newFakeCore(t, func(w http.ResponseWriter, _ call) {
		machinehttp.WriteJSON(w, http.StatusOK, workbridgev1.CommandsResponse{
			Header: wire.V1(), Commands: []workbridgev1.Command{cmd}, WorkContractVersion: workbridgev1.WorkCommandVersion,
		})
	})
	got, err := newBridge(t, srv, fixedStates{}).PollCommands(t.Context(), 4)
	if err != nil || len(got) != 1 || got[0].Op != workbridgev1.WorkPublicationVisibleOp || got[0].PublicationVisible == nil ||
		!reflect.DeepEqual(*got[0].PublicationVisible, r) {
		t.Fatalf("poll: %+v, %v; want the visible publication with its exact receipt", got, err)
	}
}

// TestAckCommandSendsTheVisibleAckWithTheTypedVersion checks that the acknowledgement of a visible publication reaches Core with the typed
// version and the receipt the journal confirmed, and that Core's matcher accepts it for the command it delivered.
func TestAckCommandSendsTheVisibleAckWithTheTypedVersion(t *testing.T) {
	r := visibleReceiptOf()
	cmd := workbridgev1.Command{
		CommandID: "visible-test", WorkID: "work-1", Op: workbridgev1.WorkPublicationVisibleOp,
		Args: json.RawMessage("{}"), DeliveryCount: 1, PublicationVisible: &r,
	}
	confirmed, err := workbridgev1.NewWorkVisibleAck(r)
	if err != nil {
		t.Fatal(err)
	}
	var req workbridgev1.HostAckRequest
	srv, fc := newFakeCore(t, func(w http.ResponseWriter, c call) {
		raw, err := json.Marshal(c.body)
		if err == nil {
			err = json.Unmarshal(raw, &req)
		}
		if err != nil {
			t.Errorf("decode the ack: %v", err)
		}
		machinehttp.WriteJSON(w, http.StatusOK, workbridgev1.AckResponse{Header: wire.V1(), CommandID: cmd.CommandID})
	})
	ack := workstate.CommandAck{CommandID: cmd.CommandID, WorkID: cmd.WorkID, Outcome: workstate.AckAccepted, Visible: &confirmed}
	if err := newBridge(t, srv, fixedStates{}).AckCommand(t.Context(), ack); err != nil {
		t.Fatalf("ack: %v", err)
	}
	if got := fc.calls[0].body["workContractVersion"]; got != float64(workbridgev1.WorkCommandVersion) {
		t.Fatalf("ack carries workContractVersion %v, want %d", got, workbridgev1.WorkCommandVersion)
	}
	if req.VisibleAck == nil || req.PublicationAck != nil || req.InputAck != nil {
		t.Fatalf("ack envelope %+v; want only the visible ACK", req.AckBody)
	}
	if !req.MatchesTypedCommand(cmd) {
		t.Fatalf("ack %+v does not match the visible command %+v", req, cmd)
	}
}
