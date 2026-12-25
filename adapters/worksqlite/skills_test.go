package worksqlite_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

func TestSkillCallReceiptAndMetadataSurviveReopen(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	registerSample(t, store)
	call := func(s work.State, session workstate.SkillSession) (work.State, []work.Event, []work.Outgoing, workstate.SkillSession, json.RawMessage, error) {
		session.Data = json.RawMessage(`{"staged":"intent"}`)
		return s, nil, nil, session, json.RawMessage(`{"request_id":"r1","receipt_id":"opaque","status":"pending","effect":"none"}`), nil
	}
	if _, _, _, err := store.ApplySkillCall(ctx, workID, "ex-2", "r1", "fingerprint-1", call); err != nil {
		t.Fatalf("first skill call: %v", err)
	}
	closeStore(t, store)

	store = openStore(t, dir)
	defer closeStore(t, store)
	called := false
	got, _, response, err := store.ApplySkillCall(ctx, workID, "ex-2", "r1", "fingerprint-1", func(work.State, workstate.SkillSession) (work.State, []work.Event, []work.Outgoing, workstate.SkillSession, json.RawMessage, error) {
		called = true
		return work.State{}, nil, nil, workstate.SkillSession{}, nil, nil
	})
	if err != nil || called || !got.Replayed || string(response) != `{"request_id":"r1","receipt_id":"opaque","status":"pending","effect":"none"}` {
		t.Fatalf("replay = %+v, called %v, response %s, error %v", got, called, response, err)
	}
	if _, _, _, err := store.ApplySkillCall(ctx, workID, "ex-2", "r1", "changed", call); !errors.Is(err, workstate.ErrFingerprintMismatch) {
		t.Fatalf("changed payload error = %v, want fingerprint mismatch", err)
	}
	if n := countRows(t, dir, "SELECT COUNT(*) FROM participant_skill_sessions WHERE work_id = 'work-1'"); n != 1 {
		t.Fatalf("skill session rows = %d, want one durable row", n)
	}
}

func TestSkillCompletionCommitsDomainStateAndMetadataTogether(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	registerSample(t, store)
	stage := func(s work.State, session workstate.SkillSession) (work.State, []work.Event, []work.Outgoing, workstate.SkillSession, json.RawMessage, error) {
		session.Data = json.RawMessage(`{"pending":"accept_part"}`)
		return s, nil, nil, session, json.RawMessage(`{"request_id":"prepare","receipt_id":"opaque","status":"pending","effect":"none"}`), nil
	}
	if _, _, _, err := store.ApplySkillCall(ctx, workID, "ex-2", "prepare", "prepare-fp", stage); err != nil {
		t.Fatalf("stage: %v", err)
	}
	complete := func(s work.State, session workstate.SkillSession) (work.State, []work.Event, []work.Outgoing, workstate.SkillSession, json.RawMessage, error) {
		if string(session.Data) != `{"pending":"accept_part"}` {
			t.Fatalf("completion saw metadata %s", session.Data)
		}
		s.Work.ConfigRevision = "terminal-report-applied"
		session.Data = json.RawMessage(`{"pending":null}`)
		return s, nil, nil, session, nil, nil
	}
	if _, _, err := store.ApplySkillCompletion(ctx, workID, "result:ex-2:succeeded", "report-fp", "ex-2", complete); err != nil {
		t.Fatalf("complete: %v", err)
	}
	closeStore(t, store)

	store = openStore(t, dir)
	defer closeStore(t, store)
	loaded, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Work.ConfigRevision != "terminal-report-applied" {
		t.Fatalf("terminal report state revision = %q", loaded.Work.ConfigRevision)
	}
	if _, ok, err := store.Receipt(ctx, workID, "result:ex-2:succeeded"); err != nil || !ok {
		t.Fatalf("terminal report receipt present = %v, error %v", ok, err)
	}
	if n := countRows(t, dir, "SELECT COUNT(*) FROM participant_skill_sessions WHERE work_id = 'work-1'"); n != 1 {
		t.Fatalf("skill session rows = %d, want one durable row", n)
	}
}

// Compile-time reference keeps the test anchored to the concrete adapter's optional skill-store implementation.
var _ workstate.SkillStore = (*worksqlite.Store)(nil)
