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

// publicationRejectionOf is a valid rejected receipt of work-1 as Core stores it.
func publicationRejectionOf() workbridgev1.RejectedReceipt {
	return workbridgev1.RejectedReceipt{
		Header: wire.V1(),
		WorkID: "work-1", ContainerID: "container", ConversationID: "conversation", PublicationEpoch: 1, BindingSnapshotID: "binding",
		CandidateSeq: 2, TextID: "text-2", ExecutionRequestID: "exec",
		FinalActionKey: workleasev1.ActionKey{WorkID: "work-1", ExecutionRequestID: "exec", NativeTurnID: "turn", CallID: "call"},
		RenderDigest:   workleasev1.Digest([]byte("preview")), OutcomeRevision: 1,
		Disposition: workbridgev1.RejectedDelivery, Reason: "render_mismatch",
	}
}

// TestPollCommandsCarriesThePublicationRejectionToWorkcore checks that a rejected publication Core hands out reaches the local core
// with its exact receipt.
func TestPollCommandsCarriesThePublicationRejectionToWorkcore(t *testing.T) {
	r := publicationRejectionOf()
	cmd := workbridgev1.Command{
		CommandID: "rejected-test", WorkID: "work-1", Op: workbridgev1.WorkPublicationRejectedOp,
		Args: json.RawMessage("{}"), DeliveryCount: 1, PublicationRejection: &r,
	}
	srv, _ := newFakeCore(t, func(w http.ResponseWriter, _ call) {
		machinehttp.WriteJSON(w, http.StatusOK, workbridgev1.CommandsResponse{
			Header: wire.V1(), Commands: []workbridgev1.Command{cmd}, WorkContractVersion: workbridgev1.WorkCommandVersion,
		})
	})
	got, err := newBridge(t, srv, fixedStates{}).PollCommands(t.Context(), 4)
	if err != nil || len(got) != 1 || got[0].Op != workbridgev1.WorkPublicationRejectedOp || got[0].PublicationRejection == nil ||
		!reflect.DeepEqual(*got[0].PublicationRejection, r) {
		t.Fatalf("poll: %+v, %v; want the rejection with its exact receipt", got, err)
	}
}

// TestAckCommandSendsThePublicationAckWithTheTypedVersion checks that the acknowledgement of a rejected publication reaches Core with the
// typed version and the receipt the journal kept, and that Core's matcher accepts it for the rejection it delivered.
func TestAckCommandSendsThePublicationAckWithTheTypedVersion(t *testing.T) {
	r := publicationRejectionOf()
	cmd := workbridgev1.Command{
		CommandID: "rejected-test", WorkID: "work-1", Op: workbridgev1.WorkPublicationRejectedOp,
		Args: json.RawMessage("{}"), DeliveryCount: 1, PublicationRejection: &r,
	}
	digest, err := workleasev1.DigestOf(r)
	if err != nil {
		t.Fatal(err)
	}
	published := workbridgev1.WorkPublicationAck{
		Header: wire.V1(), PublicationScope: r.PublicationScope, CandidateSeq: r.CandidateSeq, TextID: r.TextID,
		ExecutionRequestID: r.ExecutionRequestID, OutcomeRevision: r.OutcomeRevision, Disposition: r.Disposition, Digest: digest,
		Stage: "work_publication",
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
	ack := workstate.CommandAck{CommandID: cmd.CommandID, WorkID: cmd.WorkID, Outcome: workstate.AckAccepted, Publication: &published}
	if err := newBridge(t, srv, fixedStates{}).AckCommand(t.Context(), ack); err != nil {
		t.Fatalf("ack: %v", err)
	}
	if got := fc.calls[0].body["workContractVersion"]; got != float64(workbridgev1.WorkCommandVersion) {
		t.Fatalf("ack carries workContractVersion %v, want %d", got, workbridgev1.WorkCommandVersion)
	}
	if !req.MatchesTypedCommand(cmd) {
		t.Fatalf("ack %+v does not match the rejected command %+v", req, cmd)
	}
}
