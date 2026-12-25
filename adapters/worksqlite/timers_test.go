package worksqlite_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

func registerDutyTimerWork(t *testing.T, store *worksqlite.Store, id, owner string) {
	t.Helper()
	w := work.Work{
		ID: id, OwnerID: owner, RepresentativeID: "coordinator", ConfigRevision: "timer-test-v1",
		Participants: []work.Participant{{ID: "coordinator", AgentID: "timer-test-agent", Roles: []string{"coordinator"}, DefaultRole: "coordinator"}},
		Roles:        []work.RoleSpec{{Key: "coordinator", Duty: true}},
		Limits:       work.Limits{MaxParallelPerParticipant: 1, MaxAttempts: 1},
	}
	if _, err := workruntime.NewRegisterWork(store).Execute(context.Background(), workruntime.RegisterWorkRequest{
		CommandID: "register-" + id, Origin: threadcore.OriginSystem, Work: w,
	}); err != nil {
		t.Fatalf("register duty timer work %q: %v", id, err)
	}
}

type failTimerCompletion struct {
	workstate.TimerRepository
}

func (failTimerCompletion) CompleteTimer(context.Context, workstate.TimerRecord) error {
	return errors.New("simulated process loss after duty commit")
}

func TestTimerScheduleIsStableAndOwnerBudgetIsAtomicAcrossWorks(t *testing.T) {
	ctx := context.Background()
	store := openStore(t, dataDir(t))
	defer closeStore(t, store)
	registerDutyTimerWork(t, store, "timer-work-a", "owner-timers")
	registerDutyTimerWork(t, store, "timer-work-b", "owner-timers")
	now := testClock().at
	due := now.Add(time.Hour)

	first, err := store.ScheduleTimer(ctx, "timer-work-a", "same-id", "remind", due, now)
	if err != nil || first.Status != workstate.TimerStatusPending || first.OwnerID != "owner-timers" {
		t.Fatalf("schedule: %+v, %v", first, err)
	}
	replay, err := store.ScheduleTimer(ctx, "timer-work-a", "same-id", "remind", due, now)
	if err != nil || replay != first {
		t.Fatalf("exact schedule replay = %+v, %v; want %+v", replay, err, first)
	}
	replay, err = store.ScheduleTimer(ctx, "timer-work-a", "same-id", "remind", due, due.Add(time.Second))
	if err != nil || replay != first {
		t.Fatalf("late exact schedule replay = %+v, %v; want %+v", replay, err, first)
	}
	if _, err := store.ScheduleTimer(ctx, "timer-work-a", "already-due", "remind", due, due); !errors.Is(err, workstate.ErrTimerNotFuture) {
		t.Fatalf("new timer with a past due time: %v", err)
	}
	if _, err := store.ScheduleTimer(ctx, "timer-work-a", "same-id", "changed", due, now); !errors.Is(err, workstate.ErrFingerprintMismatch) {
		t.Fatalf("same id with another payload: %v", err)
	}
	if _, err := store.ScheduleTimer(ctx, "not-registered", "new-id", "remind", due, now); !errors.Is(err, workstate.ErrUnknownWork) {
		t.Fatalf("timer for an unregistered work: %v", err)
	}

	var wg sync.WaitGroup
	results := make(chan error, workstate.TimerPendingPerOwnerLimit+8)
	for i := 0; i < cap(results); i++ {
		i := i
		wg.Go(func() {
			workID := "timer-work-a"
			if i%2 == 1 {
				workID = "timer-work-b"
			}
			_, err := store.ScheduleTimer(ctx, workID, fmt.Sprintf("competing-%02d", i), "remind", due, now)
			results <- err
		})
	}
	wg.Wait()
	close(results)
	accepted, refused := 1, 0 // same-id already occupies one active slot.
	for err := range results {
		switch {
		case err == nil:
			accepted++
		case errors.Is(err, workstate.ErrTimerLimit):
			refused++
		default:
			t.Fatalf("competing schedule returned %v", err)
		}
	}
	if accepted != workstate.TimerPendingPerOwnerLimit || refused != 9 {
		t.Fatalf("owner budget accepted %d and refused %d schedules; want %d accepted total", accepted, refused, workstate.TimerPendingPerOwnerLimit)
	}
	activeA, err := store.ActiveTimers(ctx, "timer-work-a")
	if err != nil {
		t.Fatal(err)
	}
	activeB, err := store.ActiveTimers(ctx, "timer-work-b")
	if err != nil {
		t.Fatal(err)
	}
	if len(activeA)+len(activeB) != workstate.TimerPendingPerOwnerLimit {
		t.Fatalf("owner active timers across works = %d, want %d", len(activeA)+len(activeB), workstate.TimerPendingPerOwnerLimit)
	}
}

func TestTimerCancellationClaimRetryAndAttemptLimit(t *testing.T) {
	ctx := context.Background()
	store := openStore(t, dataDir(t))
	defer closeStore(t, store)
	registerDutyTimerWork(t, store, "timer-work", "timer-owner")
	now := testClock().at
	due := now.Add(time.Minute)
	if _, err := store.ScheduleTimer(ctx, "timer-work", "cancel-me", "remind", due, now); err != nil {
		t.Fatal(err)
	}
	if claimed, err := store.ClaimDueTimers(ctx, due.Add(-time.Nanosecond), workstate.TimerEvaluationBatchLimit); err != nil || len(claimed) != 0 {
		t.Fatalf("claim before due: %+v, %v", claimed, err)
	}
	cancelled, err := store.CancelTimer(ctx, "timer-work", "cancel-me")
	if err != nil || cancelled.Status != workstate.TimerStatusCancelled {
		t.Fatalf("cancel pending timer = %+v, %v", cancelled, err)
	}
	if again, err := store.CancelTimer(ctx, "timer-work", "cancel-me"); err != nil || again.Status != workstate.TimerStatusCancelled {
		t.Fatalf("repeat cancel = %+v, %v", again, err)
	}
	if _, err := store.Timer(ctx, "timer-work", "missing"); !errors.Is(err, workstate.ErrTimerNotFound) {
		t.Fatalf("inspect missing timer: %v", err)
	}

	if _, err := store.ScheduleTimer(ctx, "timer-work", "retry-me", "remind", due, now); err != nil {
		t.Fatal(err)
	}
	claimed, err := store.ClaimDueTimers(ctx, due, workstate.TimerEvaluationBatchLimit)
	if err != nil || len(claimed) != 1 || claimed[0].Attempts != 1 || claimed[0].SettlementOnly || claimed[0].Status != workstate.TimerStatusDispatching {
		t.Fatalf("first due claim = %+v, %v", claimed, err)
	}
	if _, err := store.CancelTimer(ctx, "timer-work", "retry-me"); !errors.Is(err, workstate.ErrTimerNotCancelable) {
		t.Fatalf("cancel after dispatch began: %v", err)
	}
	if claimed, err := store.ClaimDueTimers(ctx, claimed[0].RetryAt.Add(-time.Nanosecond), workstate.TimerEvaluationBatchLimit); err != nil || len(claimed) != 0 {
		t.Fatalf("retry before backoff: %+v, %v", claimed, err)
	}

	for wantAttempt := 2; wantAttempt <= workstate.TimerDeliveryMaxAttempts; wantAttempt++ {
		current, err := store.Timer(ctx, "timer-work", "retry-me")
		if err != nil {
			t.Fatal(err)
		}
		claimed, err = store.ClaimDueTimers(ctx, current.RetryAt, workstate.TimerEvaluationBatchLimit)
		if err != nil || len(claimed) != 1 || claimed[0].Attempts != wantAttempt || claimed[0].SettlementOnly {
			t.Fatalf("claim attempt %d = %+v, %v", wantAttempt, claimed, err)
		}
	}
	current, err := store.Timer(ctx, "timer-work", "retry-me")
	if err != nil {
		t.Fatal(err)
	}
	exhausted, err := store.ClaimDueTimers(ctx, current.RetryAt, workstate.TimerEvaluationBatchLimit)
	if err != nil || len(exhausted) != 1 || exhausted[0].Attempts != workstate.TimerDeliveryMaxAttempts || !exhausted[0].SettlementOnly {
		t.Fatalf("claim for receipt reconciliation after bounded attempts = %+v, %v", exhausted, err)
	}
	failed, err := store.SettleExhaustedTimer(ctx, exhausted[0], strings.Repeat("a", 64))
	if err != nil || failed.Status != workstate.TimerStatusFailed || failed.FailureCode != workv1.TimerFailureAttemptsExhausted {
		t.Fatalf("exhausted timer = %+v, %v", failed, err)
	}
	if claimed, err := store.ClaimDueTimers(ctx, current.RetryAt.Add(time.Hour), workstate.TimerEvaluationBatchLimit); err != nil || len(claimed) != 0 {
		t.Fatalf("terminal timer claimed again = %+v, %v", claimed, err)
	}
}

func TestTimerLastDutyEnqueueSurvivesRestartBeforeSettlement(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	registerDutyTimerWork(t, store, "timer-work", "timer-owner")
	clock := &timerTestClock{at: testClock().at}
	manager := workruntime.NewTimerScheduler(store, store, clock)
	due := clock.at.Add(time.Minute)
	timer, err := manager.Schedule(ctx, "timer-work", workv1.TimerSchedulePayload{
		EventID: "stable-reminder", At: due.Format(time.RFC3339Nano), Text: "review the latest update",
	})
	if err != nil || timer.Status != workstate.TimerStatusPending {
		t.Fatalf("schedule timer = %+v, %v", timer, err)
	}
	clock.at = due
	var claimed []workstate.TimerRecord
	for attempt := 1; attempt < workstate.TimerDeliveryMaxAttempts; attempt++ {
		claimed, err = store.ClaimDueTimers(ctx, clock.at, workstate.TimerEvaluationBatchLimit)
		if err != nil || len(claimed) != 1 || claimed[0].Attempts != attempt || claimed[0].SettlementOnly {
			t.Fatalf("claim due timer attempt %d: %+v, %v", attempt, claimed, err)
		}
		clock.at = claimed[0].RetryAt
	}
	manager = workruntime.NewTimerScheduler(store, failTimerCompletion{TimerRepository: store}, clock)
	result, err := manager.DispatchDue(ctx)
	if err == nil || result.Delivered != 0 {
		t.Fatalf("attempt five should execute then fail its timer settlement: %+v, %v", result, err)
	}
	first, err := store.Load(ctx, "timer-work")
	if err != nil || len(first.Items) != 1 || len(first.Messages) != 1 || first.Messages[0].AuthorID != workruntime.DutyAuthorID {
		t.Fatalf("fifth duty attempt was not committed before simulated crash: %+v, %v", first, err)
	}
	current, err := store.Timer(ctx, "timer-work", "stable-reminder")
	if err != nil || current.Attempts != workstate.TimerDeliveryMaxAttempts || current.Status != workstate.TimerStatusDispatching {
		t.Fatalf("timer after lost settlement = %+v, %v", current, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	clock.at = current.RetryAt
	store = openStore(t, dir)
	defer closeStore(t, store)
	manager = workruntime.NewTimerScheduler(store, store, clock)
	result, err = manager.DispatchDue(ctx)
	if err != nil || result.Delivered != 1 {
		t.Fatalf("recovery dispatch = %+v, %v", result, err)
	}
	after, err := store.Load(ctx, "timer-work")
	if err != nil || len(after.Items) != 1 || len(after.Messages) != 1 {
		t.Fatalf("duty replay created a duplicate: %d items, %d messages, %v", len(after.Items), len(after.Messages), err)
	}
	timer, err = manager.Inspect(ctx, "timer-work", "stable-reminder")
	if err != nil || timer.Status != workstate.TimerStatusDelivered || timer.Attempts != workstate.TimerDeliveryMaxAttempts {
		t.Fatalf("recovered timer = %+v, %v", timer, err)
	}
}

func TestTimerRecoveryUsesReceiptBeforeCheckingRemovedDutyRole(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	registerDutyTimerWork(t, store, "timer-work", "timer-owner")
	clock := &timerTestClock{at: testClock().at}
	manager := workruntime.NewTimerScheduler(store, store, clock)
	due := clock.at.Add(time.Minute)
	if _, err := manager.Schedule(ctx, "timer-work", workv1.TimerSchedulePayload{
		EventID: "role-removed-after-commit", At: due.Format(time.RFC3339Nano), Text: "review this work",
	}); err != nil {
		t.Fatal(err)
	}
	claimed, err := store.ClaimDueTimers(ctx, due, workstate.TimerEvaluationBatchLimit)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("claim due timer: %+v, %v", claimed, err)
	}
	if _, err := workruntime.NewDuty(store).Execute(ctx, workruntime.DutyRequest{
		WorkID: "timer-work", EventID: claimed[0].EventID, Text: claimed[0].Text,
	}); err != nil {
		t.Fatalf("commit duty event before simulated crash: %v", err)
	}
	workWithoutDuty := work.Work{
		ID: "timer-work", OwnerID: "timer-owner", RepresentativeID: "coordinator", ConfigRevision: "timer-test-v2",
		Participants: []work.Participant{{ID: "coordinator", AgentID: "timer-test-agent", Roles: []string{"coordinator"}, DefaultRole: "coordinator"}},
		Roles:        []work.RoleSpec{{Key: "coordinator"}},
		Limits:       work.Limits{MaxParallelPerParticipant: 1, MaxAttempts: 1},
	}
	if _, err := workruntime.NewRegisterWork(store).Execute(ctx, workruntime.RegisterWorkRequest{
		CommandID: "remove-duty-after-commit", Origin: threadcore.OriginSystem, Work: workWithoutDuty, Reconfigure: true,
	}); err != nil {
		t.Fatalf("remove the duty role after commit: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	clock.at = claimed[0].RetryAt
	store = openStore(t, dir)
	defer closeStore(t, store)
	manager = workruntime.NewTimerScheduler(store, store, clock)
	result, err := manager.DispatchDue(ctx)
	if err != nil || result.Delivered != 1 || result.Failed != 0 {
		t.Fatalf("recovery after removing duty role = %+v, %v", result, err)
	}
	after, err := store.Load(ctx, "timer-work")
	if err != nil || len(after.Items) != 1 || len(after.Messages) != 1 {
		t.Fatalf("recovery changed the duty enqueue: %d items, %d messages, %v", len(after.Items), len(after.Messages), err)
	}
	timer, err := manager.Inspect(ctx, "timer-work", "role-removed-after-commit")
	if err != nil || timer.Status != workstate.TimerStatusDelivered || timer.Attempts != 2 {
		t.Fatalf("timer after role removal recovery = %+v, %v", timer, err)
	}
}

func TestExhaustedTimerDoesNotAdoptAConflictingDutyReceipt(t *testing.T) {
	ctx := context.Background()
	store := openStore(t, dataDir(t))
	defer closeStore(t, store)
	registerDutyTimerWork(t, store, "timer-work", "timer-owner")
	clock := &timerTestClock{at: testClock().at}
	manager := workruntime.NewTimerScheduler(store, store, clock)
	due := clock.at.Add(time.Minute)
	if _, err := manager.Schedule(ctx, "timer-work", workv1.TimerSchedulePayload{
		EventID: "conflicting-receipt", At: due.Format(time.RFC3339Nano), Text: "timer reminder",
	}); err != nil {
		t.Fatal(err)
	}
	clock.at = due
	var claimed []workstate.TimerRecord
	var err error
	for attempt := 1; attempt <= workstate.TimerDeliveryMaxAttempts; attempt++ {
		claimed, err = store.ClaimDueTimers(ctx, clock.at, workstate.TimerEvaluationBatchLimit)
		if err != nil || len(claimed) != 1 || claimed[0].Attempts != attempt {
			t.Fatalf("claim attempt %d: %+v, %v", attempt, claimed, err)
		}
		if attempt < workstate.TimerDeliveryMaxAttempts {
			clock.at = claimed[0].RetryAt
		}
	}
	if _, err := workruntime.NewDuty(store).Execute(ctx, workruntime.DutyRequest{
		WorkID: "timer-work", EventID: claimed[0].EventID, Text: "different reminder",
	}); err != nil {
		t.Fatalf("create conflicting duty receipt: %v", err)
	}
	clock.at = claimed[0].RetryAt
	result, err := manager.DispatchDue(ctx)
	if err != nil || result.Failed != 1 || result.Delivered != 0 {
		t.Fatalf("settle timer against conflicting receipt = %+v, %v", result, err)
	}
	timer, err := manager.Inspect(ctx, "timer-work", "conflicting-receipt")
	if err != nil || timer.Status != workstate.TimerStatusFailed || timer.FailureCode != workv1.TimerFailureEventConflict {
		t.Fatalf("timer after conflicting receipt = %+v, %v", timer, err)
	}
}

func TestTimerWorkStoppedRefusalIsTerminal(t *testing.T) {
	ctx := context.Background()
	store := openStore(t, dataDir(t))
	defer closeStore(t, store)
	registerDutyTimerWork(t, store, "timer-work", "timer-owner")
	clock := &timerTestClock{at: testClock().at}
	manager := workruntime.NewTimerScheduler(store, store, clock)
	due := clock.at.Add(time.Minute)
	if _, err := manager.Schedule(ctx, "timer-work", workv1.TimerSchedulePayload{
		EventID: "stopped-work", At: due.Format(time.RFC3339Nano), Text: "review this work",
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.Apply(ctx, "timer-work", "stop-work-for-timer", "stop-work-for-timer-fp", func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.StopWork(work.StopWorkInput{CommandRef: "stop-work-for-timer", Origin: threadcore.OriginHuman, ActorID: "timer-owner"})
	}); err != nil {
		t.Fatalf("stop work: %v", err)
	}
	clock.at = due
	result, err := manager.DispatchDue(ctx)
	if err != nil || result.Failed != 1 || result.Retrying != 0 {
		t.Fatalf("dispatch to stopped work = %+v, %v", result, err)
	}
	timer, err := manager.Inspect(ctx, "timer-work", "stopped-work")
	if err != nil || timer.Status != workstate.TimerStatusFailed || timer.FailureCode != workv1.TimerFailureWorkUnavailable || timer.Attempts != 1 {
		t.Fatalf("timer after durable stopped-work refusal = %+v, %v", timer, err)
	}
}

func TestTimerWhoseDutyRoleWasRemovedFailsWithoutRetryingForever(t *testing.T) {
	ctx := context.Background()
	store := openStore(t, dataDir(t))
	defer closeStore(t, store)
	registerDutyTimerWork(t, store, "timer-work", "timer-owner")
	clock := &timerTestClock{at: testClock().at}
	manager := workruntime.NewTimerScheduler(store, store, clock)
	due := clock.at.Add(time.Minute)
	if _, err := manager.Schedule(ctx, "timer-work", workv1.TimerSchedulePayload{
		EventID: "removed-role", At: due.Format(time.RFC3339Nano), Text: "review this work",
	}); err != nil {
		t.Fatal(err)
	}
	workWithoutDuty := work.Work{
		ID: "timer-work", OwnerID: "timer-owner", RepresentativeID: "coordinator", ConfigRevision: "timer-test-v2",
		Participants: []work.Participant{{ID: "coordinator", AgentID: "timer-test-agent", Roles: []string{"coordinator"}, DefaultRole: "coordinator"}},
		Roles:        []work.RoleSpec{{Key: "coordinator"}},
		Limits:       work.Limits{MaxParallelPerParticipant: 1, MaxAttempts: 1},
	}
	if _, err := workruntime.NewRegisterWork(store).Execute(ctx, workruntime.RegisterWorkRequest{
		CommandID: "reconfigure-timer-work", Origin: threadcore.OriginSystem, Work: workWithoutDuty, Reconfigure: true,
	}); err != nil {
		t.Fatalf("remove the duty role: %v", err)
	}
	clock.at = due
	result, err := manager.DispatchDue(ctx)
	if err != nil || result.Failed != 1 || result.Retrying != 0 {
		t.Fatalf("dispatch after removing duty role = %+v, %v", result, err)
	}
	timer, err := manager.Inspect(ctx, "timer-work", "removed-role")
	if err != nil || timer.Status != workstate.TimerStatusFailed || timer.FailureCode != workv1.TimerFailureNoDutySlot {
		t.Fatalf("timer after permanent refusal = %+v, %v", timer, err)
	}
	clock.at = clock.at.Add(time.Hour)
	result, err = manager.DispatchDue(ctx)
	if err != nil || result.Failed != 0 || result.Retrying != 0 || result.Delivered != 0 {
		t.Fatalf("terminal timer retried: %+v, %v", result, err)
	}
}

func TestTimerMigrationKeepsLegacyWorks(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	registerDutyTimerWork(t, store, "legacy-timer-work", "legacy-owner")
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite3", "file:"+filepath.Join(dir, "work.db"))
	if err != nil {
		t.Fatal(err)
	}
	dropLocalChatTables(t, db)
	if _, err := db.Exec(`DROP TRIGGER local_agent_plans_revoke_on_delete; DROP TRIGGER local_agent_plans_revoke_on_grant_update; DROP TRIGGER local_agent_plans_revoke_on_work_update; DROP TABLE local_agent_plan_events; DROP TABLE local_agent_plan_receipts; DROP TABLE local_agent_plans; DROP TABLE local_factory_receipts; DROP TABLE local_agent_definitions; ALTER TABLE works DROP COLUMN local_cooperator_id; ALTER TABLE works DROP COLUMN local_only; DROP TABLE agent_post_grants; DROP INDEX peer_messages_inbox; DROP TABLE duty_timers; DROP TABLE IF EXISTS journal_epoch; DROP TABLE IF EXISTS publication_provenance_floor; DROP TABLE IF EXISTS publication_provenance; ALTER TABLE questions DROP COLUMN relay_sheet; ALTER TABLE attempts DROP COLUMN run_id; ALTER TABLE outbox DROP COLUMN accepted; ALTER TABLE role_tool_calls DROP COLUMN peer; PRAGMA user_version = 46;`); err != nil {
		t.Fatalf("prepare version 46 database: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	store = openStore(t, dir)
	defer closeStore(t, store)
	if _, err := store.Load(ctx, "legacy-timer-work"); err != nil {
		t.Fatalf("legacy work did not load after migration: %v", err)
	}
	if timers, err := store.ActiveTimers(ctx, "legacy-timer-work"); err != nil || len(timers) != 0 {
		t.Fatalf("new timer table after legacy migration = %+v, %v", timers, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "work.db.v46.bak")); err != nil {
		t.Fatalf("version 46 database copy was not kept: %v", err)
	}
}

type timerTestClock struct{ at time.Time }

func (c *timerTestClock) Now() time.Time { return c.at }
