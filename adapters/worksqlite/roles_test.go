package worksqlite_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// roleState returns a registered state that uses every field IMPL-067 B4 added: roles, a default role, the role
// policy, the review rounds, the role and review links of items, a wait detail, the raw output and the snapshot of
// attempts.
func roleState() work.State {
	st := sampleState()
	st.Work.Participants = []work.Participant{
		{ID: "p1", AgentID: "agent-1", Roles: []string{"lead", "worker"}, DefaultRole: "lead"},
		{ID: "p2", AgentID: "agent-2", Roles: []string{"reviewer"}, DefaultRole: "reviewer"},
	}
	st.Work.Roles = []work.RoleSpec{{Key: "worker", ReviewBy: "reviewer"}, {Key: "reviewer"}, {Key: "lead", Duty: true}}
	st.Work.Limits.MaxReviewRounds = 3
	st.Items[0].Role = "worker"
	st.Items[1].Role = "reviewer"
	st.Items[1].ReviewOf = "i1"
	st.Items[2].Role = "worker"
	st.Items[2].FixOf = "i1"
	st.Items[2].WaitDetail = work.WaitDetailReviewExhausted
	st.Attempts[0].Snapshot = work.Snapshot{ConfigRevision: "rev-7", Role: "worker", Schema: true, Context: strings.Repeat("c", 60<<10)}
	st.Attempts[1].RawOutput = "not json"
	st.Attempts[1].Snapshot = work.Snapshot{ConfigRevision: "rev-7", Role: "worker", Schema: true, Context: "## Goal\nfirst goal\n"}
	st.Attempts[2].Snapshot = work.Snapshot{ConfigRevision: "rev-7", Development: true}
	return st
}

// TestRolesRoundTripKeepsEveryField stores a state with all the B4 fields and reads it back, also after a reopen.
func TestRolesRoundTripKeepsEveryField(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	want := roleState()
	want.Work.Roles[0].DevelopmentStep = work.DevelopmentBuild
	if _, _, err := store.Apply(ctx, workID, "cmd-1", "fp-1", fixedTransition(want, sampleEvents(), sampleOutgoing())); err != nil {
		t.Fatalf("apply: %v", err)
	}
	loaded, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if !reflect.DeepEqual(loaded, want) {
		t.Fatalf("load returned %+v, want %+v", loaded, want)
	}
	snap, ok := loaded.AttemptSnapshot("ex-1")
	if !ok || len(snap.Context) != 60<<10 || !snap.Schema {
		t.Fatalf("snapshot of ex-1 = %d bytes, schema %v, found %v", len(snap.Context), snap.Schema, ok)
	}
	closeStore(t, store)

	reopened := openStore(t, dir)
	defer closeStore(t, reopened)
	again, err := reopened.Load(ctx, workID)
	if err != nil {
		t.Fatalf("load after reopen: %v", err)
	}
	if !reflect.DeepEqual(again, want) {
		t.Fatalf("reload after reopen returned %+v, want %+v", again, want)
	}
}

// TestChangedRolesReplaceTheirRows re-applies a state whose roles and role policy changed and checks that the old rows
// are gone, so a participant never keeps a role it no longer holds.
func TestChangedRolesReplaceTheirRows(t *testing.T) {
	ctx := context.Background()
	store := openStore(t, dataDir(t))
	defer closeStore(t, store)
	first := roleState()
	if _, _, err := store.Apply(ctx, workID, "cmd-1", "fp-1", fixedTransition(first, sampleEvents(), sampleOutgoing())); err != nil {
		t.Fatal(err)
	}
	second := roleState()
	second.Work.Participants[0].Roles = []string{"worker"}
	second.Work.Participants[0].DefaultRole = "worker"
	second.Work.Roles = []work.RoleSpec{{Key: "worker"}}
	second.Work.Limits.MaxReviewRounds = 0
	second.NextSeq = 13
	events := []work.Event{{Seq: 12, Kind: work.EventItemAssigned, ItemID: "i1", CommandRef: "cmd-2", Origin: threadcore.OriginHuman}}
	if _, _, err := store.Apply(ctx, workID, "cmd-2", "fp-2", fixedTransition(second, events, nil)); err != nil {
		t.Fatal(err)
	}
	loaded, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(loaded.Work, second.Work) {
		t.Fatalf("work after the change = %+v, want %+v", loaded.Work, second.Work)
	}
}

// TestSnapshotIsWrittenOnce checks that a transition which changes the snapshot of an attempt is refused as a failure
// of the store, because a resend of the request must read the frozen bytes (B4 N3).
func TestSnapshotIsWrittenOnce(t *testing.T) {
	ctx := context.Background()
	store := openStore(t, dataDir(t))
	defer closeStore(t, store)
	st := roleState()
	if _, _, err := store.Apply(ctx, workID, "cmd-1", "fp-1", fixedTransition(st, sampleEvents(), sampleOutgoing())); err != nil {
		t.Fatal(err)
	}
	changed := roleState()
	changed.Attempts[1].Snapshot.Context = "another layer"
	changed.NextSeq = 13
	events := []work.Event{{Seq: 12, Kind: work.EventItemAssigned, ItemID: "i1", CommandRef: "cmd-2", Origin: threadcore.OriginHuman}}
	_, _, err := store.Apply(ctx, workID, "cmd-2", "fp-2", fixedTransition(changed, events, nil))
	if err == nil || !strings.Contains(err.Error(), "snapshot") {
		t.Fatalf("a changed snapshot was not refused: %v", err)
	}
	loaded, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	if got := loaded.Attempts[1].Snapshot.Context; got != "## Goal\nfirst goal\n" {
		t.Fatalf("stored snapshot changed to %q", got)
	}
}

// legacySchema reads the migrations that existed before IMPL-067 B4 from the package directory.
func legacySchema(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, name := range []string{"0001_init.sql", "0002_projection.sql"} {
		raw, err := os.ReadFile(filepath.Join("migrations", name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		out = append(out, string(raw))
	}
	return out
}

// TestOpenMigratesAVersionTwoDatabase builds a database exactly as the build before B4 left it, opens it with this
// build and checks that the work loads as a work without roles, that an attempt without a snapshot row loads with the
// revision of its work, and that the journal of the old events is untouched.
func TestOpenMigratesAVersionTwoDatabase(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite3", "file:"+filepath.Join(dir, "work.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, schema := range legacySchema(t) {
		if _, err := db.Exec(schema); err != nil {
			t.Fatalf("legacy schema: %v", err)
		}
	}
	for _, stmt := range []string{
		`INSERT INTO works (id, owner_id, representative_id, config_revision, max_parallel_per_participant, max_attempts, next_seq) VALUES ('old', 'o', 'p1', 'rev-old', 1, 2, 4)`,
		`INSERT INTO participants (work_id, position, id, agent_id) VALUES ('old', 0, 'p1', 'agent-1')`,
		`INSERT INTO items (work_id, id, position, author_id, lead_id, assignee_id, addressed_to, parent_id, source_message_id, handover_to, state, wait_reason, failure_reason, revision, accepted_seq, generation, attempts_used) VALUES ('old', 'i1', 0, 'o', 'p1', 'p1', 'p1', '', 'm1', '', 'running', '', '', 3, 1, 1, 0)`,
		`INSERT INTO item_goals (work_id, item_id, goal) VALUES ('old', 'i1', 'old goal')`,
		`INSERT INTO attempts (work_id, id, position, item_id, generation, execution_request_id, participant_id, outcome) VALUES ('old', 'a1', 0, 'i1', 1, 'ex-old', 'p1', '')`,
		`INSERT INTO events (work_id, seq, kind, item_id, command_ref, origin) VALUES ('old', 1, 'work_registered', '', 'c1', 'system')`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("legacy row %q: %v", stmt, err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir, "work.db"), 0o600); err != nil {
		t.Fatal(err)
	}

	store := openStore(t, dir)
	defer closeStore(t, store)
	st, err := store.Load(ctx, "old")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if got := st.Work.Participants; !reflect.DeepEqual(got, []work.Participant{{ID: "p1", AgentID: "agent-1"}}) {
		t.Fatalf("participants = %+v", got)
	}
	if st.Work.Roles != nil || st.Work.Limits.MaxReviewRounds != 0 || st.Items[0].Role != "" {
		t.Fatalf("a work without roles loaded with roles: %+v", st)
	}
	snap, ok := st.AttemptSnapshot("ex-old")
	if !ok || snap != (work.Snapshot{ConfigRevision: "rev-old"}) {
		t.Fatalf("snapshot of the old attempt = %+v, found %v", snap, ok)
	}
	events, err := store.JournalEvents(ctx, "old", 1, 10)
	if err != nil || len(events) != 1 || events[0].Payload != nil || events[0].Digest != "" {
		t.Fatalf("old journal changed: %+v, %v", events, err)
	}
}

// TestFolderIsLocalAndListedForRegisteredWorksOnly checks the work folder table: a folder can be stored before the
// work is registered, mode none keeps no path, a container id is found, and the folders of other works list only the
// registered ones.
func TestFolderIsLocalAndListedForRegisteredWorksOnly(t *testing.T) {
	ctx := context.Background()
	store := openStore(t, dataDir(t))
	defer closeStore(t, store)

	if err := store.SetFolder(ctx, "ghost", "/tmp/ghost", "write"); err != nil {
		t.Fatal(err)
	}
	registerSample(t, store)
	if err := store.SetFolder(ctx, workID, "/tmp/a", "write"); err != nil {
		t.Fatal(err)
	}
	if err := store.SetContainerID(ctx, workID, "container-1"); err != nil {
		t.Fatal(err)
	}
	path, mode, ok, err := store.Folder(ctx, workID)
	if err != nil || !ok || path != "/tmp/a" || mode != "write" {
		t.Fatalf("folder = %q %q, %v, %v", path, mode, ok, err)
	}
	if id, found, err := store.WorkByContainer(ctx, "container-1"); err != nil || !found || id != workID {
		t.Fatalf("work by container = %q %v %v", id, found, err)
	}
	if _, found, _ := store.WorkByContainer(ctx, "other"); found {
		t.Fatal("an unknown container resolved to a work")
	}
	others, err := store.OtherFolders(ctx, "somebody")
	if err != nil || !reflect.DeepEqual(others, []string{"/tmp/a"}) {
		t.Fatalf("other folders = %v, %v (the folder of an unregistered work must not be listed)", others, err)
	}
	if others, _ := store.OtherFolders(ctx, workID); len(others) != 0 {
		t.Fatalf("a work lists its own folder as another one: %v", others)
	}
	if err := store.SetFolder(ctx, workID, "/ignored", "none"); err != nil {
		t.Fatal(err)
	}
	if path, mode, _, _ := store.Folder(ctx, workID); path != "" || mode != "none" {
		t.Fatalf("mode none kept a path: %q %q", path, mode)
	}
	if id, found, _ := store.WorkByContainer(ctx, "container-1"); !found || id != workID {
		t.Fatal("mode none lost the container id")
	}
	if mode, err := store.WorkspaceMode(ctx, "nobody"); err != nil || mode != "none" {
		t.Fatalf("mode of a work without a folder = %q, %v", mode, err)
	}
	if err := store.SetFolder(ctx, workID, "", "write"); err == nil {
		t.Fatal("a writable folder without a path was stored")
	}
	if err := store.SetFolder(ctx, workID, "/x", "admin"); err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("an unknown mode was stored: %v", err)
	}
}
