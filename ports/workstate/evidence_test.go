package workstate

import (
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

func TestEvidenceExplainsAnExternalExitFailureOnlyWithTheSameLaterSuccess(t *testing.T) {
	failed := ToolCall{ExecutionRequestID: "turn", Digest: "tool", InvocationDigest: "command-args", Outcome: ToolExitFailed, External: true}
	success := failed
	success.Outcome = ToolSucceeded
	differentArgs, differentCommand, differentTurn, started, refused := success, success, success, failed, failed
	differentArgs.InvocationDigest = "other-args"
	differentCommand.Digest, differentCommand.InvocationDigest = "other-tool", "other-command"
	differentTurn.ExecutionRequestID = "elsewhere"
	started.Outcome, refused.Outcome = ToolStarted, ToolNotPermitted
	unprovenStop := failed
	unprovenStop.Outcome = "stop_unproven"
	legacy := failed
	legacy.InvocationDigest = ""
	for _, tc := range []struct {
		name       string
		calls      []ToolCall
		unresolved bool
		done       int
	}{
		{"same invocation succeeded", []ToolCall{failed, success}, false, 1},
		{"same invocation later refused before starting", []ToolCall{failed, success, refused}, false, 1},
		{"a different argument", []ToolCall{failed, differentArgs}, true, 1},
		{"a different command", []ToolCall{failed, differentCommand}, true, 1},
		{"a different turn", []ToolCall{failed, differentTurn}, true, 0},
		{"only a prior success", []ToolCall{success, failed}, true, 1},
		{"a call with no recorded end", []ToolCall{started, success}, true, 1},
		{"a call that may still be running", []ToolCall{unprovenStop, success}, true, 1},
		{"no invocation digest in the old journal", []ToolCall{legacy, success}, true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			done, unfinished := externalActions("turn", tc.calls, nil)
			var want work.ExternalAction
			if tc.unresolved {
				want = work.ExternalCommand
			}
			if unfinished != want || len(done) != tc.done {
				t.Fatalf("completed %v, unfinished %q, want %d completed and %q unfinished", done, unfinished, tc.done, want)
			}
		})
	}
}
