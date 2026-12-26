package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
)

func TestAgentGrantPreviewKeepsTheCurrentGrantAndWritesNoCredential(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	dir := agentTestDataDir(t)
	cfg, err := config.LoadWorkCore()
	if err != nil {
		t.Fatal(err)
	}
	openAgentPostTestCore(ctx, t, dir, cfg)
	const workID = "preview-work"
	registerLocalCoordinationFixture(ctx, t, dir, workID)
	current := filepath.Join(dir, "current.json")
	requireAgentCLI(ctx, t, "agent-grant", "issue", "--work", workID, "--participant", "first",
		"--recipients", "lead", "--read-inbox", "--credential-file", current)
	client := connectScopedAgentTest(ctx, t, dir, current)

	preview := func(file, participant string, want int) []byte {
		t.Helper()
		var out, diag bytes.Buffer
		code := run(ctx, []string{
			"agent-grant", "preview", "--work", workID, "--participant", participant,
			"--recipients", "second", "--read-inbox", "--create-agents", "1", "--credential-file", file,
		}, &out, &diag)
		if code != want || (want != exitOK && out.Len() != 0) {
			t.Fatalf("preview returned %d, want %d: %s", code, want, diag.String())
		}
		return out.Bytes()
	}
	next := filepath.Join(dir, "new private file.json")
	preview(current, "first", exitUsage)
	preview(next, "missing", exitUsage)
	out := preview(next, "first", exitOK)
	if _, err := os.Lstat(next); !os.IsNotExist(err) || bytes.Contains(out, []byte("secret")) || bytes.Contains(out, []byte("digest")) {
		t.Fatal("preview exposed credential material or created a file")
	}
	var plan struct {
		Status    string                              `json:"status"`
		WorkID    string                              `json:"work_id"`
		AgentID   string                              `json:"agent_id"`
		Revision  string                              `json:"config_revision"`
		LocalOnly bool                                `json:"local_only"`
		Requested []struct{ Name, Value, Use string } `json:"requested"`
		MCP       []string                            `json:"mcp_args_after_issue"`
		Revoke    []string                            `json:"revoke_args"`
	}
	if err := json.Unmarshal(out, &plan); err != nil {
		t.Fatal(err)
	}
	options := map[string]string{}
	for _, entry := range plan.Requested {
		if entry.Use == "" {
			t.Fatalf("missing explanation for %s", entry.Name)
		}
		options[entry.Name] = entry.Value
	}
	if plan.Status != "preview" || plan.WorkID != workID || !plan.LocalOnly || plan.AgentID != "agent-first" || plan.Revision != "v1" ||
		!reflect.DeepEqual(options, map[string]string{"recipients": "second", "read-inbox": "true", "create-agents": "1"}) ||
		!reflect.DeepEqual(plan.MCP, []string{"workcore", "mcp", "--agent-credential-file", next}) ||
		!reflect.DeepEqual(plan.Revoke, []string{"workcore", "agent-grant", "revoke", "--work", workID, "--participant", "first"}) {
		t.Fatalf("incorrect proposed scope or connection instructions: %+v", plan)
	}
	localExecutionCall(ctx, t, client, "work_agent_post", map[string]any{
		"command_id": "still-granted", "recipient_id": "lead", "text": "Question for the lead",
	}, "")
	localExecutionCall(ctx, t, client, "work_agent_post", map[string]any{
		"command_id": "still-denied", "recipient_id": "second", "text": "Not granted",
	}, workv1.CodeUnauthorized)
	requireAgentCLI(ctx, t, plan.Revoke[1:]...)
	readScopedAgentInbox(ctx, t, client, 0, 10, workv1.CodeUnauthorized)
}
