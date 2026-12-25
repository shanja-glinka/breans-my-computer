package hostworker_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// stubClaudeLogin is a host login store that holds one valid login file.
type stubClaudeLogin struct{ file []byte }

func (s stubClaudeLogin) ClaudeHostCredential(context.Context, string) ([]byte, error) {
	return s.file, nil
}

func (stubClaudeLogin) RefreshClaude(context.Context, string, func(context.Context, []byte) ([]byte, error)) (bool, error) {
	return false, nil
}

// nopSync accepts every copy.
type nopSync struct{}

func (nopSync) CredentialSync(context.Context, string, string, string, []byte) error { return nil }

// Activating a new Claude login while a session of the principal runs on the old one marks that
// session's copy "restart" (the claude_sessions_restart event, with the principal and the count)
// and leaves it alone; a Codex principal, which has no Claude folder, marks nothing.
func TestActivatingAClaudeLoginMarksTheLiveSessionsForRestart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	file, err := json.Marshal(map[string]any{"claudeAiOauth": map[string]any{"accessToken": "a", "refreshToken": "r", "expiresAt": time.Now().Add(10 * time.Hour).UnixMilli()}})
	if err != nil {
		t.Fatal(err)
	}
	var logged bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logged, nil))
	copies := &hostworker.ClaudeCopies{Sync: nopSync{}, Login: stubClaudeLogin{file: file}, Log: log}
	folders := newMemFolders(t, map[string]string{"viena-claude": "old", "viena-codex": "old"})
	c := hostworker.NewCredentials(map[string]hostworker.PrincipalHome{"viena-claude": {}, "viena-codex": {}}, nil, folders, log).WithClaudeCopies(copies)
	if _, err := copies.Seed(ctx, "viena-claude", "/s/r", "/s/r/home/.claude", 10*time.Minute, true); err != nil {
		t.Fatal(err)
	}
	activate := func(principal string) {
		_, version, err := folders.NewCandidate(ctx, principal)
		if err != nil {
			t.Fatal(err)
		}
		args, _ := json.Marshal(map[string]string{"version": version})
		done := &reports{}
		c.Handle(ctx, ports.HostCommand{ID: "a-" + principal, PrincipalID: principal, Kind: ports.CommandCredentialActivate, Args: args}, done.add)
		if done.last().State != ports.CommandCompleted {
			t.Fatalf("activation of %s: %+v", principal, done.all())
		}
	}
	activate("viena-codex")
	if strings.Contains(logged.String(), "claude_sessions_restart") {
		t.Fatalf("a Codex activation marked a Claude session: %s", logged.String())
	}
	activate("viena-claude")
	if out := logged.String(); !strings.Contains(out, "event=claude_sessions_restart") || !strings.Contains(out, "principal=viena-claude") || !strings.Contains(out, "count=1") {
		t.Fatalf("the live session is not marked: %s", out)
	}
}
