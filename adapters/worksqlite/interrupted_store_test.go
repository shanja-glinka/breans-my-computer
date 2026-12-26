package worksqlite_test

import (
	"database/sql"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

func TestTheFactsOfACutOffTurnSurviveARestart(t *testing.T) {
	ctx, dir := t.Context(), filepath.Join(t.TempDir(), "data")
	store := openStore(t, dir)
	if _, _, err := store.Apply(ctx, workID, "seed", "fp", func(work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return sampleState(), sampleEvents(), sampleOutgoing(), nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordToolCall(ctx, workID, "ex-0", "implementer", "publish", "d", "ok", 1); err != nil {
		t.Fatal(err)
	}
	closeStore(t, store)
	db, err := sql.Open("sqlite3", filepath.Join(dir, "work.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `ALTER TABLE role_tool_calls DROP COLUMN external; ALTER TABLE items DROP COLUMN merge_of; ALTER TABLE items DROP COLUMN merge_pin; `+dropProjectConditionsSQL+` ALTER TABLE items DROP COLUMN part_return; ALTER TABLE attempts DROP COLUMN idle_limit; ALTER TABLE attempts DROP COLUMN reconciled_outcome; PRAGMA user_version = 80`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	store = openStore(t, dir)
	pin := &work.ProjectMerge{VerifierItemID: "v", ResourceGeneration: 3, PartHead: "a", OtherHead: "b", Files: []string{"a.txt", "имя.txt"}}
	var item, attempt string
	if _, _, err := store.Apply(ctx, workID, "cut", "fp", func(st work.State) (work.State, []work.Event, []work.Outgoing, error) {
		next := st
		next.Items, next.Attempts = slices.Clone(st.Items), slices.Clone(st.Attempts)
		next.Items[0].MergeOf, next.Items[0].Merge = "part", pin
		next.Attempts[0].IdleLimit, next.Attempts[0].ReconciledOutcome = true, work.OutcomeLimited
		item, attempt = next.Items[0].ID, next.Attempts[0].ID
		return next, nil, nil, nil
	}); err != nil {
		t.Fatal(err)
	}
	id, err := store.BeginToolCall(ctx, workstate.ToolCall{WorkID: workID, ExecutionRequestID: "ex-1", RoleKey: "implementer", ToolName: "publish", Digest: "d", Outcome: workstate.ToolStarted, External: true})
	if err != nil {
		t.Fatal(err)
	}
	closeStore(t, store)
	store = openStore(t, dir)
	defer closeStore(t, store)
	st, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	if it, _ := st.Item(item); it.MergeOf != "part" || !reflect.DeepEqual(it.Merge, pin) {
		t.Fatalf("the merge of the task is lost: %+v", it)
	}
	for _, a := range st.Attempts {
		if a.ID == attempt && (!a.IdleLimit || a.ReconciledOutcome != work.OutcomeLimited) {
			t.Fatalf("the word of the owner is lost: %+v", a)
		}
	}
	calls, err := store.ToolCalls(ctx, workID)
	if err != nil || len(calls) != 2 || !calls[0].External || !calls[1].External || calls[1].Outcome != workstate.ToolStarted {
		t.Fatalf("calls after the restart: %+v, %v", calls, err)
	}
	if err := store.EndToolCall(ctx, id, "ok"); err != nil {
		t.Fatal(err)
	}
	if err := store.EndToolCall(ctx, id, "exit_failed"); err == nil {
		t.Fatal("the end of a call was written twice")
	}
}
