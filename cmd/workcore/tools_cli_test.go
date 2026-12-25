package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/workapi"
)

// toolsAssembly is the development assembly whose executor role carries one tool.
type toolsAssembly struct{ staticAssembly }

func (a toolsAssembly) Assembly(ctx context.Context, workID, revision string) (workbridgev1.AssemblyResponse, error) {
	resp, err := a.staticAssembly.Assembly(ctx, workID, revision)
	if err != nil {
		return resp, err
	}
	resp.Roles[1].Tools = []workbridgev1.AssemblyRoleTool{{
		Name: "echo_text", Purpose: "Print a text.", WhenToUse: "When a text must be shown.", Command: "/bin/echo {text}", ChangesState: true,
		Arguments: []workbridgev1.AssemblyRoleToolArgument{{Name: "text", Description: "The text.", Required: true}},
	}}
	return resp, nil
}

func toolsOf(t *testing.T, stdout string) []workapi.ToolRow {
	t.Helper()
	var got struct {
		Tools []workapi.ToolRow `json:"tools"`
	}
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatalf("tools answer %q: %v", stdout, err)
	}
	return got.Tools
}

// TestToolsCommandListsAndDecidesOnTheComputer (IMPL-070 B5a, D-129 item 3): the tools of the roles a registration carried are
// listed with their exact command and state, `tools allow` and `tools refuse` record the decision of the owner on this computer
// by fingerprint or its prefix, and a fingerprint that names no tool, and a wrong usage, change nothing.
func TestToolsCommandListsAndDecidesOnTheComputer(t *testing.T) {
	rig := startCore(t, toolsAssembly{})
	if code, out, errOut := runCLI(t, "register", "--assembly", "asm-1", "--work", "w1", "--owner", "owner", "--workspace", "proj", "--command-id", "r1"); code != exitOK {
		t.Fatalf("register: exit %d, %q %q", code, out, errOut)
	}
	code, out, errOut := runCLI(t, "tools", "list")
	rows := toolsOf(t, out)
	if code != exitOK || len(rows) != 1 || rows[0].WorkID != "w1" || rows[0].Role != "executor" || rows[0].Name != "echo_text" || rows[0].Command != "/bin/echo {text}" || !rows[0].ChangesState || rows[0].State != "allowed" || len(rows[0].Digest) != 64 {
		t.Fatalf("list: exit %d, %q %q", code, out, errOut)
	}
	digest := rows[0].Digest
	if code, out, _ := runCLI(t, "tools", "list", "--work", "other"); code != exitOK || len(toolsOf(t, out)) != 0 {
		t.Fatalf("list of another work: %d %q", code, out)
	}
	if code, _, errOut := runCLI(t, "tools", "allow", "deadbeefdeadbeef"); code != exitRefused || !strings.Contains(errOut, "fingerprint") {
		t.Fatalf("a fingerprint that names no tool: exit %d, %q", code, errOut)
	}
	if code, _, _ := runCLI(t, "tools", "allow", digest[:4]); code != exitRefused {
		t.Fatalf("a prefix that is too short: exit %d", code)
	}
	if code, out, errOut := runCLI(t, "tools", "allow", digest[:12]); code != exitOK || !strings.Contains(out, digest) || !strings.Contains(out, "allowed") {
		t.Fatalf("allow: exit %d, %q %q", code, out, errOut)
	}
	if d, err := rig.store.ToolDecision(context.Background(), "owner", digest); err != nil || d != "allowed" {
		t.Fatalf("stored decision %q, %v", d, err)
	}
	if _, out, _ := runCLI(t, "tools", "list", "--work", "w1"); toolsOf(t, out)[0].State != "allowed" {
		t.Fatalf("after allow: %q", out)
	}
	if code, _, errOut := runCLI(t, "tools", "refuse", digest); code != exitOK {
		t.Fatalf("refuse: exit %d, %q", code, errOut)
	}
	if _, out, _ := runCLI(t, "tools", "list"); toolsOf(t, out)[0].State != "refused" {
		t.Fatalf("after refuse: %q", out)
	}
	for _, args := range [][]string{{"tools"}, {"tools", "other"}, {"tools", "allow"}, {"tools", "list", "x"}, {"tools", "allow", "abcdefgh", "--work", "w1"}} {
		if code, _, _ := runCLI(t, args...); code != exitUsage {
			t.Fatalf("%v: exit %d, want usage", args, code)
		}
	}
}
