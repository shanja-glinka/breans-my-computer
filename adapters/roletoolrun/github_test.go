package roletoolrun_test

import (
	"context"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
)

type githubToolReader struct {
	calls chan workbridgev1.GitHubReadBody
}

func (r *githubToolReader) ReadGitHub(_ context.Context, body workbridgev1.GitHubReadBody) (string, error) {
	r.calls <- body
	return "private repository text", nil
}

func TestWorkGitHubToolChecksTheNativeAttempt(t *testing.T) {
	reader := &githubToolReader{calls: make(chan workbridgev1.GitHubReadBody, 2)}
	rig := newToolRigWithGitHub(t, reader)
	binding := rig.attempt(t, "lead", "ex-github")
	const name = workbridgev1.GitHubToolName
	args := map[string]string{"op": "file", "owner": "example", "repo": "repo", "path": "README.md"}
	forged := binding
	forged.HostFence = "2"
	if got := rig.call(t, forged, name, args); got.Status != workskillv1.StatusRefused || len(reader.calls) != 0 {
		t.Fatalf("forged attempt reached GitHub: %+v", got)
	}
	if got := rig.call(t, binding, name, map[string]string{"op": "repos", "ownerId": "foreign"}); got.Code != workskillv1.CodeToolArguments || len(reader.calls) != 0 {
		t.Fatalf("authority from model reached GitHub: %+v", got)
	}
	got := rig.call(t, binding, name, args)
	if got.Status != workskillv1.StatusApplied || got.Effect != workskillv1.EffectNone || outcome(t, got).Output != "private repository text" || len(reader.calls) != 1 {
		t.Fatalf("read returned %+v with %d calls", got, len(reader.calls))
	}
	if call := <-reader.calls; call.WorkID != workID || call.ConfigRevision != "cfg" || call.Selection.Path != "README.md" {
		t.Fatalf("read forwarded %+v", call)
	}
	calls, err := rig.store.ToolCalls(t.Context(), workID)
	if err != nil || len(calls) != 1 || calls[0].ToolName != name || calls[0].Outcome != "ok" {
		t.Fatalf("expected the tool fact only: %+v %v", calls, err)
	}
}
