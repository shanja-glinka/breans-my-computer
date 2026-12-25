package worksqlite_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/workbridge"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// siteLimitsProjector leases the queued site commands once each and records the acknowledgements.
type siteLimitsProjector struct {
	queue []workstate.SiteCommand
	acks  []workstate.CommandAck
}

func (p *siteLimitsProjector) PushEvents(context.Context, string, []workstate.JournalEvent) (workstate.PushAnswer, error) {
	return workstate.PushAnswer{}, nil
}

func (p *siteLimitsProjector) PollCommands(context.Context, int) ([]workstate.SiteCommand, error) {
	out := p.queue
	p.queue = nil
	return out, nil
}

func (p *siteLimitsProjector) AckCommand(_ context.Context, ack workstate.CommandAck) error {
	p.acks = append(p.acks, ack)
	return nil
}

func (p *siteLimitsProjector) Rebind(context.Context, work.Work) error { return nil }

func limitsCommand(t *testing.T, id, expected string, a workbridgev1.ConfigureLimitsArgs) workstate.SiteCommand {
	t.Helper()
	a.ExpectedRevision, a.ExpectedPolicyDigest = expected, "sha256:"+strings.Repeat("a", 64)
	raw, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	return workstate.SiteCommand{CommandID: id, WorkID: workID, Op: workbridgev1.OpConfigureLimits, Args: raw, DeliveryCount: 1}
}

// The owner's configure_limits (IMPL-069) turns an exhausted cooperator into a working one in the same work: the command is
// accepted locally as a durable policy request, scheduling waits for Core, and Core's matching acknowledgement applies every
// limit while items, attempts, progress and history stay. A repeat is already accepted; a stale expectation is a conflict.
func TestSiteConfigureLimitsAppliesEveryLimitAfterCoreAck(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	defer func() { closeStore(t, store) }()
	initial := sampleState()
	initial.Work.Limits.CooperatorTurnsPerHour = 6
	initial.Work.Participants = append(initial.Work.Participants, work.Participant{ID: work.CooperatorID, AgentID: "system:cooperator", Kind: work.ParticipantCooperator})
	initial.Items = append(initial.Items, work.Item{ID: "coord", WorkID: workID, AuthorID: work.CooperatorID, LeadID: work.CooperatorID, AssigneeID: work.CooperatorID, Kind: work.ItemKindCoordination, State: work.ItemReady, Revision: 1, AcceptedSeq: 4})
	for i := range 6 {
		initial.Attempts = append(initial.Attempts, work.Attempt{ID: fmt.Sprintf("co-%d", i), ItemID: "coord", ExecutionRequestID: fmt.Sprintf("co-req-%d", i), ParticipantID: work.CooperatorID, Generation: int64(i + 1), Outcome: work.OutcomeContinued, StartedAtMs: 9_000_000 + int64(i), Snapshot: work.Snapshot{ConfigRevision: initial.Work.ConfigRevision, Context: "frozen prior context"}})
	}
	initial.Signals = []work.Signal{{ID: "sig:1", Kind: work.SignalOverdue, ItemID: "i1", BasisSeq: 1, To: work.CooperatorID, Seq: 1}}
	initial.Progress = &work.CoopProgress{Idle: 2, LastAttempt: "co-5"}
	if _, _, err := store.Apply(ctx, workID, "seed", "seed", fixedTransition(initial, sampleEvents(), nil)); err != nil {
		t.Fatal(err)
	}
	// A policy the cooperator chose for the sessions of tasks (IMPL-072, D-148) outlives the owner's change of the limits.
	chosen := initial
	chosen.Work.SessionPolicy = work.SessionOnLimitRenew
	if _, _, err := store.Apply(ctx, workID, "policy", "policy", fixedTransition(chosen, nil, nil)); err != nil {
		t.Fatal(err)
	}
	if err := store.SetCoop(ctx, workID); err != nil {
		t.Fatal(err)
	}
	before, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	schedule := work.ScheduleInput{CommandRef: "schedule", Origin: threadcore.OriginSystem, NowMs: 9_001_000, ParticipantID: work.CooperatorID, Attempts: []work.AttemptSlot{{AttemptID: "new", ExecutionRequestID: "new-req"}}}
	if _, _, outs, err := before.Schedule(schedule); err != nil || len(outs) != 0 {
		t.Fatalf("six turns are not exhausted: outs=%v err=%v", outs, err)
	}

	args := workbridgev1.ConfigureLimitsArgs{
		CooperatorTurnsPerHour: 120, AmbientTurnsPerHour: 9, InboxTurnsPerHour: 11, NoProgressTurns: 5, ContinuesPerItem: 40,
		AnswerWindowMs: 45 * 60_000, ProviderDeferralMs: 5 * 60_000, ReconsiderMinMs: 30_000, ReconsiderMaxMs: 12 * 3_600_000,
		SessionBudgetTokens: 64_000, SessionPressurePercent: 60,
	}
	proj := &siteLimitsProjector{queue: []workstate.SiteCommand{limitsCommand(t, "cfg-1", before.Work.ConfigRevision, args)}}
	site := workruntime.NewSiteCommands(store, store, proj)
	if out, err := site.Execute(ctx, 10); err != nil || out.Acknowledged != 1 || proj.acks[0].Outcome != workstate.AckAccepted {
		t.Fatalf("configure_limits: out=%+v acks=%+v err=%v", out, proj.acks, err)
	}
	pending, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	revision := pending.Work.ConfigRevision
	if !strings.HasPrefix(revision, "limits-") || !reflect.DeepEqual(pending.Work.Limits, before.Work.Limits) {
		t.Fatalf("before Core ACK: revision %q limits %+v", revision, pending.Work.Limits)
	}
	request, found, err := store.PolicyRegistration(ctx, workID, revision)
	want := workstate.ServicePolicyChange(func() workbridgev1.ServicePolicyChange {
		a := args
		a.ExpectedRevision, a.ExpectedPolicyDigest = before.Work.ConfigRevision, "sha256:"+strings.Repeat("a", 64)
		return a.Change()
	}())
	if err != nil || !found || !reflect.DeepEqual(request.Change, want) || request.Digest != "" {
		t.Fatalf("durable request: %+v %v %v", request, found, err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		machinehttp.WriteJSON(w, http.StatusOK, workbridgev1.RegisterResponse{
			Header: wire.V1(), WorkID: workID, ConfigRevision: revision,
			ServiceLimits: &workbridgev1.ServiceLimits{
				CooperatorTurnsPerHour: 120, AmbientTurnsPerHour: 9, InboxTurnsPerHour: 11, NoProgressTurns: 5, ContinuesPerItem: 40,
				AnswerWindowMs: 45 * 60_000, ProviderDeferralMs: 5 * 60_000, ReconsiderMinMs: 30_000, ReconsiderMaxMs: 12 * 3_600_000,
				SessionBudgetTokens: 64_000, SessionPressurePercent: 60,
			},
			PolicyAck: &workbridgev1.ServicePolicyAck{ServicePolicyChange: workbridgev1.ServicePolicyChange(want), PolicyDigest: "sha256:" + strings.Repeat("b", 64)},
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
	l := after.Work.Limits
	if l.CooperatorTurnsPerHour != 120 || l.AmbientTurnsPerHour != 9 || l.InboxTurnsPerHour != 11 || l.NoProgressTurns != 5 || l.ContinuesPerItem != 40 ||
		l.AnswerWindowMs != 45*60_000 || l.ProviderDeferralMs != 5*60_000 || l.ReconsiderMinMs != 30_000 || l.ReconsiderMaxMs != 12*3_600_000 ||
		l.SessionBudgetTokens != 64_000 || l.SessionPressurePercent != 60 || after.Work.SessionPolicy != work.SessionOnLimitRenew {
		t.Fatalf("confirmed limits: %+v", l)
	}
	if l.MaxAttempts != before.Work.Limits.MaxAttempts || l.MaxParallelPerParticipant != before.Work.Limits.MaxParallelPerParticipant || l.MaxReviewRounds != before.Work.Limits.MaxReviewRounds {
		t.Fatalf("local limits changed: %+v", l)
	}
	if !reflect.DeepEqual(after.Attempts, before.Attempts) || !reflect.DeepEqual(after.Items, before.Items) || !reflect.DeepEqual(after.Progress, before.Progress) || !reflect.DeepEqual(after.Work.Participants, before.Work.Participants) {
		t.Fatal("the change reset items, attempts or participants")
	}
	if _, _, outs, err := after.Schedule(schedule); err != nil || len(outs) != 1 {
		t.Fatalf("the raised cap did not release the next turn: %v %v", outs, err)
	}

	// The same command again (Core leased it once more) is a receipt replay.
	proj.queue = []workstate.SiteCommand{limitsCommand(t, "cfg-1", before.Work.ConfigRevision, args)}
	if _, err := site.Execute(ctx, 10); err != nil || proj.acks[1].Outcome != workstate.AckAlreadyAccepted {
		t.Fatalf("repeat: %+v %v", proj.acks, err)
	}
	// A second change asked against the revision of before is a concurrent change: refused, nothing moves.
	proj.queue = []workstate.SiteCommand{limitsCommand(t, "cfg-2", before.Work.ConfigRevision, args)}
	if _, err := site.Execute(ctx, 10); err != nil || proj.acks[2].Outcome != workstate.AckRefused || proj.acks[2].Code != "conflict" {
		t.Fatalf("stale expectation: %+v %v", proj.acks, err)
	}
	// Invalid limits are refused before anything is stored.
	bad := args
	bad.ReconsiderMinMs = bad.ReconsiderMaxMs + 1
	proj.queue = []workstate.SiteCommand{limitsCommand(t, "cfg-3", revision, bad)}
	if _, err := site.Execute(ctx, 10); err != nil || proj.acks[3].Code != "invalid" {
		t.Fatalf("invalid limits: %+v %v", proj.acks, err)
	}
	final, err := store.Load(ctx, workID)
	if err != nil || final.Work.ConfigRevision != revision {
		t.Fatalf("refused commands moved the revision: %q %v", final.Work.ConfigRevision, err)
	}
}
