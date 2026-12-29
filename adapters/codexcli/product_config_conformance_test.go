//go:build cli

package codexcli_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/models"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/codexcli"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/productmcp"
)

func configConformanceRoot(t *testing.T) string {
	t.Helper()
	root, err := os.MkdirTemp(t.TempDir(), `impl058 path . "quoted" `)
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// This runs the real pinned CLI against an empty prompt and an isolated local
// MCP server. The prompt is intentionally empty: it must load the strict
// configuration without starting a provider turn.
func TestPinnedCodexProductArgsLoadStrictlyWithoutInference(t *testing.T) {
	bin := os.Getenv("IMPL058_CODEX_BIN")
	if bin == "" {
		t.Skip("set IMPL058_CODEX_BIN to the pinned synthetic Codex binary")
	}
	if _, err := os.Stat(bin); err != nil {
		t.Fatalf("pinned Codex binary: %v", err)
	}
	baseEnv := func(root, token string) []string {
		env := []string{
			"PATH=/usr/bin:/bin", "HOME=" + filepath.Join(root, "home"),
			"CODEX_HOME=" + filepath.Join(root, "codex"), "LANG=C.UTF-8", "TMPDIR=/tmp",
			"HTTPS_PROXY=http://127.0.0.1:9", "HTTP_PROXY=http://127.0.0.1:9", "ALL_PROXY=http://127.0.0.1:9",
			"https_proxy=http://127.0.0.1:9", "http_proxy=http://127.0.0.1:9", "all_proxy=http://127.0.0.1:9",
			"NO_PROXY=127.0.0.1,localhost", "no_proxy=127.0.0.1,localhost",
		}
		if token != "" {
			env = append(env, "BREANS_TOOL_TOKEN="+token)
		}
		return env
	}

	versionRoot := configConformanceRoot(t)
	if err := os.MkdirAll(filepath.Join(versionRoot, "codex"), 0o700); err != nil {
		t.Fatal(err)
	}
	versionCmd := exec.Command(bin, "--version")
	versionCmd.Env = baseEnv(versionRoot, "")
	versionOutput, versionErr := versionCmd.CombinedOutput()
	t.Logf("binary=%s version_output=%q version_error=%v", bin, string(versionOutput), versionErr)
	if fields := strings.Fields(string(versionOutput)); versionErr != nil || len(fields) < 2 || !clisupport.IsRunnable(clisupport.Codex, fields[len(fields)-1]) {
		t.Fatalf("expected an installed Codex of the supported range %s: %q %v", clisupport.RangeOf(clisupport.Codex).Spec(), versionOutput, versionErr)
	}

	for _, native := range []bool{false, true} {
		name := "guard-off"
		if native {
			name = "native"
		}
		t.Run(name, func(t *testing.T) {
			mcpCtx := t.Context()
			var toolCalls atomic.Int32
			toolSession, err := (productmcp.Factory{}).Start(mcpCtx, func(context.Context, producttools.Call) (producttools.Result, error) {
				toolCalls.Add(1)
				return producttools.Result{}, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			defer closeMCPSession(t, toolSession)

			root := configConformanceRoot(t)
			home := filepath.Join(root, "home")
			codexHome := filepath.Join(root, "codex")
			work := filepath.Join(root, "work")
			for _, dir := range []string{home, codexHome, work} {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			turn := ports.Turn{
				Tools: "product-read-v1", NativeTools: native,
				MCPAddress: toolSession.Address(), MCPToken: toolSession.Token(),
				Mode: ports.TurnStart, Model: models.TestLuna, Effort: "medium",
				Home: home, CredentialHome: codexHome, Workdir: work,
				ToolDenyPaths: []string{
					"/etc/threads", home, "/tmp/with.dot", "/tmp/with space", `/tmp/with"quote`, `/tmp/with\backslash`, "/tmp/equals=table[]", "/tmp/control-\x01",
				},
			}
			args := codexcli.Args(turn, "", nil)
			joined := strings.Join(args, "\n")
			for _, expected := range []string{
				"mcp_servers.breans.enabled_tools=[\"list_resources\",\"read_message\",\"read_attachment\",\"transcribe_audio\",\"rich_check\"]",
				"mcp_servers.breans.required=true", "default_permissions=\"breans\"",
				"permissions.breans.network.enabled=false", "--strict-config",
			} {
				if !strings.Contains(joined, expected) {
					t.Fatalf("complete emitted args omit %q: %q", expected, args)
				}
			}
			if count := strings.Count(joined, "permissions.breans.filesystem="); count != 1 {
				t.Fatalf("filesystem denies must be transported in one complete TOML table, got %d entries in args %q", count, args)
			}
			for _, disabled := range []string{"features.shell_tool=false", "features.unified_exec=false", "features.view_image=false"} {
				contains := strings.Contains(joined, disabled)
				if contains == native {
					t.Fatalf("native=%t has unexpected local-tool setting %q in args %q", native, disabled, args)
				}
			}
			if strings.Contains(joined, "tools.view_image") {
				t.Fatalf("unsupported legacy view_image key remains in emitted args: %q", args)
			}

			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, bin, args...)
			cmd.Dir = work
			cmd.Env = baseEnv(root, toolSession.Token())
			cmd.Stdin = strings.NewReader("")
			output, runErr := cmd.CombinedOutput()
			t.Logf("argv=%q exit_error=%v output=%q mcp_tool_calls=%d", args, runErr, string(output), toolCalls.Load())
			if ctx.Err() != nil {
				t.Fatalf("strict config check exceeded timeout: %v", ctx.Err())
			}
			outputText := string(output)
			if strings.Contains(strings.ToLower(outputText), "unknown configuration field") || strings.Contains(outputText, "Error loading config.toml") || strings.Contains(outputText, "filesystem path") {
				t.Fatalf("pinned CLI rejected emitted configuration: %s", output)
			}
			if strings.Contains(outputText, `"type":"turn.started"`) {
				t.Fatalf("empty prompt unexpectedly started a provider turn: %s", output)
			}
			var exitErr *exec.ExitError
			// Codex 0.179 warns about this still-supported setting. Its replacement
			// --no-subagents is rejected by older in-range versions. Keep the
			// strict profile and only allow this exact warning before the refusal.
			const deprecatedAgents = "Warning: -c/--config for agents.enabled is deprecated. Use --subagents or --no-subagents.\n"
			if !errors.As(runErr, &exitErr) || exitErr.ExitCode() != 1 || strings.TrimPrefix(outputText, deprecatedAgents) != "No prompt provided via stdin.\n" {
				t.Fatalf("CLI did not match pinned empty-input baseline: output=%q (exit %v)", outputText, runErr)
			}
			if toolCalls.Load() != 0 {
				t.Fatalf("no-inference config check unexpectedly invoked a Breans tool: %d", toolCalls.Load())
			}
		})
	}

	t.Run("rejects-the-old-unsupported-key", func(t *testing.T) {
		root := configConformanceRoot(t)
		work := filepath.Join(root, "work")
		for _, dir := range []string{work, filepath.Join(root, "home"), filepath.Join(root, "codex")} {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		turn := ports.Turn{Tools: "product-read-v1", Mode: ports.TurnStart, Model: models.TestLuna, Effort: "medium", Home: filepath.Join(root, "home"), CredentialHome: filepath.Join(root, "codex"), Workdir: work, MCPAddress: "http://127.0.0.1:1/mcp", MCPToken: strings.Repeat("a", 64)}
		args := codexcli.Args(turn, "", nil)
		found := false
		for index := range args {
			if args[index] == "features.view_image=false" {
				args[index] = "tools.view_image=false"
				found = true
				break
			}
		}
		if !found {
			t.Fatal("guard-off args did not contain the supported view_image feature key")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Dir = work
		cmd.Env = baseEnv(root, strings.Repeat("a", 64))
		cmd.Stdin = strings.NewReader("")
		output, runErr := cmd.CombinedOutput()
		t.Logf("argv=%q exit_error=%v output=%q", args, runErr, string(output))
		if runErr == nil || !strings.Contains(string(output), "unknown configuration field") || !strings.Contains(string(output), "tools.view_image") {
			t.Fatalf("old key was not rejected by strict config loading: %s", output)
		}
	})
}
