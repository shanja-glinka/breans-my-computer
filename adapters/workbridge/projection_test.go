package workbridge

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
)

// pollAnswer returns a Core answer of one leased command with the delivery count given.
func pollAnswer(deliveryCount int) func(w http.ResponseWriter, c call) {
	return func(w http.ResponseWriter, _ call) {
		machinehttp.WriteJSON(w, http.StatusOK, workbridgev1.CommandsResponse{
			Header: wire.V1(),
			Commands: []workbridgev1.Command{{
				CommandID: "cmd-1", WorkID: "work-1", Op: workbridgev1.OpStop, Args: json.RawMessage(`{"itemId":"item-1"}`),
				CreatedAt: "2026-11-02T10:00:00Z", DeliveryCount: deliveryCount,
			}},
		})
	}
}

// TestPollCommandsCarriesTheDeliveryCount checks review B3b-machine F8 at the bridge: the delivery count Core answers
// reaches the leased command, so the local core can hold an unknown work's command until its last delivery.
func TestPollCommandsCarriesTheDeliveryCount(t *testing.T) {
	srv, _ := newFakeCore(t, pollAnswer(2))
	cmds, err := newBridge(t, srv, fixedStates{}).PollCommands(context.Background(), 1)
	if err != nil || len(cmds) != 1 || cmds[0].DeliveryCount != 2 || cmds[0].CommandID != "cmd-1" {
		t.Fatalf("poll: %+v, %v; want one command with delivery count 2", cmds, err)
	}
}

// TestPollCommandsRefusesADeliveryCountBelowOne checks that a command without a positive delivery count is a remote
// failure of the poll, so no command is handed out with a count the local core cannot read.
func TestPollCommandsRefusesADeliveryCountBelowOne(t *testing.T) {
	srv, _ := newFakeCore(t, pollAnswer(0))
	if cmds, err := newBridge(t, srv, fixedStates{}).PollCommands(context.Background(), 1); err == nil || cmds != nil {
		t.Fatalf("poll: %+v, %v; want an error and no commands", cmds, err)
	}
}

// A native duty carries its grant deadline in the lease envelope without changing its command arguments.
func TestPollCommandsCarriesTheNativeDutyDeadline(t *testing.T) {
	t.Parallel()
	deadline := time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)
	const args = `{"dueAt":"2026-11-02T09:59:30Z","text":"check"}`
	srv, _ := newFakeCore(t, func(w http.ResponseWriter, _ call) {
		machinehttp.WriteJSON(w, http.StatusOK, workbridgev1.CommandsResponse{
			Header: wire.V1(), Commands: []workbridgev1.Command{{
				CommandID: "native-duty:cmd-1", WorkID: "work-1", Op: workbridgev1.OpDueDuty,
				Args: json.RawMessage(args), DeliveryCount: 1, NativeNotAfter: deadline,
			}},
		})
	})
	cmds, err := newBridge(t, srv, fixedStates{}).PollCommands(context.Background(), 1)
	if err != nil || len(cmds) != 1 || !cmds[0].NativeNotAfter.Equal(deadline) || string(cmds[0].Args) != args {
		t.Fatalf("expected the grant deadline and original arguments, got %+v, %v", cmds, err)
	}
}

func TestPushEventsReadsOptionalJournalCheckpointFromCore(t *testing.T) {
	t.Parallel()
	for _, checkpoint := range []bool{false, true} {
		srv, _ := newFakeCore(t, func(w http.ResponseWriter, _ call) {
			machinehttp.WriteJSON(w, http.StatusOK, workbridgev1.EventsResponse{
				Header: wire.V1(), WorkID: "work-1", ConfirmedSeq: 2, AwaitingJournalCheckpoint: checkpoint,
			})
		})
		ans, err := newBridge(t, srv, fixedStates{}).PushEvents(t.Context(), "work-1", nil)
		if err != nil || ans.ConfirmedSeq != 2 || ans.AwaitingJournalCheckpoint != checkpoint {
			t.Fatalf("optional checkpoint=%t: %+v %v", checkpoint, ans, err)
		}
	}
}
