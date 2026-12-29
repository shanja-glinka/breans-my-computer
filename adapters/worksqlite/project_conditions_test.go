package worksqlite_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/idgen"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workconvv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

type conditionAudience bool

func (a conditionAudience) ExchangeAudience(_ context.Context, ids ...string) ([]workbridgev1.ExchangeAudience, error) {
	if !a {
		return nil, nil
	}
	var out []workbridgev1.ExchangeAudience
	for _, id := range ids {
		out = append(out, workbridgev1.ExchangeAudience{WorkID: id, Outcome: workbridgev1.ExchangeAudienceAllowed, Version: 1})
	}
	return out, nil
}

func TestProjectConditionFromAcceptedReturnReachesTheNextLead(t *testing.T) {
	ctx := t.Context()
	const condition = "Use large, readable text."
	r := newReturnTeamFor(t, "Build a page. "+condition, false, work.RoleSpec{Key: "lead"}, work.RoleSpec{Key: "maker"})
	first := r.load(t).Work
	setup := func(id string, ino uint64) {
		t.Helper()
		if _, _, err := r.store.Apply(ctx, id, "box", "box", func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return s.RecordResource(work.ResourceInput{CommandRef: "box", Origin: threadcore.OriginSystem, Facts: work.BoxFacts{Branch: "box/" + id, Path: "/copy/" + id, RepoDev: 7, RepoIno: ino}})
		}); err != nil {
			t.Fatal(err)
		}
		if err := r.store.SetProjectMemory(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	setup(workID, 42)
	s := r.act(t, "lead", delegateTo("maker", "Build the page", condition))
	part := s.Items[1].ID
	r.act(t, "maker", workbridgev1.Action{Action: "submit", Text: "The page is ready."})
	r.act(t, "lead", workbridgev1.Action{Action: workbridgev1.ActionReturnPart, ItemID: part, Criterion: 1, Reason: "Too small."})
	r.reopen(t)
	r.act(t, "maker", workbridgev1.Action{Action: "submit", Text: "The page now uses larger text."})
	r.open(t, "lead")
	r.skills.WithExchangeAudience(conditionAudience(true))
	r.call(t, "read", workskillv1.OperationRead, workskillv1.ReadArgs{RequestID: "read", Operation: "read_result_packet", ItemID: part})
	if got := r.prepare(t, "accept", workbridgev1.Action{Action: workbridgev1.ActionAcceptPart, ItemID: part}); got.Status != workskillv1.StatusPending {
		t.Fatalf("prepare acceptance: %+v", got)
	}
	if err := r.skills.Close(ctx, r.binding); err != nil {
		t.Fatal(err)
	}
	if _, err := workruntime.NewRecordResult(r.store).WithClock(testClock()).WithProjectJournal(conditionAudience(true), nil).Execute(ctx, workruntime.ResultRequest{WorkID: workID, Report: workstate.ExecutionReport{ExecutionRequestID: r.binding.Ref.ExecutionRequestID, Status: workstate.ExecutionSucceeded, Result: "done"}}); err != nil {
		t.Fatal(err)
	}
	r.reopen(t)
	saved := r.load(t).Decisions
	if len(saved) != 1 || saved[0].Text != condition || saved[0].OwnerID != "owner" || saved[0].Quote == "" || !slices.Equal(saved[0].Roots, []string{"root"}) {
		t.Fatalf("condition after restart: %+v", saved)
	}
	key := saved[0].Key
	next := func(id, owner string, ino uint64, personal, want bool) {
		t.Helper()
		w := first
		w.ID, w.OwnerID = id, owner
		if _, _, err := r.store.Apply(ctx, id, "register", "register", func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return s.RegisterWork(work.RegisterWorkInput{CommandRef: "register", Origin: threadcore.OriginSystem, Work: w})
		}); err != nil {
			t.Fatal(err)
		}
		setup(id, ino)
		grant := bridgeGrant(1, 2)
		grant.Scope.WorkID, grant.Scope.OwnerID = id, owner
		grant.Scope.ContainerID, grant.Scope.ConversationID = "container-"+id, "conversation-"+id
		if err := r.store.SetContainerID(ctx, id, grant.Scope.ContainerID); err != nil {
			t.Fatal(err)
		}
		if err := r.store.SetCoop(ctx, id); err != nil {
			t.Fatal(err)
		}
		if err := r.store.SaveBridgeGrant(ctx, grant); err != nil {
			t.Fatal(err)
		}
		if _, _, err := r.store.Apply(ctx, id, "task", "task", func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return s.AcceptMessage(work.AcceptMessageInput{CommandRef: "task", Origin: threadcore.OriginHuman, AuthorID: owner, MessageID: "request", ItemID: "page", AddressedTo: "lead", Text: "Another page"})
		}); err != nil {
			t.Fatal(err)
		}
		result, err := workruntime.NewSchedule(r.store, idgen.NewRandom()).WithClock(testClock()).WithProjectAudience(conditionAudience(personal)).Execute(ctx, workruntime.ScheduleRequest{WorkID: id, Origin: threadcore.OriginSystem, ParticipantID: "lead"})
		if err != nil || len(result.State.Attempts) != 1 {
			t.Fatalf("%s schedule: %v, %d attempts", id, err, len(result.State.Attempts))
		}
		data := result.State.Attempts[0].Snapshot.Context
		if strings.Contains(data, "pc-"+key) != want || strings.Contains(data, condition) != want {
			t.Fatalf("%s: wrong conditions in %s", id, data)
		}
	}
	next("second", "owner", 42, true, true)
	next("other-owner", "other", 42, true, false)
	next("other-project", "owner", 43, true, false)
	next("group", "owner", 42, false, false)
	change := func(action string) {
		t.Helper()
		raw, err := json.Marshal(workbridgev1.ProjectConditionArgs{Key: key, Action: action})
		if err != nil {
			t.Fatal(err)
		}
		cmd := workstate.SiteCommand{CommandID: action, WorkID: workID, Op: workbridgev1.OpProjectCondition, Args: raw, DeliveryCount: 1}
		p := &siteLimitsProjector{queue: []workstate.SiteCommand{cmd, cmd}}
		site := workruntime.NewSiteCommands(r.store, r.store, p).WithClock(testClock()).WithProjectAudience(conditionAudience(true))
		if out, err := site.Execute(ctx, 2); err != nil || out.Acknowledged != 2 || p.acks[0].Outcome != workstate.AckAccepted || p.acks[1].Outcome != workstate.AckAlreadyAccepted {
			t.Fatalf("%s: %+v %+v %v", action, p.acks, out, err)
		}
	}
	change("drop")
	r.reopen(t)
	next("third", "owner", 42, true, false)
	change("restore")
	next("restored", "owner", 42, true, true)
}

func TestProjectConditionMigrationKeepsTheOldJournal(t *testing.T) {
	dir := dataDir(t)
	store := openStore(t, dir)
	registerSample(t, store)
	closeStore(t, store)
	db, err := sql.Open("sqlite3", filepath.Join(dir, "work.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), dropProjectConditionsSQL+" PRAGMA user_version=82"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), `INSERT INTO work_decisions(work_id,position,id,text,at_ms) VALUES(?,0,'d1','Keep the current name.',100)`, workID); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	store = openStore(t, dir)
	defer closeStore(t, store)
	st, err := store.Load(t.Context(), workID)
	if err != nil || len(st.Decisions) != 1 || st.Decisions[0].Kind != "" || st.Decisions[0].Text != "Keep the current name." || st.Decisions[0].AtMs != 100 || st.Decisions[0].Roots != nil {
		t.Fatalf("old decisions: %+v, %v", st.Decisions, err)
	}
}

const dropProjectConditionsSQL = dropFileTranscriptsSQL + `DROP TABLE work_team_trials; DROP TABLE project_choices; DROP INDEX project_condition_scope; ALTER TABLE work_creations DROP COLUMN project_source;
ALTER TABLE works DROP COLUMN project_memory;
ALTER TABLE work_decisions DROP COLUMN kind;
ALTER TABLE work_decisions DROP COLUMN condition_key;
ALTER TABLE work_decisions DROP COLUMN basis;
ALTER TABLE work_decisions DROP COLUMN quote;
ALTER TABLE work_decisions DROP COLUMN source_work_id;
ALTER TABLE work_decisions DROP COLUMN source_title;
ALTER TABLE work_decisions DROP COLUMN owner_id;
ALTER TABLE work_decisions DROP COLUMN roots;
ALTER TABLE work_decisions DROP COLUMN removed_by;`

func TestProjectConditionReplyMatchesOnlyThePublishedResultOfThisConversation(t *testing.T) {
	ctx := t.Context()
	r := newReturnTeam(t, false, work.RoleSpec{Key: "lead"})
	grant := bridgeGrant(1, 2)
	if err := r.store.SetContainerID(ctx, workID, grant.Scope.ContainerID); err != nil {
		t.Fatal(err)
	}
	if err := r.store.SaveBridgeGrant(ctx, grant); err != nil {
		t.Fatal(err)
	}
	execution, err := workleasev1.ExecutionID(workID, 1, workleasev1.RouteBridge, 1)
	if err != nil {
		t.Fatal(err)
	}
	r.start(t, "lead", "answer", execution)
	message := func(conv, kind string) string {
		return workconvv1.ReplyMessageID(conv, workconvv1.ReplyKey(kind, "answer"))
	}
	check := func(id, want string) {
		t.Helper()
		if got, err := r.store.ReplyResultTextID(ctx, workID, id); err != nil || got != want {
			t.Fatalf("reply = %q, want %q: %v", got, want, err)
		}
	}
	correct := message(grant.Scope.ConversationID, workconvv1.ReplyResult)
	check(correct, "")
	r.apply(t, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.RecordResult(work.RecordResultInput{CommandRef: "answer", Origin: threadcore.OriginSystem, ExecutionRequestID: execution, Text: "The page is ready."})
	})
	r.reopen(t)
	check(correct, "answer")
	check(message("another", workconvv1.ReplyResult), "")
	check(message(grant.Scope.ConversationID, workconvv1.ReplyQuestion), "")
	if n, err := r.store.FirstResultSeq(ctx, workID); err != nil || n <= 0 {
		t.Fatalf("first result = %d, %v", n, err)
	}
	if ok, err := r.store.BeginCreation(ctx, workID, 1, "v1", true); err != nil || !ok {
		t.Fatal(err)
	}
	if err := r.store.SetProjectSource(ctx, workID, 1, "earlier"); err != nil {
		t.Fatal(err)
	}
	r.reopen(t)
	if source, err := r.store.ProjectSource(ctx, workID, 1); err != nil || source != "earlier" {
		t.Fatalf("source = %q: %v", source, err)
	}
	if ok, err := r.store.BeginCreation(ctx, workID, 2, "v1", true); err != nil || !ok {
		t.Fatal(err)
	}
	if source, err := r.store.ProjectSource(ctx, workID, 2); err != nil || source != "" {
		t.Fatalf("source of another attempt = %q: %v", source, err)
	}
}
