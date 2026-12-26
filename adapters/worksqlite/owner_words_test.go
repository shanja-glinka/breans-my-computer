package worksqlite_test

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

func TestResultAudienceMigrationFromVersion76KeepsOldResultPrivate(t *testing.T) {
	dir := dataDir(t)
	dbPath := versionFiveDatabase(t, dir)
	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	migrations, err := filepath.Glob("migrations/*.sql")
	if err != nil || len(migrations) < 77 {
		t.Fatalf("find migrations: %d files, %v", len(migrations), err)
	}
	for _, name := range migrations[5:76] {
		body, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(t.Context(), string(body)); err != nil {
			t.Fatalf("apply %s: %v", name, err)
		}
	}
	if _, err := db.ExecContext(t.Context(), `INSERT INTO results (work_id, attempt_id, item_id, result_attempt_id, submitted_by, text)
VALUES ('w5', 'a1', 'i1', 'a1', 'p1', 'Legacy result')`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if version := schemaVersionOf(t, dbPath); version != 76 {
		t.Fatalf("fixture version = %d, want 76", version)
	}
	store := openStore(t, dir)
	defer closeStore(t, store)
	if version := schemaVersionOf(t, dbPath); version != newestVersion {
		t.Fatalf("upgraded version = %d, want %d", version, newestVersion)
	}
	if version := schemaVersionOf(t, dbPath+".v76.bak"); version != 76 {
		t.Fatalf("backup version = %d, want 76", version)
	}
	state, err := store.Load(t.Context(), "w5")
	if err != nil {
		t.Fatal(err)
	}
	if result := state.Attempts[0].Result; result == nil || result.ToPerson || result.Text != "Legacy result" {
		t.Fatalf("legacy result = %+v", result)
	}
}

func TestNativeInboxResultAudienceSurvivesRestartAndReachesJournal(t *testing.T) {
	for _, audience := range []string{workbridgev1.AudienceOwner, workbridgev1.AudienceTeam} {
		t.Run(audience, func(t *testing.T) {
			r := newNativeRig(t)
			submit := workbridgev1.Action{Action: workbridgev1.ActionSubmit, Text: "The updated schedule is ready."}
			submit.Audience = workbridgev1.AudienceOwner
			if got := r.prepare(t, "wrong-item-kind", submit); got.Code != "forbidden" || got.Effect != workskillv1.EffectNone {
				t.Fatalf("owner audience on a regular task: %+v", got)
			}
			r.apply(t, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
				s.Items = slices.Clone(s.Items)
				s.Items[0].Kind = work.ItemKindInbox
				return s, nil, nil, nil
			})
			submit.Audience = ""
			if got := r.prepare(t, "missing-audience", submit); got.Code != "audience_required" || got.Field != "audience" || got.Effect != workskillv1.EffectNone || len(got.Recovery) == 0 {
				t.Fatalf("missing audience: %+v", got)
			}
			submit.Audience = audience
			if got := r.prepare(t, "with-audience", submit); got.Status != workskillv1.StatusPending {
				t.Fatalf("prepare: %+v", got)
			}
			if result := r.load(t).Attempts[0].Result; result != nil {
				t.Fatalf("prepare wrote a result: %+v", result)
			}
			if got := r.report(t, workstate.ExecutionSucceeded, "native summary", ""); !got.Recorded {
				t.Fatalf("report: %+v", got)
			}
			closeStore(t, r.store)
			r.store = openStore(t, r.dir)
			toPerson := audience == workbridgev1.AudienceOwner
			if result := r.load(t).Attempts[0].Result; result == nil || result.ToPerson != toPerson || result.Text != submit.Text {
				t.Fatalf("stored result: %+v", result)
			}
			events, err := r.store.JournalEvents(t.Context(), workID, 1, 100)
			if err != nil {
				t.Fatal(err)
			}
			results := 0
			for _, event := range events {
				if event.Kind != string(work.EventResultSubmitted) {
					continue
				}
				var payload workbridgev1.Payload
				if err := json.Unmarshal(event.Payload, &payload); err != nil {
					t.Fatal(err)
				}
				for _, attempt := range payload.Attempts {
					if attempt.Result != nil && attempt.Result.Text.Text == submit.Text {
						results++
						if attempt.Result.ToPerson != toPerson || strings.Contains(string(event.Payload), `"toPerson":`) != toPerson {
							t.Fatalf("journal result: %+v", attempt.Result)
						}
					}
				}
			}
			if results != 1 {
				t.Fatalf("journal results = %d, want 1", results)
			}
		})
	}
}

func TestNativeInboxRejectsWordsAlreadySentToTheOwner(t *testing.T) {
	r := newNativeRig(t)
	const text = "The schedule is already available."
	r.apply(t, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		next, events, err := s.ReportOwnerProgress("first-update", threadcore.OriginAgent, r.binding.Ref.ExecutionRequestID, work.OwnerProgressIDPrefix+"update", text)
		return next, events, nil, err
	})
	r.apply(t, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		s.Items = slices.Clone(s.Items)
		s.Items[0].Kind = work.ItemKindInbox
		return s, nil, nil, nil
	})
	submit := workbridgev1.Action{Action: workbridgev1.ActionSubmit, Text: text, Audience: workbridgev1.AudienceOwner}
	refused := r.prepare(t, "repeated-text", submit)
	if refused.Code != work.CodeAlreadyTold || refused.Effect != workskillv1.EffectNone ||
		refused.Field != "audience" || !strings.Contains(strings.Join(refused.Recovery, " "), "audience=team") {
		t.Fatalf("duplicate owner result: %+v", refused)
	}
	submit.Audience = workbridgev1.AudienceTeam
	if got := r.prepare(t, "keep-team-result", submit); got.Status != workskillv1.StatusPending {
		t.Fatalf("team result after refusal: %+v", got)
	}
}
