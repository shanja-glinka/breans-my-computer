package workapi

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

type fakeDutyTimers struct{ timer workv1.Timer }

func (f *fakeDutyTimers) Schedule(_ context.Context, workID string, req workv1.TimerSchedulePayload) (workv1.Timer, error) {
	f.timer = workv1.Timer{WorkID: workID, EventID: req.EventID, At: req.At, Text: req.Text, Status: workv1.TimerPending}
	return f.timer, nil
}

func (f *fakeDutyTimers) List(context.Context, string) ([]workv1.Timer, error) {
	return []workv1.Timer{f.timer}, nil
}

func (f *fakeDutyTimers) Inspect(context.Context, string, string) (workv1.Timer, error) {
	return f.timer, nil
}

func (f *fakeDutyTimers) Cancel(context.Context, string, string) (workv1.Timer, error) {
	f.timer.Status = workv1.TimerCancelled
	return f.timer, nil
}

func TestTimerOperationsUseTypedWorkv1Answers(t *testing.T) {
	timers := &fakeDutyTimers{}
	path := startServer(t, Deps{
		Commands: &fakeCommands{}, Registrar: &fakeRegistrar{}, States: &fakeStates{}, Catalog: &fakeCatalog{}, Timers: timers,
	})
	client := NewClient(path, 5*time.Second)
	ctx := context.Background()
	due := time.Date(2026, 12, 3, 15, 0, 0, 0, time.UTC).Format(time.RFC3339Nano)
	payload, err := json.Marshal(workv1.TimerSchedulePayload{EventID: "timer-1", At: due, Text: "review this"})
	if err != nil {
		t.Fatal(err)
	}
	answer, err := client.Do(ctx, workv1.Request{Op: workv1.OpTimerSchedule, WorkID: "w1", Payload: payload})
	if err != nil || answer.Error != nil || answer.Timer == nil || answer.Timer.EventID != "timer-1" {
		t.Fatalf("schedule answer = %+v, %v", answer, err)
	}
	answer, err = client.Do(ctx, workv1.Request{Op: workv1.OpTimerList, WorkID: "w1"})
	if err != nil || answer.Error != nil || answer.Timers == nil || len(*answer.Timers) != 1 {
		t.Fatalf("list answer = %+v, %v", answer, err)
	}
	idPayload, err := json.Marshal(workv1.TimerIDPayload{EventID: "timer-1"})
	if err != nil {
		t.Fatal(err)
	}
	answer, err = client.Do(ctx, workv1.Request{Op: workv1.OpTimerInspect, WorkID: "w1", Payload: idPayload})
	if err != nil || answer.Error != nil || answer.Timer == nil || answer.Timer.At != due {
		t.Fatalf("inspect answer = %+v, %v", answer, err)
	}
	answer, err = client.Do(ctx, workv1.Request{Op: workv1.OpTimerCancel, WorkID: "w1", Payload: idPayload})
	if err != nil || answer.Error != nil || answer.Timer == nil || answer.Timer.Status != workv1.TimerCancelled {
		t.Fatalf("cancel answer = %+v, %v", answer, err)
	}
}

func TestTimerOperationsRefuseMalformedEnvelopesAndMissingDependency(t *testing.T) {
	deps := Deps{Commands: &fakeCommands{}, Registrar: &fakeRegistrar{}, States: &fakeStates{}, Catalog: &fakeCatalog{}}
	client := NewClient(startServer(t, deps), 5*time.Second)
	ctx := context.Background()
	malformed, err := client.Do(ctx, workv1.Request{Op: workv1.OpTimerSchedule, WorkID: "w1", Payload: json.RawMessage(`{"event_id":"e1","at":"2026-12-03T15:00:00Z","text":"x","owner_id":"other"}`)})
	if err != nil || malformed.Error == nil || malformed.Error.Code != workv1.CodeInvalidRequest {
		t.Fatalf("unknown schedule field: %+v, %v", malformed, err)
	}
	unavailable, err := client.Do(ctx, workv1.Request{Op: workv1.OpTimerList, WorkID: "w1"})
	if err != nil || unavailable.Error == nil || unavailable.Error.Code != workv1.CodeInvalidRequest {
		t.Fatalf("timer operation without dependency: %+v, %v", unavailable, err)
	}
}

func TestTimerFailuresHaveStableCodes(t *testing.T) {
	for _, test := range []struct {
		err  error
		code string
	}{
		{workstate.ErrTimerLimit, workv1.CodeTimerLimit},
		{workstate.ErrTimerNotFuture, workv1.CodeTimerNotFuture},
		{workstate.ErrTimerNotCancelable, workv1.CodeTimerNotCancelable},
		{workruntime.ErrNoDuty, workv1.CodeTimerDutyUnavailable},
	} {
		if got := timerFailure(test.err); got.Code != test.code {
			t.Errorf("timer failure %v: code %q, want %q", test.err, got.Code, test.code)
		}
	}
}
