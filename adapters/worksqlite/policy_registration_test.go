package worksqlite_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/idgen"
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

type policyTestSigner struct{}

func (policyTestSigner) Sign(*http.Request, string) error { return nil }

func TestDurableRefusalAfterLostOutboxAckNeverPostsAgain(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	initial := sampleState()
	initial.Work.Limits.CooperatorTurnsPerHour = 6
	initial.Work.Participants = append(initial.Work.Participants, work.Participant{ID: work.CooperatorID, AgentID: "system:cooperator", Kind: work.ParticipantCooperator})
	if _, _, err := store.Apply(ctx, workID, "seed", "seed", fixedTransition(initial, sampleEvents(), nil)); err != nil {
		t.Fatal(err)
	}
	if err := store.SetCoop(ctx, workID); err != nil {
		t.Fatal(err)
	}
	change := workstate.ServicePolicyChange{PreviousRevision: initial.Work.ConfigRevision, PreviousPolicyDigest: "sha256:" + strings.Repeat("a", 64), CooperatorTurnsPerHour: 120}
	if _, err := workruntime.NewRegisterWork(store).Execute(ctx, workruntime.RegisterWorkRequest{CommandID: "raise-policy", Origin: threadcore.OriginHuman, Work: work.Work{ID: workID, OwnerID: "owner", ConfigRevision: "policy-120"}, PolicyChange: &change}); err != nil {
		t.Fatal(err)
	}
	var posts atomic.Int64
	var eligible atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		posts.Add(1)
		if !eligible.Load() {
			machinehttp.WriteError(w, wire.NewError(wire.CodeInvalidRequest, ""))
			return
		}
		machinehttp.WriteJSON(w, http.StatusOK, workbridgev1.RegisterResponse{Header: wire.V1(), WorkID: workID, ConfigRevision: "policy-120", ServiceLimits: &workbridgev1.ServiceLimits{CooperatorTurnsPerHour: 120}, PolicyAck: &workbridgev1.ServicePolicyAck{ServicePolicyChange: workbridgev1.ServicePolicyChange(change), PolicyDigest: "sha256:" + strings.Repeat("b", 64)}})
	}))
	defer srv.Close()
	newBridge := func() *workbridge.Bridge {
		bridge, err := workbridge.New(machinehttp.NewClient(srv.URL, time.Second, policyTestSigner{}), "host-1", store)
		if err != nil {
			t.Fatal(err)
		}
		return bridge
	}
	before, _ := store.Load(ctx, workID)
	err := newBridge().Register(ctx, before.Work)
	refusal, ok := errors.AsType[*workstate.PolicyRegistrationRefusedError](err)
	if !ok {
		t.Fatalf("first Core refusal: %v", err)
	}
	if err := store.RefusePolicyRegistration(ctx, workID, "policy-120", refusal.Reason); err != nil {
		t.Fatal(err)
	}
	// Crash before Ack leaves the outbox row, while Core's mutable eligibility now permits the request.
	closeStore(t, store)
	store = openStore(t, dir)
	defer closeStore(t, store)
	eligible.Store(true)
	deliver := workruntime.NewDeliver(store, store, newBridge(), nil, nil)
	for i := range 2 {
		result, err := deliver.Execute(ctx)
		if err != nil || len(result.Failed) != 0 || result.Acked != 1-i {
			t.Fatalf("recovered refusal delivery %d: %+v %v", i, result, err)
		}
	}
	after, _ := store.Load(ctx, workID)
	if posts.Load() != 1 || !reflect.DeepEqual(after, before) {
		t.Fatalf("durable refusal retried a network effect or changed old state: posts=%d", posts.Load())
	}
}

type cooperativePolicyAssembly struct{}

func (cooperativePolicyAssembly) Assembly(_ context.Context, _, revision string) (workbridgev1.AssemblyResponse, error) {
	return workbridgev1.AssemblyResponse{
		Revision: revision, RepresentativeID: "p1",
		Participants: []workbridgev1.AssemblyParticipant{{ParticipantID: "p1", AgentID: "agent-1", Roles: []string{"worker"}, DefaultRole: "worker"}},
		Roles:        []workbridgev1.AssemblyRole{{Key: "worker", Workspace: workbridgev1.WorkspaceNone}},
		Service:      []workbridgev1.ServiceParticipant{{ParticipantID: work.CooperatorID, AgentID: "system:cooperator", Kind: "cooperator"}},
	}, nil
}

func ackPolicyTestRegistrations(t *testing.T, store *worksqlite.Store) {
	t.Helper()
	rows, err := store.Pending(context.Background(), 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if err := store.Ack(context.Background(), row.ID); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCooperativeAssemblyLegacyReceiptsSurvivePolicyAck(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	assembly := func() *workruntime.RegisterAssembly {
		return workruntime.NewRegisterAssembly(cooperativePolicyAssembly{}, workruntime.NewRegisterWork(store), store, store, workruntime.FolderPolicy{})
	}
	first := workruntime.RegisterAssemblyRequest{WorkID: workID, OwnerID: "owner", Revision: "asm-0", CommandID: "register-asm-0"}
	initial, err := assembly().Execute(ctx, first)
	if err != nil || initial.State.Work.Limits.CooperatorTurnsPerHour != 0 {
		t.Fatalf("initial zero-derived registration: %+v %v", initial, err)
	}
	if err := store.SetServiceLimits(ctx, workID, work.Limits{CooperatorTurnsPerHour: 6}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetCoop(ctx, workID); err != nil {
		t.Fatal(err)
	}
	ackPolicyTestRegistrations(t, store)
	second := first
	second.Revision, second.CommandID = "asm-1", "register-asm-1"
	legacy, err := assembly().Execute(ctx, second)
	if err != nil || legacy.State.Work.Limits.CooperatorTurnsPerHour != 6 {
		t.Fatalf("ordinary cooperative registration with frozen six: %+v %v", legacy, err)
	}
	ackPolicyTestRegistrations(t, store)
	// A different command for the confirmed assembly is a no-op with the acknowledged six-turn policy.
	noop := second
	noop.CommandID = "same-assembly-new-command"
	beforeNoop, _ := store.Load(ctx, workID)
	if res, err := assembly().Execute(ctx, noop); err != nil || !res.Receipt.Applied || !reflect.DeepEqual(res.State, beforeNoop) {
		t.Fatalf("same current assembly new command: %+v %v", res, err)
	}
	change := workstate.ServicePolicyChange{PreviousRevision: "asm-1", PreviousPolicyDigest: "sha256:" + strings.Repeat("a", 64), CooperatorTurnsPerHour: 120}
	if _, err := workruntime.NewRegisterWork(store).Execute(ctx, workruntime.RegisterWorkRequest{CommandID: "raise-policy", Origin: threadcore.OriginHuman, Work: work.Work{ID: workID, OwnerID: "owner", ConfigRevision: "policy-120"}, PolicyChange: &change}); err != nil {
		t.Fatal(err)
	}
	if err := store.ConfirmPolicyRegistration(ctx, workID, "policy-120", workstate.ServicePolicyAck{ServicePolicyChange: change, PolicyDigest: "sha256:" + strings.Repeat("b", 64)}); err != nil {
		t.Fatal(err)
	}
	ackPolicyTestRegistrations(t, store)
	closeStore(t, store)
	store = openStore(t, dir)
	defer closeStore(t, store)
	before, _ := store.Load(ctx, workID)
	for _, original := range []workruntime.RegisterAssemblyRequest{first, second, noop} {
		res, err := assembly().Execute(ctx, original)
		if err != nil || !res.Receipt.Replayed || !reflect.DeepEqual(res.State, before) {
			t.Fatalf("exact old cooperative command %s replay: %+v %v", original.CommandID, res, err)
		}
		changed := original
		changed.MaxAttempts = 4
		if _, err := assembly().Execute(ctx, changed); !errors.Is(err, workstate.ErrFingerprintMismatch) {
			t.Fatalf("changed arguments under %s accepted: %v", original.CommandID, err)
		}
	}
	stale := second
	stale.CommandID = "new-command-for-old-assembly"
	if _, err := assembly().Execute(ctx, stale); !errors.Is(err, workruntime.ErrHistoricalPolicyRevision) {
		t.Fatalf("new historical assembly command: %v", err)
	}
	current := first
	current.Revision, current.CommandID = "asm-2", "fresh-assembly"
	if _, err := assembly().Execute(ctx, current); err != nil {
		t.Fatal(err)
	}
	ackPolicyTestRegistrations(t, store)
	current.CommandID = "same-current-assembly-at-120"
	before, _ = store.Load(ctx, workID)
	if res, err := assembly().Execute(ctx, current); err != nil || !reflect.DeepEqual(res.State, before) || res.State.Work.Limits.CooperatorTurnsPerHour != 120 {
		t.Fatalf("same current assembly at 120: %+v %v", res, err)
	}
	// A later accepted policy must retain both six and 120 for exact historical receipts.
	laterChange := workstate.ServicePolicyChange{PreviousRevision: "asm-2", PreviousPolicyDigest: "sha256:" + strings.Repeat("b", 64), CooperatorTurnsPerHour: 240}
	if _, err := workruntime.NewRegisterWork(store).Execute(ctx, workruntime.RegisterWorkRequest{CommandID: "raise-policy-again", Origin: threadcore.OriginHuman, Work: work.Work{ID: workID, OwnerID: "owner", ConfigRevision: "policy-240"}, PolicyChange: &laterChange}); err != nil {
		t.Fatal(err)
	}
	if err := store.ConfirmPolicyRegistration(ctx, workID, "policy-240", workstate.ServicePolicyAck{ServicePolicyChange: laterChange, PolicyDigest: "sha256:" + strings.Repeat("c", 64)}); err != nil {
		t.Fatal(err)
	}
	ackPolicyTestRegistrations(t, store)
	before, _ = store.Load(ctx, workID)
	for _, original := range []workruntime.RegisterAssemblyRequest{first, second, noop, current} {
		res, err := assembly().Execute(ctx, original)
		if err != nil || !res.Receipt.Replayed || !reflect.DeepEqual(res.State, before) {
			t.Fatalf("receipt %s after second policy ACK: %+v %v", original.CommandID, res, err)
		}
		changed := original
		changed.OwnerID = "another-owner"
		if _, err := assembly().Execute(ctx, changed); !errors.Is(err, workstate.ErrFingerprintMismatch) {
			t.Fatalf("changed owner under %s accepted: %v", original.CommandID, err)
		}
	}
}

func TestPolicyRegistrationRaisesExhaustedCapOnlyAfterMatchingAck(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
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
	if err := store.SetCoop(ctx, workID); err != nil {
		t.Fatal(err)
	}
	before, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	schedule := work.ScheduleInput{CommandRef: "schedule", Origin: threadcore.OriginSystem, NowMs: 9_001_000, ParticipantID: work.CooperatorID, Attempts: []work.AttemptSlot{{AttemptID: "new", ExecutionRequestID: "new-req"}}}
	if _, _, outs, err := before.Schedule(schedule); err != nil || len(outs) != 0 {
		t.Fatalf("exhausted six turns: outs=%v err=%v", outs, err)
	}
	change := workstate.ServicePolicyChange{PreviousRevision: before.Work.ConfigRevision, PreviousPolicyDigest: "sha256:" + strings.Repeat("a", 64), CooperatorTurnsPerHour: 120}
	request := workruntime.RegisterWorkRequest{CommandID: "raise-cap", Origin: threadcore.OriginHuman, Work: work.Work{ID: workID, OwnerID: "owner", ConfigRevision: "policy-120"}, PolicyChange: &change}
	result, err := workruntime.NewRegisterWork(store).Execute(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	if result.State.Work.Limits.CooperatorTurnsPerHour != 6 {
		t.Fatal("cap changed before Core ACK")
	}
	replay, err := workruntime.NewRegisterWork(store).Execute(ctx, request)
	if err != nil || !replay.Receipt.Replayed {
		t.Fatalf("command replay: %+v %v", replay.Receipt, err)
	}
	closeStore(t, store)
	store = openStore(t, dir)
	defer closeStore(t, store)
	got, found, err := store.PolicyRegistration(ctx, workID, "policy-120")
	if err != nil || !found || !reflect.DeepEqual(got.Change, change) || got.Digest != "" || got.RefusalCode != "" {
		t.Fatalf("durable request: %+v %v %v", got, found, err)
	}
	ack := workstate.ServicePolicyAck{ServicePolicyChange: change, PolicyDigest: "sha256:" + strings.Repeat("b", 64)}
	bad := ack
	bad.PreviousPolicyDigest = "sha256:" + strings.Repeat("c", 64)
	if err := store.ConfirmPolicyRegistration(ctx, workID, "policy-120", bad); err == nil {
		t.Fatal("mismatched ACK accepted")
	}
	for range 2 {
		if err := store.ConfirmPolicyRegistration(ctx, workID, "policy-120", ack); err != nil {
			t.Fatal(err)
		}
	}
	after, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Work.Limits.CooperatorTurnsPerHour != 120 {
		t.Fatal("confirmed cap missing")
	}
	// The changed limits gave the work a revision of its own; the commands of its roles are still those of the assembly it runs on.
	if err := store.SetRoleToolsStale(ctx, workID, true); err != nil {
		t.Fatal(err)
	}
	if stale, err := store.StaleRoleTools(ctx, workID); err != nil || len(stale) != 1 || stale[0].Revision != before.Work.ConfigRevision {
		t.Fatalf("the assembly to read the commands from: %+v, %v, want %q", stale, err, before.Work.ConfigRevision)
	}
	limits := after.Work.Limits
	limits.CooperatorTurnsPerHour = before.Work.Limits.CooperatorTurnsPerHour
	if !reflect.DeepEqual(limits, before.Work.Limits) || !reflect.DeepEqual(after.Attempts, before.Attempts) || !reflect.DeepEqual(after.Progress, before.Progress) || !reflect.DeepEqual(after.Items, before.Items) || !reflect.DeepEqual(after.Work.Participants, before.Work.Participants) {
		t.Fatal("policy revision changed history, progress, grants or another limit")
	}
	next, _, outs, err := after.Schedule(schedule)
	if err != nil || len(outs) != 1 {
		t.Fatalf("120 cap did not release next turn: %v %v", outs, err)
	}
	if next.Attempts[len(next.Attempts)-1].Snapshot.ConfigRevision != "policy-120" {
		t.Fatal("new turn did not use new revision")
	}
	bad = ack
	bad.PolicyDigest = "sha256:" + strings.Repeat("d", 64)
	if err := store.ConfirmPolicyRegistration(ctx, workID, "policy-120", bad); err == nil {
		t.Fatal("conflicting replay ACK accepted")
	}
	later := after.Work
	later.ConfigRevision = "next-assembly"
	if _, _, err := store.Apply(ctx, workID, "next-revision", "next-revision", func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.Reconfigure(work.ReconfigureInput{CommandRef: "next-revision", Origin: threadcore.OriginHuman, Work: later})
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.ConfirmPolicyRegistration(ctx, workID, "policy-120", ack); err == nil {
		t.Fatal("stale ACK accepted after later revision")
	}
}

// reconfiguringScheduleStore changes revision after a scheduler read, exercising its transaction-time guard.
type reconfiguringScheduleStore struct {
	*worksqlite.Store
	afterLoad func()
}

func (s *reconfiguringScheduleStore) Load(ctx context.Context, id string) (work.State, error) {
	st, err := s.Store.Load(ctx, id)
	if s.afterLoad != nil {
		f := s.afterLoad
		s.afterLoad = nil
		f()
	}
	return st, err
}

func TestPolicyRegistrationRefusalIsDurableAndRecoverable(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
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
	if err := store.SetCoop(ctx, workID); err != nil {
		t.Fatal(err)
	}
	before, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	priorDigest := "sha256:" + strings.Repeat("a", 64)
	badChange := workstate.ServicePolicyChange{PreviousRevision: before.Work.ConfigRevision, PreviousPolicyDigest: priorDigest, CooperatorTurnsPerHour: 120}
	_, err = workruntime.NewRegisterWork(store).Execute(ctx, workruntime.RegisterWorkRequest{
		CommandID: "bad-policy", Origin: threadcore.OriginHuman,
		Work: work.Work{ID: workID, OwnerID: "owner", ConfigRevision: "policy-120"}, PolicyChange: &badChange,
	})
	if err != nil {
		t.Fatal(err)
	}
	queued, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RefusePolicyRegistration(ctx, workID, "policy-120", "policy_digest_mismatch"); err != nil {
		t.Fatal(err)
	}
	got, found, err := store.PolicyRegistration(ctx, workID, "policy-120")
	if err != nil || !found || got.Digest != "" || got.RefusalCode != "policy_digest_mismatch" {
		t.Fatalf("terminal refusal = %+v found=%v err=%v", got, found, err)
	}
	refusedState, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	if refusedState.Work.Limits.CooperatorTurnsPerHour != 6 || !reflect.DeepEqual(refusedState.Attempts, queued.Attempts) || !reflect.DeepEqual(refusedState.Progress, queued.Progress) || !reflect.DeepEqual(refusedState.Signals, queued.Signals) || !reflect.DeepEqual(refusedState.Items, queued.Items) || !reflect.DeepEqual(refusedState.Work.Participants, queued.Work.Participants) {
		t.Fatal("final refusal changed the prior cap, attempts, progress, signals, items or grants")
	}
	history, err := store.PolicyRegistrationHistory(ctx, workID)
	if err != nil || len(history) != 1 || history[0].Revision != "policy-120" || history[0].RefusalCode != "policy_digest_mismatch" {
		t.Fatalf("refusal history before restart = %+v err=%v", history, err)
	}
	pending, err := store.Pending(ctx, 10)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending refused registration = %d err=%v", len(pending), err)
	}
	if err := store.Ack(ctx, pending[0].ID); err != nil {
		t.Fatalf("ack durable refusal outcome: %v", err)
	}
	closeStore(t, store)
	store = openStore(t, dir)
	defer closeStore(t, store)
	replay, err := workruntime.NewRegisterWork(store).Execute(ctx, workruntime.RegisterWorkRequest{
		CommandID: "bad-policy", Origin: threadcore.OriginHuman,
		Work: work.Work{ID: workID, OwnerID: "owner", ConfigRevision: "policy-120"}, PolicyChange: &badChange,
	})
	if err != nil || !replay.Receipt.Replayed || replay.Receipt.Refusal != "" {
		t.Fatalf("original request receipt changed after Core refusal: %+v err=%v", replay.Receipt, err)
	}

	_, err = workruntime.NewSchedule(store, idgen.NewRandom()).Execute(ctx, workruntime.ScheduleRequest{WorkID: workID, Origin: threadcore.OriginSystem})
	if err == nil || !strings.Contains(err.Error(), "--expect-policy-digest") || !strings.Contains(err.Error(), "--command-id") {
		t.Fatalf("refused policy did not give a supported recovery command: %v", err)
	}
	stillRefused, err := store.Load(ctx, workID)
	if err != nil || !reflect.DeepEqual(stillRefused.Attempts, queued.Attempts) || stillRefused.Work.Limits.CooperatorTurnsPerHour != 6 {
		t.Fatalf("scheduling after refusal changed attempts or cap: err=%v", err)
	}

	// The rejected local target is not the Core predecessor. Recovery uses that authoritative predecessor and a fresh target.
	correctedChange := workstate.ServicePolicyChange{PreviousRevision: before.Work.ConfigRevision, PreviousPolicyDigest: priorDigest, CooperatorTurnsPerHour: 120}
	_, err = workruntime.NewRegisterWork(store).Execute(ctx, workruntime.RegisterWorkRequest{
		CommandID: "corrected-policy", Origin: threadcore.OriginHuman,
		Work: work.Work{ID: workID, OwnerID: "owner", ConfigRevision: "policy-121"}, PolicyChange: &correctedChange,
	})
	if err != nil {
		t.Fatalf("corrected policy registration: %v", err)
	}
	beforeAck, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	if beforeAck.Work.Limits.CooperatorTurnsPerHour != 6 || !reflect.DeepEqual(beforeAck.Attempts, queued.Attempts) || !reflect.DeepEqual(beforeAck.Progress, queued.Progress) {
		t.Fatal("corrected request applied its cap early or changed historical work state")
	}
	ack := workstate.ServicePolicyAck{ServicePolicyChange: correctedChange, PolicyDigest: "sha256:" + strings.Repeat("b", 64)}
	if err := store.ConfirmPolicyRegistration(ctx, workID, "policy-121", ack); err != nil {
		t.Fatal(err)
	}
	pending, err = store.Pending(ctx, 10)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending corrected registration = %d err=%v", len(pending), err)
	}
	if err := store.Ack(ctx, pending[0].ID); err != nil {
		t.Fatalf("ack corrected registration: %v", err)
	}
	history, err = store.PolicyRegistrationHistory(ctx, workID)
	if err != nil || len(history) != 2 || history[0].Revision != "policy-120" || history[0].RefusalCode != "policy_digest_mismatch" || history[1].Revision != "policy-121" || history[1].Digest != ack.PolicyDigest {
		t.Fatalf("refusal outcome was not retained after recovery: %+v err=%v", history, err)
	}
	confirmed, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	if confirmed.Work.Limits.CooperatorTurnsPerHour != 120 || !reflect.DeepEqual(confirmed.Attempts, queued.Attempts) || !reflect.DeepEqual(confirmed.Progress, queued.Progress) || !reflect.DeepEqual(confirmed.Signals, queued.Signals) || !reflect.DeepEqual(confirmed.Items, queued.Items) || !reflect.DeepEqual(confirmed.Work.Participants, queued.Work.Participants) {
		t.Fatal("matching recovery ACK did not preserve history, counters, progress and grants")
	}
	var sawConfirmedOutcome, sawPolicyRevision bool
	oldAssembly := confirmed.Work
	oldAssembly.ConfigRevision = before.Work.ConfigRevision
	_, _, err = store.ApplyWithFolder(ctx, workID, "stale-assembly", "stale-assembly", func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.Reconfigure(work.ReconfigureInput{CommandRef: "stale-assembly", Origin: threadcore.OriginHuman, Work: oldAssembly})
	}, "", nil, nil, func(ctx context.Context, history workstate.PolicyRevisionHistoryReader, queued bool) error {
		if queued {
			return errors.New("the test unexpectedly kept the confirmed policy registration queued")
		}
		outcomes, err := history.PolicyRegistrationHistory(ctx, workID)
		if err != nil {
			return err
		}
		revisions, err := history.WorkConfigRevisions(ctx, workID)
		if err != nil {
			return err
		}
		for _, outcome := range outcomes {
			sawConfirmedOutcome = sawConfirmedOutcome || (outcome.Revision == "policy-121" && outcome.Digest == ack.PolicyDigest)
		}
		for _, revision := range revisions {
			sawPolicyRevision = sawPolicyRevision || revision == "policy-121"
		}
		return workruntime.ErrHistoricalPolicyRevision
	})
	if !errors.Is(err, workruntime.ErrHistoricalPolicyRevision) || !sawConfirmedOutcome || !sawPolicyRevision {
		t.Fatalf("transaction guard did not read confirmed policy history: err=%v outcome=%v revision=%v", err, sawConfirmedOutcome, sawPolicyRevision)
	}
	stillConfirmed, err := store.Load(ctx, workID)
	if err != nil || stillConfirmed.Work.ConfigRevision != "policy-121" || stillConfirmed.Work.Limits.CooperatorTurnsPerHour != 120 || !reflect.DeepEqual(stillConfirmed.Attempts, confirmed.Attempts) {
		t.Fatalf("stale activation changed the confirmed work: %+v err=%v", stillConfirmed.Work, err)
	}
}

func TestPolicyRegistrationHoldsNewSchedulingUntilAckAndRejectsStaleRead(t *testing.T) {
	ctx := context.Background()
	store := openStore(t, dataDir(t))
	defer closeStore(t, store)
	initial := sampleState()
	initial.Items[0].State = work.ItemReady
	if _, _, err := store.Apply(ctx, workID, "seed", "seed", fixedTransition(initial, sampleEvents(), nil)); err != nil {
		t.Fatal(err)
	}
	if err := store.SetCoop(ctx, workID); err != nil {
		t.Fatal(err)
	}
	change := workstate.ServicePolicyChange{PreviousRevision: initial.Work.ConfigRevision, PreviousPolicyDigest: "sha256:" + strings.Repeat("a", 64), CooperatorTurnsPerHour: 120}
	revise := func() {
		_, err := workruntime.NewRegisterWork(store).Execute(ctx, workruntime.RegisterWorkRequest{CommandID: "raise", Origin: threadcore.OriginHuman, Work: work.Work{ID: workID, OwnerID: "owner", ConfigRevision: "policy-120"}, PolicyChange: &change})
		if err != nil {
			t.Fatal(err)
		}
	}
	concurrent := &reconfiguringScheduleStore{Store: store, afterLoad: revise}
	if _, err := workruntime.NewSchedule(concurrent, idgen.NewRandom()).Execute(ctx, workruntime.ScheduleRequest{WorkID: workID, Origin: threadcore.OriginSystem}); err != nil {
		t.Fatal(err)
	}
	st, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Attempts) != len(initial.Attempts) {
		t.Fatal("stale schedule read started an attempt after revision change")
	}
	if _, err := workruntime.NewSchedule(store, idgen.NewRandom()).Execute(ctx, workruntime.ScheduleRequest{WorkID: workID, Origin: threadcore.OriginSystem}); err != nil {
		t.Fatal(err)
	}
	st, err = store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Attempts) != len(initial.Attempts) {
		t.Fatal("pending policy without ACK started an attempt despite available headroom")
	}
}
