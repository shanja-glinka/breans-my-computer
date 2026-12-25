package hostworker

import (
	"encoding/json"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
)

func TestAssignmentWatchUsesItsOwnTurnAndNoticeScope(t *testing.T) {
	barrier := &fakeBarrier{ttl: 1000}
	server := guardedServer{newFakeAgentServer()}
	reports := &loopReports{by: map[string][]loopv1.InputResult{}}
	loops, _ := startProtectedLoops(t, t.TempDir(), barrier, server, reports)

	makeInput := func(id string, seq int64) loopv1.InputArgs {
		t.Helper()
		a := protectedClaim(t, id, seq)
		a.Input.CommandID, a.Input.Seq = id, seq
		a.Input.Assignment = &loopv1.AssignmentAdmission{HostID: "host", WorkerGeneration: 1, Executor: "codex"}
		a.Manifest = profileManifest(a.Manifest.SystemPrompt, a.Manifest.Executor, loopv1.ToolProfileAssignmentText)
		return a
	}
	human := makeInput("human", 1)
	watch := makeInput("watch", 2)
	watch.Input.Kind = loopv1.KindWatch
	watch.Input.Watch = &loopv1.WatchInput{AssignmentID: "assignment", RunSeq: 1}
	sendProtectedClaim(t, loops, human, loopv1.CommandInputAssignment)
	eventually(t, "F3 message delivered", func() bool { return reports.last(human.HostCommandID).Status == loopv1.StatusDelivered })
	active := reports.last(human.HostCommandID)
	call := ports.ToolCall{
		Tool: loopv1.ToolAssignmentNotice, ThreadID: active.ThreadID, TurnID: active.TurnID, CallID: "call",
		Arguments: json.RawMessage(`{"assignmentId":"assignment","sourceKey":"source","eventId":"event","text":"found","link":"https://example.test/event","checkpoint":"event"}`),
	}
	if got := loops.toolCall(t.Context(), call); got.Success || len(barrier.all()) != 0 {
		t.Fatalf("notice reached Messenger from a human turn: %+v", got)
	}
	sendProtectedClaim(t, loops, watch, loopv1.CommandInputAssignment)
	server.finish(active.ThreadID, "")
	eventually(t, "watch got its own turn", func() bool { return reports.last(watch.HostCommandID).Status == loopv1.StatusDelivered })
	current := reports.last(watch.HostCommandID)
	if current.TurnID == active.TurnID || current.FirstOfTurn != watch.Input.CommandID {
		t.Fatalf("watch was steered into the preceding turn: %+v", current)
	}
	call.ThreadID, call.TurnID = current.ThreadID, current.TurnID
	if got := loops.toolCall(t.Context(), call); !got.Success {
		t.Fatalf("watch could not submit its finding: %+v", got)
	}
	acts := barrier.all()
	if len(acts) != 1 || acts[0].Tool != loopv1.ToolAssignmentNotice || acts[0].Kind != loopv1.KindWatch ||
		len(acts[0].CommandIDs) != 1 || acts[0].CommandIDs[0] != watch.Input.CommandID {
		t.Fatalf("wrong notice scope: %+v", acts)
	}
}
