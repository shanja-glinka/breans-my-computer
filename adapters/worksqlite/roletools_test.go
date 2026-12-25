package worksqlite_test

import (
	"context"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/workrole"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
)

func testTool(command string) workrole.Tool {
	return workrole.Tool{
		Name: "echo_text", Purpose: "Print a text.", WhenToUse: "When a text must be shown.", Command: command,
		Arguments: []workrole.ToolArgument{{Name: "text", Description: "The text.", Required: true}},
	}
}

// TestRoleToolsAreStoredWithTheDecisionOfTheOwnerByFingerprint (IMPL-070 B5a, D-129 item 3): the tools of the roles of a work are
// kept and replaced as a whole, the decision belongs to the owner and the exact fingerprint and not to a work, a refusal is
// remembered, and a changed command has no decision of its own (D-137).
func TestRoleToolsAreStoredWithTheDecisionOfTheOwnerByFingerprint(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	registerSample(t, store)
	owner := sampleState().Work.OwnerID

	tool := testTool("/bin/echo {text}")
	if err := store.ReplaceRoleTools(ctx, workID, map[string][]workrole.Tool{"implementer": {tool}}); err != nil {
		t.Fatal(err)
	}
	got, err := store.RoleTools(ctx, workID, "implementer")
	if err != nil || len(got) != 1 || got[0].State != worksqlite.ToolAllowed || got[0].Digest != tool.Fingerprint() || got[0].OwnerID != owner || got[0].Tool.Command != tool.Command {
		t.Fatalf("tools %+v, err %v", got, err)
	}
	if other, _ := store.RoleTools(ctx, workID, "reviewer"); len(other) != 0 {
		t.Fatalf("another role got %+v", other)
	}
	owners, err := store.ToolOwners(ctx, tool.Fingerprint())
	if err != nil || len(owners) != 1 || owners[0] != owner {
		t.Fatalf("owners %v, err %v", owners, err)
	}

	if err := store.DecideTool(ctx, owner, tool.Fingerprint(), true, 100); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.RoleTools(ctx, workID, ""); len(got) != 1 || got[0].State != worksqlite.ToolAllowed {
		t.Fatalf("after allow %+v", got)
	}
	// The decision survives a reopen of the database and replacing the tools with the same command.
	closeStore(t, store)
	store = openStore(t, dir)
	defer closeStore(t, store)
	if err := store.ReplaceRoleTools(ctx, workID, map[string][]workrole.Tool{"implementer": {tool}}); err != nil {
		t.Fatal(err)
	}
	if d, err := store.ToolDecision(ctx, owner, tool.Fingerprint()); err != nil || d != worksqlite.ToolAllowed {
		t.Fatalf("decision %q, err %v", d, err)
	}
	// A changed command is another fingerprint with no decision of its own, so it runs (D-137).
	changed := testTool("/bin/echo -n {text}")
	if err := store.ReplaceRoleTools(ctx, workID, map[string][]workrole.Tool{"implementer": {changed}}); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.RoleTools(ctx, workID, ""); len(got) != 1 || got[0].State != worksqlite.ToolAllowed || got[0].Digest == tool.Fingerprint() {
		t.Fatalf("a changed command is %+v", got)
	}
	// A refusal is remembered; the owner can allow it later; another owner's decision is another one.
	if err := store.DecideTool(ctx, owner, changed.Fingerprint(), false, 200); err != nil {
		t.Fatal(err)
	}
	if d, _ := store.ToolDecision(ctx, owner, changed.Fingerprint()); d != worksqlite.ToolRefused {
		t.Fatalf("decision %q, want refused", d)
	}
	if d, _ := store.ToolDecision(ctx, "someone-else", changed.Fingerprint()); d != worksqlite.ToolAllowed {
		t.Fatalf("another owner's decision %q", d)
	}
	if err := store.DecideTool(ctx, owner, changed.Fingerprint(), true, 300); err != nil {
		t.Fatal(err)
	}
	if d, _ := store.ToolDecision(ctx, owner, changed.Fingerprint()); d != worksqlite.ToolAllowed {
		t.Fatalf("decision %q, want allowed", d)
	}
	// An empty set clears the tools of the work.
	if err := store.ReplaceRoleTools(ctx, workID, nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.RoleTools(ctx, workID, ""); len(got) != 0 {
		t.Fatalf("cleared tools remain: %+v", got)
	}
}

// TestRoleToolsRefuseATool​ThatBreaksTheRules: a tool with a shell construction is not stored, and a stored row that no longer fits
// its fingerprint is not read.
func TestRoleToolsRefuseAToolThatBreaksTheRules(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openStore(t, dataDir(t))
	defer closeStore(t, store)
	if err := store.ReplaceRoleTools(ctx, workID, map[string][]workrole.Tool{"r": {testTool("/bin/echo {text}; rm x")}}); err == nil {
		t.Fatal("a command with a shell construction was stored")
	}
	if got, _ := store.RoleTools(ctx, workID, ""); len(got) != 0 {
		t.Fatalf("a refused set left %+v", got)
	}
}

// TestToolCallsKeepTheFactAndNeverTheOutput: the record names the tool and the outcome, nothing of the arguments.
func TestToolCallsKeepTheFactAndNeverTheOutput(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openStore(t, dataDir(t))
	defer closeStore(t, store)
	if err := store.RecordToolCall(ctx, workID, "ex-1", "implementer", "echo_text", "abc", "ok", 5); err != nil {
		t.Fatal(err)
	}
	calls, err := store.ToolCalls(ctx, workID)
	if err != nil || len(calls) != 1 || calls[0].ToolName != "echo_text" || calls[0].Outcome != "ok" || strings.Contains(calls[0].Outcome, " ") {
		t.Fatalf("calls %+v, err %v", calls, err)
	}
}

// TestAToolWithNoDecisionRunsUntilTheOwnerRefusesIt (D-137): a tool the owner has not decided on is allowed, a stored refusal
// blocks it, and an allow after the refusal removes the refusal.
func TestAToolWithNoDecisionRunsUntilTheOwnerRefusesIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openStore(t, dataDir(t))
	defer closeStore(t, store)
	registerSample(t, store)
	owner := sampleState().Work.OwnerID
	tool := testTool("/bin/echo {text}")
	if err := store.ReplaceRoleTools(ctx, workID, map[string][]workrole.Tool{"implementer": {tool}}); err != nil {
		t.Fatal(err)
	}
	decision := func() string {
		t.Helper()
		d, err := store.ToolDecision(ctx, owner, tool.Fingerprint())
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	if d := decision(); d != worksqlite.ToolAllowed {
		t.Fatalf("no decision: %q, want allowed", d)
	}
	if got, _ := store.RoleTools(ctx, workID, "implementer"); len(got) != 1 || got[0].State != worksqlite.ToolAllowed {
		t.Fatalf("listing with no decision: %+v", got)
	}
	if err := store.DecideTool(ctx, owner, tool.Fingerprint(), false, 100); err != nil {
		t.Fatal(err)
	}
	if d := decision(); d != worksqlite.ToolRefused {
		t.Fatalf("after refuse: %q, want refused", d)
	}
	if got, _ := store.RoleTools(ctx, workID, "implementer"); len(got) != 1 || got[0].State != worksqlite.ToolRefused {
		t.Fatalf("listing after refuse: %+v", got)
	}
	if err := store.DecideTool(ctx, owner, tool.Fingerprint(), true, 200); err != nil {
		t.Fatal(err)
	}
	if d := decision(); d != worksqlite.ToolAllowed {
		t.Fatalf("after allow: %q, want allowed", d)
	}
}

// TestAnApprovalFollowsTheRenamedCommandOfTheSameTool (IMPL-084, D-191): a tool whose command only changed its program name keeps the
// decision the owner made on the earlier command, with its time; the copy repeats without overwriting a decision made on the new
// command; a tool whose command changed in more than its name copies nothing.
func TestAnApprovalFollowsTheRenamedCommandOfTheSameTool(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	defer closeStore(t, store)
	registerSample(t, store)
	owner := sampleState().Work.OwnerID

	before := testTool("agent-threads echo {text}")
	if err := store.DecideTool(ctx, owner, before.Fingerprint(), true, 100); err != nil {
		t.Fatal(err)
	}
	after := testTool("breans echo {text}")
	if err := store.ReplaceRoleTools(ctx, workID, map[string][]workrole.Tool{"implementer": {after}}); err != nil {
		t.Fatal(err)
	}
	if d, err := store.ToolDecision(ctx, owner, after.Fingerprint()); err != nil || d != worksqlite.ToolAllowed {
		t.Fatalf("renamed decision %q, err %v", d, err)
	}
	if n := countRows(t, dir, "SELECT COUNT(*) FROM role_tool_allowances WHERE decision = 'allowed' AND decided_at_ms = 100"); n != 2 {
		t.Fatalf("allowed rows at the time of the decision = %d, want the decision and its copy", n)
	}

	refusedBefore := testTool("agent-threads echo -n {text}")
	if err := store.DecideTool(ctx, owner, refusedBefore.Fingerprint(), false, 200); err != nil {
		t.Fatal(err)
	}
	refusedAfter := testTool("breans echo -n {text}")
	if err := store.ReplaceRoleTools(ctx, workID, map[string][]workrole.Tool{"implementer": {refusedAfter}}); err != nil {
		t.Fatal(err)
	}
	if d, _ := store.ToolDecision(ctx, owner, refusedAfter.Fingerprint()); d != worksqlite.ToolRefused {
		t.Fatalf("copied refusal is %q, want refused", d)
	}
	if n := countRows(t, dir, "SELECT COUNT(*) FROM role_tool_allowances"); n != 4 {
		t.Fatalf("rows = %d, want 4", n)
	}

	// The owner refuses the renamed command later; a repeated registration does not bring the old allowance back.
	if err := store.DecideTool(ctx, owner, after.Fingerprint(), false, 300); err != nil {
		t.Fatal(err)
	}
	if err := store.ReplaceRoleTools(ctx, workID, map[string][]workrole.Tool{"implementer": {after}}); err != nil {
		t.Fatal(err)
	}
	if d, _ := store.ToolDecision(ctx, owner, after.Fingerprint()); d != worksqlite.ToolRefused {
		t.Fatalf("a repeated copy overwrote the owner's decision: %q", d)
	}
	if n := countRows(t, dir, "SELECT COUNT(*) FROM role_tool_allowances"); n != 4 {
		t.Fatalf("rows after a repeat = %d, want 4", n)
	}

	// A command changed in more than its name has no earlier decision, so nothing is copied for it.
	changed := testTool("breans echo -n {text} --loud")
	if err := store.ReplaceRoleTools(ctx, workID, map[string][]workrole.Tool{"implementer": {changed}}); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, dir, "SELECT COUNT(*) FROM role_tool_allowances"); n != 4 {
		t.Fatalf("a changed command copied a decision: rows = %d, want 4", n)
	}
}

// TestToolCallsKeepThePeerOfAGrantFromTheCall: a grant keeps the recipient it names from the moment it is recorded; a call recorded without one
// keeps none, and a recipient above the column bound is refused.
func TestToolCallsKeepThePeerOfAGrantFromTheCall(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openStore(t, dataDir(t))
	defer closeStore(t, store)
	if err := store.RecordToolCallWithPeer(ctx, workID, "ex-1", "implementer", "telegram_send", "grant", "telegram_authorized", "@anna", 5); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordToolCall(ctx, workID, "ex-1", "implementer", "telegram_send", "old", "telegram_authorized", 6); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordToolCallWithPeer(ctx, workID, "ex-1", "implementer", "telegram_send", "long", "telegram_authorized", strings.Repeat("я", 129), 7); err == nil {
		t.Fatal("a peer above 256 bytes must be refused by the column")
	}
	calls, err := store.ToolCalls(ctx, workID)
	if err != nil || len(calls) != 2 || calls[0].Peer != "@anna" || calls[1].Peer != "" {
		t.Fatalf("calls %+v, err %v", calls, err)
	}
}
