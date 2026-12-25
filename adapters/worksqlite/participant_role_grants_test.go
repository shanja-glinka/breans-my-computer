package worksqlite_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

func TestParticipantRoleGrantsRoundTripKeepsKnownEmptyAndUnknownDistinct(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	w := work.Work{
		ID: workID, OwnerID: "owner", RepresentativeID: "p1", ConfigRevision: "rev-1",
		Participants: []work.Participant{
			{ID: "p1", AgentID: "agent-1", Roles: []string{"dev"}, DefaultRole: "dev", RoleGrants: []work.RoleGrant{{Key: "dev", Workspace: "none", Capabilities: []string{}}}},
			{ID: "p2", AgentID: "agent-2", Roles: []string{"dev"}, DefaultRole: "dev"},
			{ID: "p3", AgentID: "agent-3", Roles: []string{"dev"}, DefaultRole: "dev"},
		},
		Roles:  []work.RoleSpec{{Key: "dev"}},
		Limits: work.Limits{MaxParallelPerParticipant: 1, MaxAttempts: 1},
	}
	registered, events, outgoing, err := (work.State{}).RegisterWork(work.RegisterWorkInput{
		CommandRef: "register-role-grants", Origin: threadcore.OriginSystem, Work: w,
	})
	if err != nil {
		t.Fatalf("register domain work: %v", err)
	}
	if _, _, err := store.Apply(ctx, workID, "register-role-grants", "fp", fixedTransition(registered, events, outgoing)); err != nil {
		t.Fatalf("persist role grants: %v", err)
	}
	closeStore(t, store)

	store = openStore(t, dir)
	loaded, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(loaded.Work.Participants, w.Participants) {
		t.Fatalf("participants after restart = %+v, want %+v", loaded.Work.Participants, w.Participants)
	}
	if loaded.Work.Participants[0].RoleGrants[0].Capabilities == nil || len(loaded.Work.Participants[1].RoleGrants) != 0 || len(loaded.Work.Participants[2].RoleGrants) != 0 {
		t.Fatalf("known-empty and unknown grants collapsed: %+v", loaded.Work.Participants)
	}

	reconfiguredWork := loaded.Work
	reconfiguredWork.Participants = append([]work.Participant(nil), loaded.Work.Participants...)
	reconfiguredWork.ConfigRevision = "rev-2"
	reconfiguredWork.Participants[1].RoleGrants = []work.RoleGrant{{Key: "dev", Workspace: "read", Capabilities: []string{"mcp:ci:read"}}}
	reconfigured, reconfigureEvents, reconfigureOutgoing, err := loaded.Reconfigure(work.ReconfigureInput{
		CommandRef: "reconfigure-role-grants", Origin: threadcore.OriginSystem, Work: reconfiguredWork,
	})
	if err != nil {
		t.Fatalf("reconfigure grants: %v", err)
	}
	if _, _, err := store.Apply(ctx, workID, "reconfigure-role-grants", "fp-2", fixedTransition(reconfigured, reconfigureEvents, reconfigureOutgoing)); err != nil {
		t.Fatalf("persist reconfigured grants: %v", err)
	}
	closeStore(t, store)

	store = openStore(t, dir)
	defer closeStore(t, store)
	restarted, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	if restarted.Work.ConfigRevision != "rev-2" || !reflect.DeepEqual(restarted.Work.Participants[1].RoleGrants, reconfiguredWork.Participants[1].RoleGrants) || len(restarted.Work.Participants[2].RoleGrants) != 0 {
		t.Fatalf("new revision after restart = %+v", restarted.Work)
	}
}

func TestMigrationFifteenKeepsLegacyParticipantsUnknown(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	registerSample(t, store)
	closeStore(t, store)

	path := filepath.Join(dir, "work.db")
	db, err := sql.Open("sqlite3", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("DROP TABLE participant_role_grants"); err != nil {
		t.Fatal(err)
	}
	// Version 62 added the relay sheet of a question and version 63 the run of an attempt. The check of the relay sheet names sheet and
	// options, so the relay sheet goes before those columns are dropped below.
	if _, err := db.Exec("ALTER TABLE questions DROP COLUMN relay_sheet"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("ALTER TABLE attempts DROP COLUMN run_id"); err != nil {
		t.Fatal(err)
	}
	// Version 64 added the accepted mark of an outbox row.
	if _, err := db.Exec("ALTER TABLE outbox DROP COLUMN accepted"); err != nil {
		t.Fatal(err)
	}
	// Version 46 added the window a question opens for the person (IMPL-078, D-183). Its check names the columns of the offered answers and of
	// the addressee, so it goes first: those columns cannot be dropped while a check names them.
	if _, err := db.Exec("ALTER TABLE questions DROP COLUMN sheet"); err != nil {
		t.Fatal(err)
	}
	// Version 16 added a column to work_progress; the rewound database must not have it when 0016 runs again.
	if _, err := db.Exec("ALTER TABLE work_progress DROP COLUMN owner_paused"); err != nil {
		t.Fatal(err)
	}
	// Version 17 added the queue columns of the items and the claim wait of the work; the rewound database must not have them.
	for _, stmt := range []string{
		"ALTER TABLE items DROP COLUMN queue_role", "ALTER TABLE items DROP COLUMN queued_at_ms", "ALTER TABLE works DROP COLUMN claim_wait_ms",
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	// Version 18 added the pipeline column of the items.
	if _, err := db.Exec("ALTER TABLE items DROP COLUMN after_items"); err != nil {
		t.Fatal(err)
	}
	// Version 19 added the tables of the tools of the roles (IMPL-070 B5a); the rewound database must not have them.
	for _, stmt := range []string{"DROP TABLE role_tools", "DROP TABLE role_tool_allowances", "DROP TABLE role_tool_calls"} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	// Version 20 added the offered answers of a question (IMPL-070 B9, D-131).
	if _, err := db.Exec("ALTER TABLE questions DROP COLUMN options"); err != nil {
		t.Fatal(err)
	}
	// Version 21 added the take-over of a role and the take-over mark of an item (IMPL-071, D-138).
	for _, stmt := range []string{"ALTER TABLE work_roles DROP COLUMN takeover_by", "ALTER TABLE items DROP COLUMN takeover"} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	// Version 22 added the service action of a result (IMPL-071 N31).
	if _, err := db.Exec("ALTER TABLE results DROP COLUMN service_action"); err != nil {
		t.Fatal(err)
	}
	// Version 23 added the generation of the folder binding (IMPL-071 Z5).
	if _, err := db.Exec("ALTER TABLE work_folders DROP COLUMN generation"); err != nil {
		t.Fatal(err)
	}
	// Version 24 added the files of the messages (IMPL-071 P7).
	if _, err := db.Exec("DROP TABLE message_files"); err != nil {
		t.Fatal(err)
	}
	// Version 25 added the outbound files (IMPL-071 P7).
	if _, err := db.Exec("DROP TABLE out_files"); err != nil {
		t.Fatal(err)
	}
	// Version 26 added the reply context of a message and the quoted message of a file (IMPL-071 P8); message_files was dropped above.
	if _, err := db.Exec("ALTER TABLE messages DROP COLUMN reply"); err != nil {
		t.Fatal(err)
	}
	// Version 27 added the announcement of the files of agents by Core.
	if _, err := db.Exec("ALTER TABLE works DROP COLUMN files_out"); err != nil {
		t.Fatal(err)
	}
	// Version 33 added the session of a task (IMPL-072, D-148).
	for _, drop := range []string{
		"ALTER TABLE attempt_snapshots DROP COLUMN session_key", "ALTER TABLE attempt_snapshots DROP COLUMN resume_after",
		"ALTER TABLE attempt_snapshots DROP COLUMN session_delta", "ALTER TABLE attempts DROP COLUMN continuation", "ALTER TABLE works DROP COLUMN task_session",
	} {
		if _, err := db.Exec(drop); err != nil {
			t.Fatal(err)
		}
	}
	// Version 45 added the marks of a report (IMPL-077 O2).
	for _, drop := range []string{"ALTER TABLE items DROP COLUMN report_of", "ALTER TABLE items DROP COLUMN answer_of", "ALTER TABLE peer_messages DROP COLUMN for_answer"} {
		if _, err := db.Exec(drop); err != nil {
			t.Fatal(err)
		}
	}
	// Version 44 added the stop of the whole work (IMPL-072, P9).
	if _, err := db.Exec("DROP TRIGGER local_agent_plans_revoke_on_work_update" + "; ALTER TABLE works DROP COLUMN stopped_seq"); err != nil {
		t.Fatal(err)
	}
	// Version 43 added the revision of the sessions of tasks (IMPL-072, D-148).
	for _, drop := range []string{"ALTER TABLE works DROP COLUMN session_revision", "ALTER TABLE attempt_snapshots DROP COLUMN session_revision"} {
		if _, err := db.Exec(drop); err != nil {
			t.Fatal(err)
		}
	}
	// Version 42 added the settings of the session of a task (IMPL-072, D-148).
	for _, drop := range []string{"ALTER TABLE works DROP COLUMN session_participants", "ALTER TABLE works DROP COLUMN session_budget_tokens", "ALTER TABLE works DROP COLUMN session_pressure_percent"} {
		if _, err := db.Exec(drop); err != nil {
			t.Fatal(err)
		}
	}
	// Version 41 added the sequence of the event that answered a question (IMPL-072 A5 step 1).
	if _, err := db.Exec("ALTER TABLE questions DROP COLUMN answered_seq"); err != nil {
		t.Fatal(err)
	}
	// Version 38 added the output tokens of a turn (IMPL-072 A2, owner's finding P2).
	if _, err := db.Exec("ALTER TABLE attempts DROP COLUMN output_tokens"); err != nil {
		t.Fatal(err)
	}
	// Version 36 added the budget of the session of a task (IMPL-072 A2).
	for _, drop := range []string{
		"ALTER TABLE works DROP COLUMN session_policy", "ALTER TABLE items DROP COLUMN renew_session",
		"ALTER TABLE attempts DROP COLUMN context_tokens", "ALTER TABLE attempt_snapshots DROP COLUMN session_renewed",
	} {
		if _, err := db.Exec(drop); err != nil {
			t.Fatal(err)
		}
	}
	// Version 35 added the exchanges between works (IMPL-072 A8).
	for _, drop := range []string{"DROP TABLE work_exchanges", "ALTER TABLE works DROP COLUMN exchange"} {
		if _, err := db.Exec(drop); err != nil {
			t.Fatal(err)
		}
	}
	// Version 34 added the runs of the checks of a batch (IMPL-072 A6, A7).
	for _, drop := range []string{"DROP TABLE batch_checks", "DROP TABLE work_batch_marks", "ALTER TABLE work_roles DROP COLUMN batch_check", "ALTER TABLE items DROP COLUMN review_held"} {
		if _, err := db.Exec(drop); err != nil {
			t.Fatal(err)
		}
	}
	// Version 32 added the handoff of an attempt and the announcement of it by Core (IMPL-072, D-148).
	for _, drop := range []string{"ALTER TABLE attempts DROP COLUMN handoff", "ALTER TABLE works DROP COLUMN handoff"} {
		if _, err := db.Exec(drop); err != nil {
			t.Fatal(err)
		}
	}
	// Version 31 added the journal of the decisions of a work and the announcement of it by Core (IMPL-071, D-147).
	for _, drop := range []string{"DROP TABLE work_decisions", "ALTER TABLE works DROP COLUMN decisions"} {
		if _, err := db.Exec(drop); err != nil {
			t.Fatal(err)
		}
	}
	// Version 30 added the announcement of the resources by Core.
	if _, err := db.Exec("ALTER TABLE works DROP COLUMN resources"); err != nil {
		t.Fatal(err)
	}
	// Version 29 added the resource of a work and the reserves of its terminal (IMPL-071, D-143); version 28 the continuation and the status
	// of the note of a work (IMPL-071 Z7).
	for _, drop := range []string{"DROP TABLE work_shell_reserves", "DROP TABLE work_continuations", "DROP TABLE work_note_status"} {
		if _, err := db.Exec(drop); err != nil {
			t.Fatal(err)
		}
	}
	dropLocalChatTables(t, db)
	// Remove local Work configuration, agent grants, the inbox index and duty timers from later steps.
	for _, drop := range []string{"DROP TABLE work_resource", "DROP TRIGGER local_agent_plans_revoke_on_delete", "DROP TRIGGER local_agent_plans_revoke_on_grant_update", "DROP TABLE local_agent_plan_events", "DROP TABLE local_agent_plan_receipts", "DROP TABLE local_agent_plans", "DROP TABLE local_factory_receipts", "DROP TABLE local_agent_definitions", "ALTER TABLE works DROP COLUMN local_cooperator_id", "ALTER TABLE works DROP COLUMN local_only", "DROP TABLE agent_post_grants", "DROP INDEX peer_messages_inbox", "DROP TABLE duty_timers", "DROP TABLE IF EXISTS journal_epoch", "DROP TABLE IF EXISTS publication_provenance_floor", "DROP TABLE IF EXISTS publication_provenance"} {
		if _, err := db.Exec(drop); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec("PRAGMA user_version = 14"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	store = openStore(t, dir)
	defer closeStore(t, store)
	loaded, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Work.Participants) == 0 || len(loaded.Work.Participants[0].RoleGrants) != 0 {
		t.Fatalf("legacy participant gained grant metadata: %+v", loaded.Work.Participants)
	}
	if got := schemaVersionOf(t, path); got != newestVersion {
		t.Fatalf("schema version = %d, want %d", got, newestVersion)
	}
	if got := schemaVersionOf(t, path+".v14.bak"); got != 14 {
		t.Fatalf("backup version = %d, want 14", got)
	}
}
