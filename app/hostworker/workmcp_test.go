package hostworker

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
)

// TestMCPHelper is a stdio MCP server run by the tests below through the test binary itself: it answers initialize and a
// paged tools/list with the tools in MCP_TOOLS, and nothing else.
func TestMCPHelper(_ *testing.T) {
	tools := os.Getenv("MCP_TOOLS")
	if os.Getenv("GO_WANT_MCP_HELPER") != "1" {
		return
	}
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 1<<20), 1<<20)
	for in.Scan() {
		var req struct {
			ID     *int           `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		if json.Unmarshal(in.Bytes(), &req) != nil || req.ID == nil {
			continue
		}
		var result any
		switch req.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": map[string]any{"name": "fake", "version": "1"}}
		case "tools/list":
			names := strings.Fields(tools)
			page := []map[string]any{}
			next := ""
			if req.Params["cursor"] == nil && len(names) > 1 {
				names, next = names[:1], "more"
			} else if req.Params["cursor"] != nil {
				names = names[1:]
			}
			for _, n := range names {
				page = append(page, map[string]any{"name": n})
			}
			result = map[string]any{"tools": page, "nextCursor": next}
		}
		out, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": *req.ID, "result": result})
		_, _ = os.Stdout.Write(append(out, '\n'))
	}
	os.Exit(0)
}

func helperServer(tools string) orch.WorkMCP {
	return orch.WorkMCP{Name: "devops", Command: os.Args[0], Args: []string{"-test.run=TestMCPHelper"}, Env: []string{"GO_WANT_MCP_HELPER=1", "MCP_TOOLS=" + tools, "DEVOPS_TOKEN=tok-xyz"}}
}

func TestListWorkMCPToolsReadsTheRealToolList(t *testing.T) {
	t.Parallel()
	got, err := ListWorkMCPTools(t.Context(), helperServer("pm2_list pm2_logs remediation_execute"))
	if err != nil || !slices.Equal(got, []string{"pm2_list", "pm2_logs", "remediation_execute"}) {
		t.Fatalf("tools %v, err %v", got, err)
	}
	if _, err := ListWorkMCPTools(t.Context(), orch.WorkMCP{Name: "x", Command: "/nonexistent/server"}); err == nil {
		t.Fatal("a server that does not start was listed")
	}
}

// listed are the MCP capabilities of an executor that holds none yet.
func (f *workFixture) listed(executor string) []string {
	out, _ := f.w.mcpCapabilities(context.Background(), executor, workCapState{}, true)
	return out
}

// A server that did not answer in time takes no tool from the roles that have it, and is asked again without the folders.
func TestAListingThatBrokeOffIsOwed(t *testing.T) {
	t.Parallel()
	f := newWorkFixture(t)
	f.w.cfg.Personal, f.w.cfg.Work.MCP = true, []orch.WorkMCP{{Name: "devops", Command: "/bin/s"}}
	tools, late := []string{"pm2.list"}, error(nil)
	f.w.cfg.Work.ListTools = func(context.Context, orch.WorkMCP) ([]string, error) { return tools, late }
	f.w.Probe(t.Context())
	want := []string{"workspace.read", "workspace.write", "mcp:devops:pm2.list"}
	if got := f.folderCaps(); !slices.Equal(got, want) || f.w.owesProbes() {
		t.Fatalf("at the start: %v, owed %t", got, f.w.owesProbes())
	}
	late = context.DeadlineExceeded
	f.w.Probe(t.Context())
	if got := f.folderCaps(); !slices.Equal(got, want) || !f.w.owesProbes() {
		t.Fatalf("after a listing that broke off: %v, owed %t", got, f.w.owesProbes())
	}
	probes := f.exec.probes.Load()
	tools, late = []string{"docker.logs"}, nil
	f.w.retryBrokenOff(t.Context())
	if got := f.folderCaps(); !slices.Equal(got, []string{"workspace.read", "workspace.write", "mcp:devops:docker.logs"}) || f.w.owesProbes() || f.exec.probes.Load() != probes {
		t.Fatalf("after the retry: %v, owed %t, folder probes %d", got, f.w.owesProbes(), f.exec.probes.Load()-probes)
	}
}

func TestMCPCapabilitiesFollowTheServerAndNeverIncludeAnAction(t *testing.T) {
	t.Parallel()
	f := newWorkFixture(t)
	f.w.cfg.Work.MCP = []orch.WorkMCP{helperServer("")}
	f.w.cfg.Work.ListTools = func(_ context.Context, _ orch.WorkMCP) ([]string, error) {
		return []string{"pm2.list", "docker.logs", "remediation.execute", "remediation_execute", "ops.exec", "postgres.query", "pm2.restart", "unknown_tool"}, nil
	}
	got := f.listed("codex")
	want := []string{"mcp:devops:docker.logs", "mcp:devops:pm2.list"}
	if !slices.Equal(got, want) {
		t.Fatalf("announced %v, want exactly the catalogue tools the server has: %v", got, want)
	}
	for _, c := range got {
		if strings.Contains(c, "remediation") || strings.Contains(c, "restart") || strings.Contains(c, "exec") {
			t.Fatalf("an action was announced: %s", c)
		}
	}
	// A tool in the catalogue that the real server does not have is not announced (the list is the server's, not the config's).
	f.w.cfg.Work.ListTools = func(context.Context, orch.WorkMCP) ([]string, error) { return []string{"pm2.list"}, nil }
	if got := f.listed("codex"); !slices.Equal(got, []string{"mcp:devops:pm2.list"}) {
		t.Fatalf("announced %v", got)
	}
	// A server that cannot be listed announces nothing.
	f.w.cfg.Work.ListTools = func(context.Context, orch.WorkMCP) ([]string, error) { return nil, context.DeadlineExceeded }
	if got := f.listed("codex"); got != nil {
		t.Fatalf("announced %v", got)
	}
}

func TestGrantedMCPNeverGrantsAnActionOrAnUnknownServer(t *testing.T) {
	t.Parallel()
	f := newWorkFixture(t)
	f.w.cfg.Work.MCP = []orch.WorkMCP{{Name: "devops", Command: "/bin/true"}}
	if got, ok := f.w.grantedMCP([]string{"workspace.read", "mcp:devops:pm2.list", "mcp:devops:docker.logs"}); !ok || len(got) != 1 || !slices.Equal(got[0].Tools, []string{"docker.logs", "pm2.list"}) {
		t.Fatalf("granted %+v ok %v", got, ok)
	}
	for _, bad := range []string{"mcp:devops:remediation_execute", "mcp:devops:remediation.execute", "mcp:devops:pm2.restart", "mcp:devops:postgres.query", "mcp:other:pm2.list", "mcp:devops"} {
		if _, ok := f.w.grantedMCP([]string{bad}); ok {
			t.Errorf("%s was granted", bad)
		}
	}
	f.w.cfg.Work.MCP = nil
	if _, ok := f.w.grantedMCP([]string{"mcp:devops:pm2.list"}); ok {
		t.Error("a server that is not in the host's definition file was granted")
	}
}

func TestAFolderlessMCPGrantBuildsAProfileWithoutAFolder(t *testing.T) {
	t.Parallel()
	f := newWorkFixture(t)
	f.w.cfg.Work.MCP = []orch.WorkMCP{{Name: "devops", Command: "/bin/true", Env: []string{"DEVOPS_TOKEN=tok"}}}
	f.w.cfg.Work.ListTools = func(context.Context, orch.WorkMCP) ([]string, error) { return []string{"pm2.list"}, nil }
	f.w.Probe(context.Background())
	f.env.Authority.WorkspaceMode, f.env.Authority.GrantedCapabilities = "none", []string{"mcp:devops:pm2.list"}
	ws, pin, code := f.run(t)
	if code != "" || ws == nil || pin != nil || ws.Mode != "none" || ws.Folder != "" || ws.Validate() != nil || len(ws.MCP) != 1 || !slices.Equal(ws.MCP[0].Tools, []string{"pm2.list"}) {
		t.Fatalf("profile %+v pin %v code %q", ws, pin, code)
	}
	if len(f.source.asks) != 0 {
		t.Fatal("the work core was asked for a folder of a folderless run")
	}
	// Without the MCP announcement the same grant is not satisfiable.
	f.w.cfg.Work.ListTools = func(context.Context, orch.WorkMCP) ([]string, error) { return nil, nil }
	f.w.Probe(context.Background())
	if ws, _, code := f.run(t); ws != nil || code != codeCapabilityMissing {
		t.Fatalf("a missing tool started: %v %q", ws, code)
	}
}

func TestLoadWorkMCPIsStrict(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	env := map[string]string{"DEVOPS_TOKEN": "tok"}
	getenv := func(n string) (string, bool) { v, ok := env[n]; return v, ok }
	write := func(content string) string {
		p := filepath.Join(dir, "m.json")
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	if got, err := LoadWorkMCP(filepath.Join(dir, "absent.json"), getenv); err != nil || got != nil {
		t.Fatalf("an absent file: %v %v", got, err)
	}
	got, err := LoadWorkMCP(write(`{"servers":[{"name":"devops","command":"/usr/local/bin/devops-mcp","args":["--stdio"],"env":["DEVOPS_TOKEN"]}]}`), getenv)
	if err != nil || len(got) != 1 || got[0].Env[0] != "DEVOPS_TOKEN=tok" {
		t.Fatalf("%+v %v", got, err)
	}
	for name, content := range map[string]string{
		"relative command":    `{"servers":[{"name":"devops","command":"devops-mcp"}]}`,
		"unclean command":     `{"servers":[{"name":"devops","command":"/usr/local/../bin/x"}]}`,
		"bad name":            `{"servers":[{"name":"De Vops","command":"/bin/x"}]}`,
		"duplicate":           `{"servers":[{"name":"a","command":"/bin/x"},{"name":"a","command":"/bin/y"}]}`,
		"unset env":           `{"servers":[{"name":"a","command":"/bin/x","env":["MISSING"]}]}`,
		"env name":            `{"servers":[{"name":"a","command":"/bin/x","env":["lower"]}]}`,
		"secret value inline": `{"servers":[{"name":"a","command":"/bin/x","token":"sekret"}]}`,
		"not json":            `servers`,
	} {
		if _, err := LoadWorkMCP(write(content), getenv); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestToolsThatShareTheCLIsSpellingAreNeverAnnounced(t *testing.T) {
	f := newWorkFixture(t)
	f.w.cfg.Work.MCP = []orch.WorkMCP{{Name: "devops", Command: "/bin/s"}}
	f.w.cfg.Work.ListTools = func(context.Context, orch.WorkMCP) ([]string, error) {
		// "pm2.list" and "pm2_list" are one name to the CLI; docker.logs has no twin.
		return []string{"pm2.list", "pm2_list", "docker.logs"}, nil
	}
	if got := f.listed("claude"); !slices.Equal(got, []string{"mcp:devops:docker.logs"}) {
		t.Fatalf("announced %v", got)
	}
}
