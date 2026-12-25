//go:build integration

//nolint:depguard // tagged integration test joins the app gate to the real MCP server and no-shell command adapter.
package hostworker

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	hostclock "github.com/shanja-glinka/agent-threads/services/main/internal/adapters/clock"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/workrole"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	orchv1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostjournal"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/roletoolrun"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/workparticipantmcp"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
)

type personalRoleBearerTransport struct{ token string }

func (t personalRoleBearerTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	clone := request.Clone(request.Context())
	clone.Header.Set("Authorization", "Bearer "+t.token)
	return http.DefaultTransport.RoundTrip(clone)
}

type personalRoleExecutorRunner struct {
	policy  *worksqlite.PersonalRolePolicy
	journal *hostjournal.Journal
}

func (personalRoleExecutorRunner) RunPersonalRole(ctx context.Context, dir string, tool orchv1.PersonalRoleTool, values map[string]string) (ports.PersonalRoleToolResult, error) {
	run, err := (roletoolrun.Executor{}).RunPersonalRole(ctx, dir, tool, values)
	if err != nil {
		return ports.PersonalRoleToolResult{}, err
	}
	return ports.PersonalRoleToolResult{
		Output: run.Output, ExitCode: run.ExitCode, Truncated: run.Truncated, TimedOut: run.TimedOut,
		StopFailed: run.StopFailed, StopUnproven: run.StopUnproven,
	}, nil
}

func (personalRoleExecutorRunner) PersonalRoleToolFingerprint(tool orchv1.PersonalRoleTool) (string, error) {
	return roletoolrun.PersonalRoleFingerprint(tool)
}

func (r personalRoleExecutorRunner) PersonalRoleToolAllowed(ctx context.Context, ownerID, fingerprint string) (bool, error) {
	return r.policy.PersonalRoleToolAllowed(ctx, ownerID, fingerprint)
}

func (r personalRoleExecutorRunner) BeginPersonalRoleTool(ctx context.Context, attemptID string, fence int64, ownerID, revisionID, toolName, fingerprint string) (ports.PersonalRoleCallAudit, error) {
	return r.journal.BeginPersonalRoleTool(ctx, attemptID, fence, ownerID, revisionID, toolName, fingerprint)
}

func (r personalRoleExecutorRunner) FinishPersonalRoleTool(ctx context.Context, attemptID string, fence int64, auditID, outcome string) error {
	return r.journal.FinishPersonalRoleTool(ctx, attemptID, fence, auditID, outcome)
}

func newPersonalRoleBackends(t *testing.T, env ports.Envelope) (*worksqlite.Store, *worksqlite.PersonalRolePolicy, *hostjournal.Journal, string) {
	t.Helper()
	workDir := filepath.Join(t.TempDir(), "work")
	store, err := worksqlite.Open(t.Context(), workDir, hostclock.NewSystem())
	if err != nil {
		t.Fatal(err)
	}
	auditDir := filepath.Join(t.TempDir(), "journal")
	journal, err := hostjournal.New(auditDir)
	if err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	if ok, err := journal.Begin(t.Context(), env.AttemptID, env.Fence); !ok || err != nil {
		_ = store.Close()
		_ = journal.Close()
		t.Fatalf("begin host journal attempt = %v, %v", ok, err)
	}
	if err := journal.Dispatch(t.Context(), env.AttemptID, env.Fence); err != nil {
		_ = store.Close()
		_ = journal.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := journal.Close(); err != nil {
			t.Errorf("close personal role journal: %v", err)
		}
	})
	return store, worksqlite.NewPersonalRolePolicy(workDir), journal, auditDir
}

func TestIntegrationPersonalRoleMCPCallsCurrentAuthorizationBeforeRealChild(t *testing.T) {
	env := personalRoleEnvelope()
	env.Payload.PersonalRole.Tools[0] = orchv1.PersonalRoleTool{
		Name: "version", Purpose: "Report a version.", WhenToUse: "When asked for the version.", Command: "printf ready",
	}
	store, policy, journal, auditDir := newPersonalRoleBackends(t, env)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	link := &personalRoleLinkStub{allowed: true}
	w := &Worker{cfg: Config{HostID: "owner-host", PersonalRoleTools: workparticipantmcp.Factory{}, PersonalRoleRunner: personalRoleExecutorRunner{policy: policy, journal: journal}}}
	ctx, cancel := context.WithCancelCause(t.Context())
	t.Cleanup(func() { cancel(nil) })
	server, err := w.cfg.PersonalRoleTools.StartPersonalRole(ctx, env.Payload.PersonalRole.Tools, func(callCtx context.Context, call ports.PersonalRoleToolCall) (ports.PersonalRoleToolResult, error) {
		return w.callPersonalRoleTool(callCtx, cancel, link, env, t.TempDir(), call)
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := server.Close(); err != nil {
			t.Errorf("close personal role MCP server: %v", err)
		}
	})
	client := mcp.NewClient(&mcp.Implementation{Name: "personal-role-host-test", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: server.Address(), HTTPClient: &http.Client{Transport: personalRoleBearerTransport{server.Token()}}, DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := session.Close(); err != nil {
			t.Errorf("close personal role MCP client: %v", err)
		}
	})
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "version"})
	if err != nil || result.IsError || link.calls != 1 || len(result.Content) == 0 {
		t.Fatalf("MCP call = %+v, %v; authorization calls %d", result, err, link.calls)
	}
	textResult, ok := result.Content[0].(*mcp.TextContent)
	var outcome ports.PersonalRoleToolResult
	if !ok || json.Unmarshal([]byte(textResult.Text), &outcome) != nil || !outcome.Allowed || outcome.Output != "ready" || outcome.ExitCode != 0 {
		t.Fatalf("MCP tool result = %+v, parsed %+v", result.Content, outcome)
	}
	auditFiles, err := filepath.Glob(filepath.Join(auditDir, "personal-role-calls-*.log"))
	if err != nil || len(auditFiles) != 1 {
		t.Fatalf("personal role audit files = %v, %v", auditFiles, err)
	}
	audit, err := os.ReadFile(auditFiles[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(audit), "succeeded") || strings.Contains(string(audit), "ready") || strings.Contains(string(audit), "arguments") || strings.Contains(string(audit), "output") {
		t.Fatalf("audit retained command output or arguments: %s", audit)
	}
}

func TestIntegrationPersonalRoleRefusalNeverStartsChild(t *testing.T) {
	for _, tc := range []struct {
		name    string
		reason  string
		linkErr error
		cancel  bool
	}{
		{name: "revoked binding", reason: "role_revoked"},
		{name: "stale fence", reason: "stale_fence"},
		{name: "task cancelled", reason: "task_cancelled"},
		{name: "authority unreachable", linkErr: errors.New("Orchestrator unavailable")},
		{name: "locally cancelled", cancel: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := personalRoleEnvelope()
			env.Payload.PersonalRole.Tools[0] = orchv1.PersonalRoleTool{
				Name: "write_marker", Purpose: "Write a marker.", WhenToUse: "Only when authorized.", Command: "touch {path}",
				Arguments: []orchv1.PersonalRoleToolArgument{{Name: "path", Required: true}},
			}
			dir := t.TempDir()
			link := &personalRoleLinkStub{reason: tc.reason, err: tc.linkErr}
			w := &Worker{cfg: Config{HostID: "owner-host", PersonalRoleRunner: personalRoleExecutorRunner{}}}
			ctx, cancel := context.WithCancelCause(t.Context())
			if tc.cancel {
				cancel(context.Canceled)
			}
			defer cancel(nil)
			result, err := w.callPersonalRoleTool(ctx, cancel, link, env, dir, ports.PersonalRoleToolCall{ToolName: "write_marker", Arguments: map[string]string{"path": "should-not-exist"}})
			if err != nil || result.Allowed {
				t.Fatalf("call = %+v, %v", result, err)
			}
			if tc.cancel && link.calls != 0 {
				t.Fatalf("locally cancelled call reached authorization service: %d", link.calls)
			}
			if _, err := os.Stat(filepath.Join(dir, "should-not-exist")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("refused role command started a child process: %v", err)
			}
		})
	}
}

func TestIntegrationPersonalRoleLocalRefusalIsAuditedAndNeverStartsChild(t *testing.T) {
	env := personalRoleEnvelope()
	tool := orchv1.PersonalRoleTool{
		Name: "write_marker", Purpose: "Write a marker.", WhenToUse: "Only when authorized.", Command: "touch {path}", ChangesState: true,
		Arguments: []orchv1.PersonalRoleToolArgument{{Name: "path", Required: true}},
	}
	env.Payload.PersonalRole.Tools[0] = tool
	store, policy, journal, auditDir := newPersonalRoleBackends(t, env)
	canonical := workrole.Tool{Name: tool.Name, Command: tool.Command, ChangesState: tool.ChangesState, Arguments: []workrole.ToolArgument{{Name: "path", Required: true}}}
	if err := store.DecideTool(t.Context(), "owner", canonical.Fingerprint(), false, 100); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	link := &personalRoleLinkStub{allowed: true}
	w := &Worker{cfg: Config{HostID: "owner-host", PersonalRoleRunner: personalRoleExecutorRunner{policy: policy, journal: journal}}}
	dir := t.TempDir()
	marker := filepath.Join(dir, "must-not-exist")
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	result, err := w.callPersonalRoleTool(ctx, cancel, link, env, dir, ports.PersonalRoleToolCall{ToolName: tool.Name, Arguments: map[string]string{"path": marker}})
	if err != nil || result.Allowed || result.Code != "tool_refused" || link.calls != 1 {
		t.Fatalf("locally refused call = %+v, %v; authorization calls=%d", result, err, link.calls)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("local refusal started child command: %v", err)
	}
	auditFiles, err := filepath.Glob(filepath.Join(auditDir, "personal-role-calls-*.log"))
	if err != nil || len(auditFiles) != 1 {
		t.Fatalf("personal role audit files = %v, %v", auditFiles, err)
	}
	audit, err := os.ReadFile(auditFiles[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(audit), "refused") || strings.Contains(string(audit), marker) || strings.Contains(string(audit), "output") || strings.Contains(string(audit), "arguments") {
		t.Fatalf("refusal audit lacks bounded outcome or contains call data: %s", audit)
	}
}

func TestIntegrationPersonalRoleCheckFingerprintRefusalNeverStartsChild(t *testing.T) {
	for _, tc := range []struct {
		name         string
		checksResult bool
		checksBatch  bool
	}{
		{name: "result check", checksResult: true},
		{name: "batch check", checksBatch: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := personalRoleEnvelope()
			tool := orchv1.PersonalRoleTool{
				Name: "verify", Purpose: "Verify the result.", WhenToUse: "Before completion.", Command: "touch check-marker", ChangesState: true,
				ChecksResult: tc.checksResult, ChecksBatch: tc.checksBatch,
			}
			env.Payload.PersonalRole.Tools[0] = tool
			store, policy, journal, _ := newPersonalRoleBackends(t, env)
			canonical := workrole.Tool{
				Name: tool.Name, Purpose: tool.Purpose, WhenToUse: tool.WhenToUse, Command: tool.Command, ChangesState: tool.ChangesState,
				ChecksResult: tc.checksResult, ChecksBatch: tc.checksBatch,
			}
			fingerprint, err := roletoolrun.PersonalRoleFingerprint(tool)
			if err != nil {
				t.Fatalf("fingerprint frozen role tool: %v", err)
			}
			if want := canonical.Fingerprint(); fingerprint != want {
				t.Fatalf("frozen role fingerprint = %s, canonical = %s", fingerprint, want)
			}
			if err := store.DecideTool(t.Context(), "owner", canonical.Fingerprint(), false, 101); err != nil {
				t.Fatal(err)
			}
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
			link := &personalRoleLinkStub{allowed: true}
			w := &Worker{cfg: Config{HostID: "owner-host", PersonalRoleRunner: personalRoleExecutorRunner{policy: policy, journal: journal}}}
			dir := t.TempDir()
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			result, err := w.callPersonalRoleTool(ctx, cancel, link, env, dir, ports.PersonalRoleToolCall{ToolName: tool.Name})
			if err != nil || result.Allowed || result.Code != "tool_refused" || link.calls != 1 {
				t.Fatalf("locally refused check tool = %+v, %v; authorization calls=%d", result, err, link.calls)
			}
			if _, err := os.Stat(filepath.Join(dir, "check-marker")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("explicitly refused check tool started a child process: %v", err)
			}
		})
	}
}

func TestIntegrationPersonalRolePolicyReadFailureNeverStartsChild(t *testing.T) {
	env := personalRoleEnvelope()
	tool := orchv1.PersonalRoleTool{
		Name: "write_marker", Purpose: "Write a marker.", WhenToUse: "Only when authorized.", Command: "touch {path}", ChangesState: true,
		Arguments: []orchv1.PersonalRoleToolArgument{{Name: "path", Required: true}},
	}
	env.Payload.PersonalRole.Tools[0] = tool
	store, _, journal, auditDir := newPersonalRoleBackends(t, env)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	corruptDir := filepath.Join(t.TempDir(), "corrupt-work")
	if err := os.Mkdir(corruptDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(corruptDir, "work.db"), []byte("not sqlite"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := &personalRoleLinkStub{allowed: true}
	w := &Worker{cfg: Config{HostID: "owner-host", PersonalRoleRunner: personalRoleExecutorRunner{policy: worksqlite.NewPersonalRolePolicy(corruptDir), journal: journal}}}
	dir := t.TempDir()
	marker := filepath.Join(dir, "must-not-exist")
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	result, err := w.callPersonalRoleTool(ctx, cancel, link, env, dir, ports.PersonalRoleToolCall{ToolName: tool.Name, Arguments: map[string]string{"path": marker}})
	if err != nil || result.Allowed || result.Code != "tool_refused" || link.calls != 1 {
		t.Fatalf("policy read failure call = %+v, %v; authorization calls=%d", result, err, link.calls)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unreadable policy started child command: %v", err)
	}
	auditFiles, err := filepath.Glob(filepath.Join(auditDir, "personal-role-calls-*.log"))
	if err != nil || len(auditFiles) != 1 {
		t.Fatalf("personal role audit files = %v, %v", auditFiles, err)
	}
	audit, err := os.ReadFile(auditFiles[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(audit), "policy_unavailable") || strings.Contains(string(audit), marker) || strings.Contains(string(audit), "output") || strings.Contains(string(audit), "arguments") {
		t.Fatalf("policy failure audit is invalid: %s", audit)
	}
}
