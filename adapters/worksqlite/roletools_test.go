package worksqlite_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/workrole"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

func TestRoleToolProvenanceSurvivesMigrationAndRegistration(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := dataDir(t)
	store := openStore(t, dir)
	registerSample(t, store)
	tool := testTool("/bin/echo {text}")
	byRole := map[string][]workrole.Tool{"editor": {tool}, "reviewer": {tool}}
	if err := store.ReplaceRoleTools(ctx, workID, byRole); err != nil {
		t.Fatal(err)
	}
	closeStore(t, store)
	path := filepath.Join(dir, "work.db")
	db, err := sql.Open("sqlite3", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	dropEngineerColumns(t, db)
	_, downgradeErr := db.ExecContext(ctx, `ALTER TABLE role_tools DROP COLUMN foreign_command; PRAGMA user_version = 77`)
	if err := db.Close(); err != nil || downgradeErr != nil {
		t.Fatalf("prepare the version 77 fixture: close = %v, downgrade = %v", err, downgradeErr)
	}
	store = openStore(t, dir)
	defer closeStore(t, store)
	if backup := schemaVersionOf(t, path+".v77.bak"); backup != 77 {
		t.Fatalf("pre-migration backup version = %d, want 77", backup)
	}
	read := func(role string) *bool {
		t.Helper()
		rows, err := store.RoleTools(ctx, workID, role)
		if err != nil || len(rows) != 1 || rows[0].Digest != tool.Fingerprint() {
			t.Fatalf("read %s: %+v, %v", role, rows, err)
		}
		return rows[0].Foreign
	}
	if got := read("reviewer"); got != nil {
		t.Fatalf("legacy row has a known provenance: %t", *got)
	}
	// An earlier program may lack commands Core withheld from it: the work waits for a fresh reading until Core has said who wrote them.
	if stale, err := store.StaleRoleTools(ctx, ""); err != nil || len(stale) != 1 || stale[0].WorkID != workID || stale[0].Revision == "" {
		t.Fatalf("works to read again after the update: %+v, %v", stale, err)
	}
	if err := store.SetRoleToolsStale(ctx, workID, false); err != nil {
		t.Fatal(err)
	}
	if stale, err := store.StaleRoleTools(ctx, workID); err != nil || len(stale) != 0 {
		t.Fatalf("a settled work is still listed: %+v, %v", stale, err)
	}
	if err := store.MarkRoleToolTrusted(ctx, workID, "reviewer", tool.Fingerprint()); err != nil {
		t.Fatal(err)
	}
	if got := read("reviewer"); got == nil || *got || read("editor") != nil {
		t.Fatal("resolving the legacy reviewer row affected the editor or failed to remember trust")
	}
	if err := store.ReplaceRoleTools(ctx, workID, byRole, workstate.RoleToolKey{RoleKey: "reviewer", Name: tool.Name}); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkRoleToolTrusted(ctx, workID, "reviewer", tool.Fingerprint()); err != nil {
		t.Fatal(err)
	}
	if foreign, trusted := read("reviewer"), read("editor"); foreign == nil || !*foreign || trusted == nil || *trusted {
		t.Fatal("a stale legacy lookup changed provenance set by a registration")
	}
	if err := store.ReplaceRoleTools(ctx, workID, byRole); err != nil {
		t.Fatal(err)
	}
	if got := read("reviewer"); got == nil || !*got {
		t.Fatal("registration without provenance from an older server cleared a known foreign command")
	}
	// An older server says nothing about the author: the row stays unknown, so consent is asked, and a known foreign command stays foreign.
	if err := store.ReplaceRoleTools(ctx, workID, byRole, workstate.RoleToolKey{RoleKey: "reviewer", Name: tool.Name, Unclassified: true},
		workstate.RoleToolKey{RoleKey: "editor", Name: tool.Name, Unclassified: true}); err != nil {
		t.Fatal(err)
	}
	if got := read("reviewer"); got == nil || !*got || read("editor") != nil {
		t.Fatal("a command the server did not classify became trusted or lost a known foreign mark")
	}
}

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
	if _, err := store.BeginToolCall(ctx, worksqlite.ToolCall{WorkID: workID, ExecutionRequestID: "ex-1", RoleKey: "implementer", ToolName: "telegram_send", Digest: "grant", Outcome: "telegram_authorized", Peer: "@anna", CalledAtMs: 5}); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordToolCall(ctx, workID, "ex-1", "implementer", "telegram_send", "old", "telegram_authorized", 6); err != nil {
		t.Fatal(err)
	}
	if _, err := store.BeginToolCall(ctx, worksqlite.ToolCall{WorkID: workID, ExecutionRequestID: "ex-1", RoleKey: "implementer", ToolName: "telegram_send", Digest: "long", Outcome: "telegram_authorized", Peer: strings.Repeat("я", 129), CalledAtMs: 7}); err == nil {
		t.Fatal("a peer above 256 bytes must be refused by the column")
	}
	calls, err := store.ToolCalls(ctx, workID)
	if err != nil || len(calls) != 2 || calls[0].Peer != "@anna" || calls[1].Peer != "" {
		t.Fatalf("calls %+v, err %v", calls, err)
	}
}
