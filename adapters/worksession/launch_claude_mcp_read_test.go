package worksession_test

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/models"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksession"
)

func TestLaunchClaudeProductMCPReadAddsOnlyNarrowApprovalHook(t *testing.T) {
	l := realLauncher(t)
	l.Self = "/opt/Breans Home/O'Brien/hostworker"
	args := launchArgs("claude", "")
	args.ProductMCPFile = filepath.Join(t.TempDir(), "breans tools.json")
	args.NewNativeID = "6f0c2a52-6a1e-4b8e-9a43-0b7e3f2d9c11"
	args.Model = models.TestHaiku
	args.Effort = "low"

	launch, err := l.Launch(args, "/workspace", "/home", "")
	if err != nil {
		t.Fatal(err)
	}
	argv := launch.Argv
	personalPrefix := []string{l.Self, worksession.AgentShellCommand, "--"}
	if len(argv) < len(personalPrefix)+4 || !slices.Equal(argv[:len(personalPrefix)], personalPrefix) {
		t.Fatalf("personal launch lost its agent-shell wrapper: %v", argv)
	}
	argv = argv[len(personalPrefix):]
	if !slices.Equal(argv[:4], []string{"/opt/claude", "--permission-mode", "plan", "--strict-mcp-config"}) {
		t.Fatalf("READ mode/strict MCP argv prefix = %v", argv)
	}
	settingsJSON := flagValue(t, argv, "--settings")
	var top map[string]json.RawMessage
	if err := json.Unmarshal([]byte(settingsJSON), &top); err != nil {
		t.Fatalf("settings argument is invalid JSON: %v", err)
	}
	if len(top) != 1 {
		t.Fatalf("settings top-level keys = %v, want hooks only", top)
	}
	var settings struct {
		Hooks struct {
			PermissionRequest []struct {
				Matcher string `json:"matcher"`
				Hooks   []struct {
					Type    string `json:"type"`
					Command string `json:"command"`
					Timeout int    `json:"timeout"`
				} `json:"hooks"`
			} `json:"PermissionRequest"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal([]byte(settingsJSON), &settings); err != nil {
		t.Fatal(err)
	}
	entries := settings.Hooks.PermissionRequest
	if len(entries) != 1 || entries[0].Matcher != "^(mcp__breans__list_resources|mcp__breans__read_message|mcp__breans__read_attachment|mcp__breans__transcribe_audio|mcp__breans__rich_check)$" || len(entries[0].Hooks) != 1 {
		t.Fatalf("PermissionRequest hook = %#v", entries)
	}
	wantCommand := "exec /usr/bin/env -i '/opt/Breans Home/O'\\''Brien/hostworker' " + worksession.MCPReadApprovalCommand
	if got := entries[0].Hooks[0]; got.Type != "command" || got.Command != wantCommand || got.Timeout != 5 {
		t.Fatalf("hook = %#v, want fixed env-free command %q", got, wantCommand)
	}
	if got := flagValue(t, argv, "--allowedTools"); got != "mcp__breans__list_resources,mcp__breans__read_message,mcp__breans__read_attachment,mcp__breans__transcribe_audio,mcp__breans__rich_check,WebSearch" {
		t.Fatalf("READ allowedTools = %q", got)
	}
	if flagPresent(argv, "--mcp-config") != (flagValue(t, argv, "--mcp-config") == args.ProductMCPFile) {
		t.Fatalf("READ did not preserve the selected per-job MCP config: %v", argv)
	}
	if !slices.Contains(argv, "--session-id") || !slices.Contains(argv, args.NewNativeID) || flagValue(t, argv, "--model") != args.Model || flagValue(t, argv, "--effort") != args.Effort {
		t.Fatalf("READ dropped native/model settings: %v", argv)
	}
	if flagPresent(argv, "--allowedTools") && flagValue(t, argv, "--allowedTools") == "mcp__breans__*" {
		t.Fatalf("READ retained the broad MCP wildcard: %v", argv)
	}
	if launch.ToolTokenFile != "" {
		t.Fatalf("Claude launch unexpectedly created a Codex token file: %q", launch.ToolTokenFile)
	}
}

func TestLaunchClaudeProductMCPWriteAndWithoutProductKeepExistingArguments(t *testing.T) {
	t.Run("write keeps wildcard and has no read hook", func(t *testing.T) {
		l := realLauncher(t)
		args := launchArgs("claude", "")
		args.Profile = "write"
		args.ProductMCPFile = filepath.Join(t.TempDir(), "breans.json")
		launch, err := l.Launch(args, "/workspace", "/home", "")
		if err != nil {
			t.Fatal(err)
		}
		if got := flagValue(t, launch.Argv, "--permission-mode"); got != "acceptEdits" {
			t.Fatalf("WRITE permission mode = %q", got)
		}
		if got := flagValue(t, launch.Argv, "--allowedTools"); got != "mcp__breans__*,WebSearch" {
			t.Fatalf("WRITE allowedTools = %q", got)
		}
		if flagPresent(launch.Argv, "--settings") {
			t.Fatalf("WRITE unexpectedly added the READ approval hook: %v", launch.Argv)
		}
		if got := flagValue(t, launch.Argv, "--mcp-config"); got != args.ProductMCPFile {
			t.Fatalf("WRITE MCP config = %q", got)
		}
	})

	t.Run("without product MCP adds no related flags", func(t *testing.T) {
		l := realLauncher(t)
		args := launchArgs("claude", "")
		launch, err := l.Launch(args, "/workspace", "/home", "")
		if err != nil {
			t.Fatal(err)
		}
		for _, flag := range []string{"--settings", "--mcp-config", "--allowedTools"} {
			if flagPresent(launch.Argv, flag) {
				t.Fatalf("no-product launch unexpectedly contains %q: %v", flag, launch.Argv)
			}
		}
		if !slices.Contains(launch.Argv, "--permission-mode") || flagValue(t, launch.Argv, "--permission-mode") != "plan" {
			t.Fatalf("no-product READ permission mode changed: %v", launch.Argv)
		}
	})
}

func TestLaunchClaudeProductMCPReadRejectsUntrustedSelfPath(t *testing.T) {
	for _, self := range []string{"", "relative/hostworker"} {
		t.Run(self, func(t *testing.T) {
			l := realLauncher(t)
			l.Self = self
			args := launchArgs("claude", "")
			args.ProductMCPFile = filepath.Join(t.TempDir(), "breans.json")
			if _, err := l.Launch(args, "/workspace", "/home", ""); !errors.Is(err, worksession.ErrInvalid) {
				t.Fatalf("Launch with Self=%q error = %v, want ErrInvalid", self, err)
			}
		})
	}
}

func flagPresent(argv []string, name string) bool {
	return slices.Contains(argv, name)
}

func flagValue(t *testing.T, argv []string, name string) string {
	t.Helper()
	for i := range argv {
		if argv[i] == name {
			if i+1 >= len(argv) {
				t.Fatalf("flag %q has no value in %v", name, argv)
			}
			return argv[i+1]
		}
	}
	t.Fatalf("flag %q missing from %v", name, argv)
	return ""
}
