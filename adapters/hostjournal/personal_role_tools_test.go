package hostjournal_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostjournal"
)

func TestPersonalRoleAuditPersistsUniqueIntentSequenceAndOnlyBoundedOutcome(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	j, err := hostjournal.New(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := j.Close(); err != nil {
			t.Errorf("close journal: %v", err)
		}
	})
	if ok, err := j.Begin(ctx, "attempt-1", 7); !ok || err != nil {
		t.Fatalf("begin attempt = %v, %v", ok, err)
	}
	if err := j.Dispatch(ctx, "attempt-1", 7); err != nil {
		t.Fatal(err)
	}

	first, err := j.BeginPersonalRoleTool(ctx, "attempt-1", 7, "owner-1", "revision-3", "version", strings.Repeat("a", 64))
	if err != nil {
		t.Fatal(err)
	}
	second, err := j.BeginPersonalRoleTool(ctx, "attempt-1", 7, "owner-1", "revision-3", "version", strings.Repeat("a", 64))
	if err != nil {
		t.Fatal(err)
	}
	if first.ID == second.ID || first.Sequence != 1 || second.Sequence != 2 {
		t.Fatalf("audit identities = %+v %+v", first, second)
	}
	if err := j.FinishPersonalRoleTool(ctx, "attempt-1", 7, first.ID, hostjournal.PersonalRoleToolOutcomeRefused); err != nil {
		t.Fatal(err)
	}
	if err := j.FinishPersonalRoleTool(ctx, "attempt-1", 7, second.ID, hostjournal.PersonalRoleToolOutcomeSucceeded); err != nil {
		t.Fatal(err)
	}
	interrupted, err := j.BeginPersonalRoleTool(ctx, "attempt-1", 7, "owner-1", "revision-3", "version", strings.Repeat("a", 64))
	if err != nil || interrupted.Sequence != 3 || interrupted.ID == first.ID || interrupted.ID == second.ID {
		t.Fatalf("interrupted call identity = %+v, %v", interrupted, err)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	j, err = hostjournal.New(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := j.Recover(ctx); err != nil {
		t.Fatal(err)
	}

	files, err := filepath.Glob(filepath.Join(root, "personal-role-calls-*.log"))
	if err != nil || len(files) != 1 {
		t.Fatalf("personal role audit files = %v, %v", files, err)
	}
	raw, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "arguments") || strings.Contains(string(raw), "output") || strings.Contains(string(raw), "secret") {
		t.Fatalf("audit contains call arguments or output: %s", raw)
	}
	var got struct {
		AttemptID string `json:"attemptId"`
		Fence     int64  `json:"fence"`
		Calls     []struct {
			ID         string `json:"id"`
			Sequence   int64  `json:"sequence"`
			Outcome    string `json:"outcome"`
			FinishedAt int64  `json:"finishedAtMs"`
		} `json:"calls"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.AttemptID != "attempt-1" || got.Fence != 7 || len(got.Calls) != 3 || got.Calls[0].ID != first.ID || got.Calls[0].Sequence != 1 ||
		got.Calls[0].Outcome != hostjournal.PersonalRoleToolOutcomeRefused || got.Calls[0].FinishedAt == 0 ||
		got.Calls[1].ID != second.ID || got.Calls[1].Sequence != 2 || got.Calls[1].Outcome != hostjournal.PersonalRoleToolOutcomeSucceeded || got.Calls[1].FinishedAt == 0 ||
		got.Calls[2].ID != interrupted.ID || got.Calls[2].Sequence != 3 || got.Calls[2].Outcome != "unknown" || got.Calls[2].FinishedAt != 0 {
		t.Fatalf("audit file = %+v", got)
	}
}
