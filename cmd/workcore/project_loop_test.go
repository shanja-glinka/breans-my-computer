package main

import (
	"log/slog"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/idgen"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// Use the daemon's actual reconciliation pass. No client calls Tick and
// there is no queued attempt or new owner message to wake these projects.
func TestProjectReconciliationWakesOnlyContinuousAfterRestart(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir() + "/data"
	start := time.Unix(1_750_000_000, 0).UTC()
	open := func(at time.Time) *worksqlite.Store {
		db, err := worksqlite.Open(ctx, dir, tickClock{at: at})
		if err != nil {
			t.Fatal(err)
		}
		return db
	}
	db := open(start)
	for _, mode := range []string{"continuous", "finished", "paused"} {
		w := work.Work{
			ID: mode, OwnerID: "owner", RepresentativeID: "alice", ConfigRevision: "rev-1", Coop: true,
			Participants: []work.Participant{{ID: "alice", AgentID: "agent-a", Roles: []string{"lead"}, DefaultRole: "lead"}, {ID: work.CooperatorID, AgentID: "cooperator", Kind: work.ParticipantCooperator}},
			Roles:        []work.RoleSpec{{Key: "lead"}}, Limits: work.Limits{MaxParallelPerParticipant: 1, MaxAttempts: 2},
		}
		p := &work.Project{Source: "source", Goal: "Monitor the project", Version: 1, NotifiedVersion: 1, Continuous: mode != "finished", Finalized: mode == "finished", Paused: mode == "paused", LastChangeMs: start.UnixMilli(), NextReviewMs: start.Add(24 * time.Hour).UnixMilli()}
		state := work.State{
			Work: w, Project: p, NextSeq: 2,
			Messages: []work.Message{{ID: "source", ItemID: "original", AuthorID: w.OwnerID, Text: p.Goal, Seq: 1}},
			Items:    []work.Item{{ID: "original", WorkID: mode, Goal: p.Goal, AuthorID: w.OwnerID, AssigneeID: "alice", LeadID: "alice", SourceMessageID: "source", Role: "lead", AcceptedSeq: 1, Revision: 1, State: work.ItemDone}},
		}
		_, _, err := db.Apply(ctx, mode, "seed", "seed", func(work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return state, []work.Event{{Seq: 1, Kind: work.EventWorkRegistered, CommandRef: "seed", Origin: threadcore.OriginSystem}}, nil, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := db.SetCoop(ctx, mode); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for _, hours := range []int{23, 25, 26} {
		clk := tickClock{at: start.Add(time.Duration(hours) * time.Hour)}
		db = open(clk.at)
		logger := slog.New(slog.DiscardHandler)
		dispatch := workruntime.NewDispatch(workruntime.NewReconcile(db, db, nil, workruntime.NewRecordResult(db)), clk, logger)
		if err := reconcileAll(ctx, db, dispatch, workruntime.NewTick(db, idgen.NewRandom(), clk), logger); err != nil {
			t.Fatal(err)
		}
		for _, mode := range []string{"continuous", "finished", "paused"} {
			st, err := db.Load(ctx, mode)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "continuous" && hours >= 24 {
				if len(st.Project.Reviews) != 1 || st.Project.Reviews[0].Cause != "periodic" || len(st.Items) != 2 || st.Items[1].AssigneeID != "alice" || st.Items[1].State != work.ItemReady {
					t.Fatalf("hour %d: missing or repeated idle review: %+v", hours, st.Project.Reviews)
				}
			} else if len(st.Project.Reviews) != 0 || len(st.Items) != 1 {
				t.Fatalf("unexpected wake of %s after %d hours", mode, hours)
			}
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
