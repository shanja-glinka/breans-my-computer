package worksession_test

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksession"
)

// productClaudeStart is a Claude start with the product tools of a listener and no profile (IMPL-059 D18).
func productClaudeStart(mode string) ws1.StartArgs {
	return ws1.StartArgs{
		SessionID: "s1", Key: launchKey, Executor: "claude", Task: "проверь", Profile: mode,
		ProductMCPAddress: workerListen, ProductMCPToken: workerToken,
	}
}

// TestIsolatedClaudeProductSessionNamesTheRootMCPFileAndWritesNoTokenFileHome: on a shared host the product declaration of a
// Claude session goes into the root-written profile folder. argv names that file, the bytes carry the session token, and
// nothing with the token is written into the agent-writable home.
func TestIsolatedClaudeProductSessionNamesTheRootMCPFileAndWritesNoTokenFileHome(t *testing.T) {
	l := newWorkerLayout(t)
	launch, err := isolatedLauncher(t).Launch(productClaudeStart(orch.WorkProfileWrite), l.dir, l.home, "")
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	mcpAt := argvIndex(launch.Argv, "--mcp-config")
	if mcpAt < 0 || mcpAt+1 >= len(launch.Argv) || launch.Argv[mcpAt+1] != orch.ProfileMCPPath(l.root) {
		t.Fatalf("--mcp-config does not name the root profile/mcp.json: %v", launch.Argv)
	}
	if slices.Contains(launch.Argv, filepath.Join(l.home, ".breans-work-mcp.json")) || strings.Contains(strings.Join(launch.Argv, " "), "breans-work-mcp") {
		t.Fatalf("argv names a product file in the home: %v", launch.Argv)
	}
	if !strings.Contains(string(launch.ProfileMCP), `"breans"`) || !strings.Contains(string(launch.ProfileMCP), workerToken) {
		t.Fatalf("the root MCP file does not carry the product declaration: %s", launch.ProfileMCP)
	}
	if len(launch.ProfileSettings) == 0 {
		t.Fatal("the root settings file is missing: the verb installs settings and MCP file together")
	}
	if matches, _ := filepath.Glob(filepath.Join(l.home, "*mcp*")); len(matches) != 0 {
		t.Fatalf("product MCP configuration written into the session home: %v", matches)
	}
}

// TestPersonalClaudeArgvKeepsTheHomeFile is the regression for the owner's own machine: a personal launch names the home file
// and its arguments are exactly those of before D18, for a write session and for a read session.
func TestPersonalClaudeArgvKeepsTheHomeFile(t *testing.T) {
	home := t.TempDir()
	file := filepath.Join(home, ".breans-work-mcp.json")
	const self = "/opt/threads/hostworker"
	l := worksession.Launcher{Real: true, Personal: true, Self: self, Claude: "/opt/claude", Briefs: t.TempDir()}

	write := productClaudeStart(orch.WorkProfileWrite)
	write.ProductMCPFile = file
	launch, err := l.Launch(write, t.TempDir(), home, "")
	if err != nil {
		t.Fatalf("Launch write: %v", err)
	}
	base := []string{"/opt/claude", "--permission-mode", "acceptEdits", "--strict-mcp-config", "--mcp-config", file, "--allowedTools", "mcp__breans__*,WebSearch"}
	if want := worksession.AgentShellArgv(self, base); !slices.Equal(launch.Argv, want) || launch.ProfileMCP != nil || launch.ProfileSettings != nil {
		t.Fatalf("personal write argv = %q; want %q", launch.Argv, want)
	}

	read := productClaudeStart(orch.WorkProfileRead)
	read.ProductMCPFile = file
	launch, err = l.Launch(read, t.TempDir(), home, "")
	if err != nil {
		t.Fatalf("Launch read: %v", err)
	}
	// The read hook is inline in argv on a personal machine; the tail is the home file and the read allow-list.
	i := argvIndex(launch.Argv, "--settings")
	tail := []string{"--mcp-config", file, "--allowedTools", "mcp__breans__list_resources,mcp__breans__read_message,mcp__breans__read_attachment,mcp__breans__transcribe_audio,mcp__breans__rich_check,WebSearch"}
	if i < 0 || i+2 >= len(launch.Argv) || !strings.Contains(launch.Argv[i+1], "PermissionRequest") || !slices.Equal(launch.Argv[i+2:], tail) || !slices.Contains(launch.Argv, "plan") {
		t.Fatalf("personal read argv lost its inline hook or tail: %v", launch.Argv)
	}
	if launch.ProfileSettings != nil || launch.ProfileMCP != nil {
		t.Fatal("a personal launch carries root profile files")
	}
}

// TestIsolatedClaudeWithoutProductToolsStillInstallsItsRootProfile: a tool-setup failure starts the CLI with the root profile
// all the same: settings, an empty MCP file, argv naming both, and no product tool allowed (IMPL-059 D18).
func TestIsolatedClaudeWithoutProductToolsStillInstallsItsRootProfile(t *testing.T) {
	l := newWorkerLayout(t)
	start := productClaudeStart(orch.WorkProfileWrite)
	start.ProductMCPAddress, start.ProductMCPToken = "", ""
	launch, err := isolatedLauncher(t).Launch(start, l.dir, l.home, "")
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	settingsAt, mcpAt := argvIndex(launch.Argv, "--settings"), argvIndex(launch.Argv, "--mcp-config")
	if settingsAt < 0 || settingsAt+1 >= len(launch.Argv) || launch.Argv[settingsAt+1] != orch.ProfileSettingsPath(l.root) ||
		mcpAt < 0 || mcpAt+1 >= len(launch.Argv) || launch.Argv[mcpAt+1] != orch.ProfileMCPPath(l.root) {
		t.Fatalf("argv does not name the root profile files: %v", launch.Argv)
	}
	if slices.Contains(launch.Argv, "--allowedTools") || string(launch.ProfileMCP) != `{"mcpServers":{}}` || len(launch.ProfileSettings) == 0 {
		t.Fatalf("no-tools profile = mcp %q, settings %d bytes, allow-list %v", launch.ProfileMCP, len(launch.ProfileSettings), slices.Contains(launch.Argv, "--allowedTools"))
	}
}
