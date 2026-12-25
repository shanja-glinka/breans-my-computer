//go:build liveproject

package projecttrial

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/claudecli"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/codexcli"
)

// Provider chooses the approved launchers for an explicitly enabled live trial.
type Provider struct {
	Route     string
	claude    [2]string
	preferred int
	limited   [2]bool
	codex     string
}

// Outcome retains the classified result without exposing model output or credentials.
type Outcome struct {
	Status        string
	input, output int64
	turns         int
	cost          *float64
}

// New resolves only the agreed Claude wrappers and the local Codex executable.
func New(t *testing.T, route string) *Provider {
	t.Helper()
	p := &Provider{Route: route}
	switch route {
	case "claude", "codex", "mixed":
	default:
		t.Fatal("live provider must be claude, codex or mixed")
	}
	if route != "codex" {
		for i, name := range []string{"claude-work-2", "claude-work"} {
			path, err := exec.LookPath(name)
			if err != nil {
				t.Fatalf("approved Claude launcher unavailable: %s", name)
			}
			p.claude[i] = path
		}
	}
	if route != "claude" {
		path, err := exec.LookPath("codex")
		if err != nil {
			t.Fatal("Codex launcher unavailable")
		}
		p.codex = path
	}
	return p
}

// Run opens a fresh tool session for each safe launch attempt.
func (p *Provider) Run(ctx context.Context, t *testing.T, role string, newSession SessionFactory, input Input, usedTurn func() bool) Outcome {
	t.Helper()
	return p.RunAvailable(role, usedTurn, func(binary string, claude bool) Outcome {
		sessionCtx, retire := context.WithCancel(ctx)
		defer retire()
		session, err := newSession(sessionCtx)
		if err != nil {
			t.Fatal(err)
		}
		result := launchLive(sessionCtx, t, role, binary, claude, session, input)
		retire() // Fence requests from this launcher before deciding on fallback.
		if err := session.Close(); err != nil {
			t.Fatal(err)
		}
		return result
	})
}

// RunAvailable rotates Claude accounts only before any tool has been invoked.
func (p *Provider) RunAvailable(role string, usedTurn func() bool, launch func(string, bool) Outcome) Outcome {
	useClaude := p.Route == "claude" || p.Route == "mixed" && (role == "analyst" || role == "reviewer")
	if useClaude {
		for offset := range p.claude {
			index := (p.preferred + offset) % len(p.claude)
			if p.limited[index] {
				continue
			}
			result := launch(p.claude[index], true)
			if result.Status != "rate_limited" {
				p.preferred = index
				return result
			}
			p.limited[index] = true
			if usedTurn() {
				return result
			}
		}
		if p.Route == "claude" {
			return Outcome{Status: "rate_limited"}
		}
	}
	return launch(p.codex, false)
}

const (
	liveTurnTimeout = 2 * time.Minute
	liveOutputLimit = 2 << 20
)

// Keep provider responses in memory only. They are never printed or saved by the harness.
type liveOutput struct {
	bytes.Buffer
	overflow bool
}

func (b *liveOutput) Write(p []byte) (int, error) {
	remaining := liveOutputLimit - b.Len()
	if len(p) > remaining {
		b.overflow = true
		_, _ = b.Buffer.Write(p[:remaining])
		return len(p), nil
	}
	return b.Buffer.Write(p)
}

func launchLive(ctx context.Context, t *testing.T, role, binary string, claude bool, session orchestration.WorkParticipantToolSession, input Input) Outcome {
	t.Helper()
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(ctx, liveTurnTimeout)
	defer cancel()
	var args []string
	var env []string
	if claude {
		args = liveClaudeArgs(t, dir, session, input.System)
		env = []string{
			"DISABLE_TELEMETRY=1", "DISABLE_ERROR_REPORTING=1", "DISABLE_AUTOUPDATER=1",
			"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1", "CLAUDE_CODE_TMPDIR=" + dir,
		}
	} else {
		args = liveCodexArgs(dir, session.Address(), input.System)
		env = []string{"BREANS_LIVE_PROJECT_MCP_TOKEN=" + session.Token()}
	}
	cmd := exec.CommandContext(ctx, binary, args...) //nolint:gosec // New resolves only the fixed owner-approved launcher names. No model input selects a command.
	cmd.Dir = dir
	cmd.Env = append(liveLauncherEnv(dir), env...)
	cmd.Stdin = strings.NewReader(input.User)
	cmd.WaitDelay = 2 * time.Second
	var stdout, stderr liveOutput
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var result Outcome
	switch {
	case ctx.Err() != nil:
		result.Status = "timed_out"
	case stdout.overflow || stderr.overflow:
		result.Status = "output_limit"
	default:
		result = parseLiveOutput(claude, stdout.Bytes(), err == nil)
	}
	cost := "unreported"
	if result.cost != nil {
		cost = strconv.FormatFloat(*result.cost, 'f', 6, 64)
	}
	t.Logf("launcher=%s role=%s status=%s cli_turns=%d input_tokens=%d output_tokens=%d reported_cost_usd=%s",
		filepath.Base(binary), role, result.Status, result.turns, result.input, result.output, cost)
	return result
}

func liveClaudeArgs(t *testing.T, dir string, session orchestration.WorkParticipantToolSession, system string) []string {
	t.Helper()
	names := liveProviderToolNames(system != "")
	tools := make([]string, len(names))
	for i, name := range names {
		tools[i] = "mcp__work_fixture__" + name
	}
	config, err := json.Marshal(map[string]any{"mcpServers": map[string]any{
		"work_fixture": map[string]any{
			"type": "http", "url": session.Address(), "alwaysLoad": true,
			"headers": map[string]string{"Authorization": "Bearer " + session.Token()},
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(dir, "mcp.json")
	if err := os.WriteFile(configPath, config, 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{
		"--print", "--output-format", "stream-json", "--verbose", "--restricted", "--no-session-persistence",
		"--tools", "", "--no-chrome", "--disable-slash-commands",
		"--setting-sources", "", "--settings", `{"disableAllHooks":true,"autoMemoryEnabled":false}`,
		"--mcp-config", configPath, "--strict-mcp-config",
		"--allowedTools", strings.Join(tools, ","), "--permission-mode", "dontAsk",
		"--permission-prompts", "none", "--max-turns", "9", "--max-budget-usd", "0.30",
		"--model", "sonnet", "--effort", "low",
	}
	if system != "" {
		path := filepath.Join(dir, "instructions.txt")
		if err := os.WriteFile(path, []byte(system), 0o600); err != nil {
			t.Fatal(err)
		}
		args = append(args, "--system-prompt-file", path)
	}
	return args
}

func liveProviderToolNames(production bool) []string {
	if production {
		return append(workskillv1.SkillNamesV2(), "rich_check")
	}
	return []string{
		workskillv1.OperationPrepare, workskillv1.OperationRead, workskillv1.OperationReceipt,
		workskillv1.OperationWorkList, workskillv1.OperationTool,
	}
}

func liveCodexArgs(dir, address, system string) []string {
	tools, _ := json.Marshal(liveProviderToolNames(system != ""))
	args := []string{"exec", "--json", "--ephemeral", "--ignore-user-config", "--ignore-rules", "--strict-config", "--skip-git-repo-check", "-C", dir}
	for _, cfg := range []string{
		`approval_policy="never"`,
		`project_doc_max_bytes=0`,
		`agents.enabled=false`,
		`skills.include_instructions=false`,
		`history.persistence="none"`,
		`features.multi_agent=false`,
		`features.multi_agent_v2=false`,
		`features.apps=false`,
		`features.hooks=false`,
		`features.skip_host_skill_discovery=true`,
		`features.skill_mcp_dependency_install=false`,
		`features.plugins=false`,
		`features.recommended_plugins=false`,
		`features.shell_tool=false`,
		`features.unified_exec=false`,
		`features.shell_snapshot=false`,
		`features.view_image=false`,
		`features.image_generation=false`,
		`features.goals=false`,
		`features.apply_patch_freeform=false`,
		`features.code_mode={enabled=false,direct_only_tool_namespaces=["mcp__work_fixture"]}`,
		`web_search="disabled"`,
		`shell_environment_policy.inherit="none"`,
		`default_permissions="fixture"`,
		`permissions.fixture.filesystem={":root"="deny",":minimal"="read",":workspace_roots"={"."="read"}}`,
		`permissions.fixture.network.enabled=false`,
		`model_reasoning_effort="low"`,
		"sqlite_home=" + strconv.Quote(filepath.Join(dir, "sqlite")),
		"mcp_servers.work_fixture.url=" + strconv.Quote(address),
		`mcp_servers.work_fixture.bearer_token_env_var="BREANS_LIVE_PROJECT_MCP_TOKEN"`,
		`mcp_servers.work_fixture.required=true`,
		`mcp_servers.work_fixture.default_tools_approval_mode="auto"`,
		"mcp_servers.work_fixture.enabled_tools=" + string(tools),
	} {
		args = append(args, "-c", cfg)
	}
	if system != "" {
		// All content is synthetic. The additive instruction keeps Codex's
		// native tool instructions without needing the owner's config files.
		args = append(args, "-c", "developer_instructions="+strconv.Quote(system))
	}
	return append(args, "-")
}

// HOME selects the already approved local sign-in and PATH resolves the
// installed wrapper's launcher. The turn gets its own scratch directory.
func liveLauncherEnv(dir string) []string {
	env := []string{"TMPDIR=" + dir}
	for _, key := range []string{"HOME", "PATH", "LANG", "LC_ALL", "LC_CTYPE"} {
		if value, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+value)
		}
	}
	return env
}

func parseLiveOutput(claude bool, stdout []byte, success bool) Outcome {
	result := Outcome{Status: "failed"}
	parse := codexcli.Parse
	if claude {
		parse = claudecli.Parse
		for line := range bytes.SplitSeq(stdout, []byte("\n")) {
			var event struct {
				Type  string   `json:"type"`
				Turns int      `json:"num_turns"`
				Cost  *float64 `json:"total_cost_usd"`
			}
			if json.Unmarshal(line, &event) == nil && event.Type == "result" {
				result.turns, result.cost = event.Turns, event.Cost
			}
		}
	}
	parsed, err := parse(stdout, nil)
	if err == nil && success {
		result.Status = "completed"
		if !claude {
			result.turns = 1
		}
		if usage := parsed.Usage; usage != nil {
			result.input, result.output = usage.InputTokens, usage.OutputTokens
			if claude {
				result.input += usage.CachedTokens + usage.CacheWriteTokens
			}
		}
	}
	// The production adapters read the provider's error events. A turn's
	// prose, tool output, stderr and timeout cannot select another login.
	if _, ok := errors.AsType[*orchestration.ProviderFailure](err); !ok {
		if _, limited := errors.AsType[*orchestration.ProviderLimitError](err); limited {
			result.Status = "rate_limited"
		}
	}
	return result
}

// Input contains the shipped system prompt and the task for one participant.
type Input struct {
	System string
	User   string
}

// SessionFactory starts the private MCP endpoint for a single attempt.
type SessionFactory func(context.Context) (orchestration.WorkParticipantToolSession, error)

// Launcher runs one model turn or an offline test of the same transport.
type Launcher func(context.Context, *testing.T, string, SessionFactory, Input, func() bool) Outcome
