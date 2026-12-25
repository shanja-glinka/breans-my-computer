package worksqlite_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/workbridge"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// sessionWork seeds a work whose cooperator went on in the session of its coordination task: one accepted turn, measured at contextTokens, and
// the policy pause at the budget (IMPL-072, D-148).
func sessionWork(ctx context.Context, t *testing.T, store *worksqlite.Store, contextTokens int64) work.State {
	t.Helper()
	st := sampleState()
	// The limits of the flow are the ones the owner's form sends back unchanged (configureSessionLimits).
	l := &st.Work.Limits
	l.CooperatorTurnsPerHour, l.AmbientTurnsPerHour, l.InboxTurnsPerHour, l.NoProgressTurns, l.ContinuesPerItem = 120, 9, 11, 5, 40
	l.AnswerWindowMs, l.ProviderDeferralMs, l.ReconsiderMinMs, l.ReconsiderMaxMs = 45*60_000, 5*60_000, 30_000, 12*3_600_000
	st.Work.Participants = append(st.Work.Participants, work.Participant{ID: work.CooperatorID, AgentID: "system:cooperator", Kind: work.ParticipantCooperator})
	st.Items = append(st.Items, work.Item{ID: "coord", WorkID: workID, AuthorID: "owner", LeadID: work.CooperatorID, AssigneeID: work.CooperatorID, AddressedTo: work.CooperatorID, Goal: "keep the work going", State: work.ItemReady, Revision: 1, AcceptedSeq: 4, Generation: 1, Attempts: 1})
	st.Attempts = append(st.Attempts, work.Attempt{
		ID: "co-0", ItemID: "coord", ExecutionRequestID: "co-req-0", ParticipantID: work.CooperatorID, Generation: 1, Outcome: work.OutcomeContinued,
		StartedAtMs: 9_000_000, ContextTokens: contextTokens,
		Snapshot: work.Snapshot{
			ConfigRevision: st.Work.ConfigRevision, Schema: true, Context: "frozen prior context", SessionKey: "session:co-0",
			SchemaKind: work.SchemaKindWithHandoff(true, false, false, true, true, work.ParticipantCooperator),
		},
	})
	st.Work.SessionPolicy = work.SessionOnLimitPause
	if _, _, err := store.Apply(ctx, workID, "seed", "seed", fixedTransition(st, sampleEvents(), nil)); err != nil {
		t.Fatal(err)
	}
	// The policy of the cooperator is not written by the first registration of the work: a second write keeps it, as the action does.
	if _, _, err := store.Apply(ctx, workID, "policy", "policy", fixedTransition(st, nil, nil)); err != nil {
		t.Fatal(err)
	}
	for _, set := range []func(context.Context, string) error{store.SetCoop, store.SetHandoff, store.SetTaskSession} {
		if err := set(ctx, workID); err != nil {
			t.Fatal(err)
		}
	}
	got, err := store.Load(ctx, workID)
	if err != nil || !got.Work.TaskSession || got.Work.SessionPolicy != work.SessionOnLimitPause {
		t.Fatalf("seed: %+v %v", got.Work, err)
	}
	return got
}

// configureSessionLimits runs the owner's configure_limits through the site command, the durable policy request and Core's acknowledgement, and
// returns the work as the store holds it then.
func configureSessionLimits(ctx context.Context, t *testing.T, store *worksqlite.Store, before work.State, budget int64, pressure int) work.State {
	t.Helper()
	args := workbridgev1.ConfigureLimitsArgs{
		CooperatorTurnsPerHour: 120, AmbientTurnsPerHour: 9, InboxTurnsPerHour: 11, NoProgressTurns: 5, ContinuesPerItem: 40,
		AnswerWindowMs: 45 * 60_000, ProviderDeferralMs: 5 * 60_000, ReconsiderMinMs: 30_000, ReconsiderMaxMs: 12 * 3_600_000,
		SessionBudgetTokens: budget, SessionPressurePercent: pressure,
	}
	cmd := limitsCommand(t, "cfg-memory", before.Work.ConfigRevision, args)
	proj := &siteLimitsProjector{queue: []workstate.SiteCommand{cmd}}
	if out, err := workruntime.NewSiteCommands(store, store, proj).Execute(ctx, 10); err != nil || out.Acknowledged != 1 || proj.acks[0].Outcome != workstate.AckAccepted {
		t.Fatalf("configure_limits: out=%+v acks=%+v err=%v", out, proj.acks, err)
	}
	pending, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	a := args
	a.ExpectedRevision, a.ExpectedPolicyDigest = before.Work.ConfigRevision, "sha256:"+strings.Repeat("a", 64)
	change := a.Change()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		machinehttp.WriteJSON(w, http.StatusOK, workbridgev1.RegisterResponse{
			Header: wire.V1(), WorkID: workID, ConfigRevision: pending.Work.ConfigRevision,
			ServiceLimits: &workbridgev1.ServiceLimits{
				CooperatorTurnsPerHour: 120, AmbientTurnsPerHour: 9, InboxTurnsPerHour: 11, NoProgressTurns: 5, ContinuesPerItem: 40,
				AnswerWindowMs: 45 * 60_000, ProviderDeferralMs: 5 * 60_000, ReconsiderMinMs: 30_000, ReconsiderMaxMs: 12 * 3_600_000,
				SessionBudgetTokens: budget, SessionPressurePercent: pressure,
			},
			PolicyAck: &workbridgev1.ServicePolicyAck{ServicePolicyChange: change, PolicyDigest: "sha256:" + strings.Repeat("b", 64)},
		})
	}))
	defer srv.Close()
	bridge, err := workbridge.New(machinehttp.NewClient(srv.URL, time.Second, policyTestSigner{}), "host-1", store)
	if err != nil {
		t.Fatal(err)
	}
	if res, err := workruntime.NewDeliver(store, store, bridge, nil, nil).Execute(ctx); err != nil || len(res.Failed) != 0 {
		t.Fatalf("deliver the registration: %+v %v", res, err)
	}
	after, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Work.ConfigRevision == before.Work.ConfigRevision || after.Work.SessionGround() != before.Work.SessionGround() {
		t.Fatalf("a change of only the memory: revision %q, sessions under %q, before %q", after.Work.ConfigRevision, after.Work.SessionGround(), before.Work.SessionGround())
	}
	return after
}

// scheduleCooperator starts the next turn of the cooperator through the store and returns the work as stored then.
func scheduleCooperator(ctx context.Context, t *testing.T, store *worksqlite.Store) work.State {
	t.Helper()
	in := work.ScheduleInput{CommandRef: "schedule", Origin: threadcore.OriginSystem, NowMs: 9_001_000, ParticipantID: work.CooperatorID, Attempts: []work.AttemptSlot{{AttemptID: "co-1", ExecutionRequestID: "co-req-1"}}}
	if _, _, err := store.Apply(ctx, workID, "schedule", "schedule", func(s work.State) (work.State, []work.Event, []work.Outgoing, error) { return s.Schedule(in) }); err != nil {
		t.Fatal(err)
	}
	st, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// coordAttempt returns the attempt of the coordination task with the id, or false.
func coordAttempt(st work.State, id string) (work.Attempt, bool) {
	for _, a := range st.Attempts {
		if a.ID == id {
			return a, true
		}
	}
	return work.Attempt{}, false
}

// TestAChangeOfTheMemoryOfATaskKeepsItsSession is P2 of the review of 17 November (IMPL-072, D-148): the owner's configure_limits makes a new
// configuration revision, and a change of only the memory of a task must not open a new session by it. A lower budget than the session holds
// takes the policy the cooperator chose (pause: the task waits with context_limit, no new session); a change of only the warning lets the session
// go on after its accepted turn.
func TestAChangeOfTheMemoryOfATaskKeepsItsSession(t *testing.T) {
	ctx := context.Background()

	t.Run("budget below the session under pause", func(t *testing.T) {
		store := openStore(t, dataDir(t))
		defer func() { closeStore(t, store) }()
		before := sessionWork(ctx, t, store, 100_000)
		configureSessionLimits(ctx, t, store, before, 64_000, 0)
		st := scheduleCooperator(ctx, t, store)
		if _, started := coordAttempt(st, "co-1"); started {
			t.Fatal("the task started a new session instead of waiting for the cooperator")
		}
		for _, it := range st.Items {
			if it.ID == "coord" && (it.State != work.ItemWaiting || it.WaitReason != work.WaitContextLimit) {
				t.Fatalf("the task at the new budget: %+v", it)
			}
		}
	})

	t.Run("only the warning", func(t *testing.T) {
		store := openStore(t, dataDir(t))
		defer func() { closeStore(t, store) }()
		before := sessionWork(ctx, t, store, 20_000)
		after := configureSessionLimits(ctx, t, store, before, 0, 60)
		if after.Work.Limits.SessionPressurePercent != 60 {
			t.Fatalf("the warning did not apply: %+v", after.Work.Limits)
		}
		st := scheduleCooperator(ctx, t, store)
		got, ok := coordAttempt(st, "co-1")
		if !ok || got.Snapshot.SessionKey != "session:co-0" || got.Snapshot.ResumeAfter != "co-req-0" || got.Snapshot.SessionRenewed != "" ||
			got.Snapshot.ConfigRevision != after.Work.ConfigRevision || got.Snapshot.SessionRevision != before.Work.ConfigRevision {
			t.Fatalf("the turn after the change of the warning: %v %+v", ok, got.Snapshot)
		}
	})

	t.Run("another limit starts the sessions anew", func(t *testing.T) {
		store := openStore(t, dataDir(t))
		defer func() { closeStore(t, store) }()
		before := sessionWork(ctx, t, store, 20_000)
		proj := &siteLimitsProjector{queue: []workstate.SiteCommand{limitsCommand(t, "cfg-other", before.Work.ConfigRevision, workbridgev1.ConfigureLimitsArgs{
			CooperatorTurnsPerHour: 120, AmbientTurnsPerHour: 10, InboxTurnsPerHour: 11, NoProgressTurns: 5, ContinuesPerItem: 40,
			AnswerWindowMs: 45 * 60_000, ProviderDeferralMs: 5 * 60_000, ReconsiderMinMs: 30_000, ReconsiderMaxMs: 12 * 3_600_000,
			SessionBudgetTokens: 64_000,
		})}}
		if _, err := workruntime.NewSiteCommands(store, store, proj).Execute(ctx, 10); err != nil || proj.acks[0].Outcome != workstate.AckAccepted {
			t.Fatalf("configure_limits: %+v %v", proj.acks, err)
		}
		pending, err := store.Load(ctx, workID)
		if err != nil || pending.Work.SessionGround() != pending.Work.ConfigRevision {
			t.Fatalf("a change of other limits keeps the sessions under %q at %q: %v", pending.Work.SessionGround(), pending.Work.ConfigRevision, err)
		}
	})
}
