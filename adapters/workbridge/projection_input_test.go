package workbridge

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

// TestPollCommandsCarriesTheTypedInput checks that the ordered provenance of a typed command reaches the local core unchanged,
// and that an ordinary command carries no input.
func TestPollCommandsCarriesTheTypedInput(t *testing.T) {
	args := json.RawMessage(`{"text":"question"}`)
	dispatch, err := workbridgev1.Command{CommandID: "cmd-2", WorkID: "work-1", Op: workbridgev1.OpAcceptMessage, Args: args}.DispatchDigest()
	if err != nil {
		t.Fatal(err)
	}
	input := workbridgev1.WorkInput{
		Header: wire.V1(),
		Scope:  workleasev1.WorkScope{OwnerID: "owner", WorkID: "work-1", ContainerID: "container", ConversationID: "conversation", BindingEpoch: 1, RouteEpoch: 1},
		Origin: workleasev1.InputOrigin{
			InputID: "input-2", SourceKind: workleasev1.OwnerMessage, SourceMessageID: "source-2",
			OriginalAuthor: "owner", OwnerID: "owner", WorkSeq: 2, RightGeneration: 1,
		},
		CommandID: "cmd-2", WorkContractVersion: workbridgev1.WorkCommandVersion, DispatchDigest: dispatch,
	}
	if input.Digest, err = input.InputDigest(); err != nil {
		t.Fatal(err)
	}
	srv, _ := newFakeCore(t, func(w http.ResponseWriter, _ call) {
		machinehttp.WriteJSON(w, http.StatusOK, workbridgev1.CommandsResponse{
			Header: wire.V1(), WorkContractVersion: workbridgev1.WorkCommandVersion,
			Commands: []workbridgev1.Command{{
				CommandID: "cmd-2", WorkID: "work-1", Op: workbridgev1.OpAcceptMessage, Args: args,
				CreatedAt: "2026-11-02T10:00:00Z", DeliveryCount: 1, WorkInput: &input,
			}},
		})
	})
	cmds, err := newBridge(t, srv, fixedStates{}).PollCommands(context.Background(), 1)
	if err != nil || len(cmds) != 1 || cmds[0].WorkInput == nil {
		t.Fatalf("poll: %+v, %v; want one command with its typed input", cmds, err)
	}
	if got := cmds[0].WorkInput; got.Origin.InputID != "input-2" || got.Origin.WorkSeq != 2 || got.Digest != input.Digest || got.CommandID != "cmd-2" {
		t.Fatalf("typed input %+v does not match the one Core answered", got)
	}
	ordinary, _ := newFakeCore(t, pollAnswer(1))
	plain, err := newBridge(t, ordinary, fixedStates{}).PollCommands(context.Background(), 1)
	if err != nil || len(plain) != 1 || plain[0].WorkInput != nil {
		t.Fatalf("ordinary poll: %+v, %v; want no typed input", plain, err)
	}
}
