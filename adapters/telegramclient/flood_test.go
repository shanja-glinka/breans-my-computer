package telegramclient

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tgerr"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// floodRun is what one call through floodWaitRetry did.
type floodRun struct {
	calls int
	waits []time.Duration
	err   error
}

// runFlood sends one call through floodWaitRetry; answers are returned in order, a nil answer is success.
func runFlood(answers ...error) floodRun {
	var run floodRun
	inv := fakeInvoker(func(bin.Encoder, bin.Decoder) error {
		if run.calls >= len(answers) {
			return errors.New("unexpected call")
		}
		err := answers[run.calls]
		run.calls++
		return err
	})
	sleep := func(_ context.Context, d time.Duration) error {
		run.waits = append(run.waits, d)
		return nil
	}
	run.err = floodWaitRetry(sleep).Handle(inv)(context.Background(), nil, nil)
	return run
}

func TestFloodWaitShortIsRetriedOnce(t *testing.T) {
	run := runFlood(tgerr.New(420, "FLOOD_WAIT_3"), nil)
	if run.err != nil || run.calls != 2 || len(run.waits) != 1 || run.waits[0] != 3*time.Second {
		t.Fatalf("err=%v calls=%d waits=%v", run.err, run.calls, run.waits)
	}
}

func TestFloodWaitLongIsReturned(t *testing.T) {
	run := runFlood(tgerr.New(420, "FLOOD_WAIT_30"))
	if run.calls != 1 || len(run.waits) != 0 {
		t.Fatalf("calls=%d waits=%v, want one call and no wait", run.calls, run.waits)
	}
	if _, ok := tgerr.AsFloodWait(run.err); !ok {
		t.Fatalf("want the flood error back, got %v", run.err)
	}
	if !errors.Is(mapRPCError(run.err), orchestration.ErrTelegramFloodWait) {
		t.Fatalf("mapped error = %v, want ErrTelegramFloodWait", mapRPCError(run.err))
	}
}

func TestFloodWaitSecondRefusalIsReturned(t *testing.T) {
	run := runFlood(tgerr.New(420, "FLOOD_WAIT_2"), tgerr.New(420, "FLOOD_WAIT_2"))
	if run.calls != 2 || len(run.waits) != 1 {
		t.Fatalf("calls=%d waits=%v, want two calls and one wait", run.calls, run.waits)
	}
	if _, ok := tgerr.AsFloodWait(run.err); !ok {
		t.Fatalf("want the flood error back, got %v", run.err)
	}
}

func TestAFloodWaitCutByTheDeadlineKeepsTheRefusal(t *testing.T) {
	calls := 0
	inv := fakeInvoker(func(bin.Encoder, bin.Decoder) error {
		calls++
		return tgerr.New(420, "FLOOD_WAIT_3")
	})
	sleep := func(context.Context, time.Duration) error { return context.DeadlineExceeded }
	err := floodWaitRetry(sleep).Handle(inv)(context.Background(), nil, nil)
	if calls != 1 || !errors.Is(mapRPCError(err), orchestration.ErrTelegramFloodWait) {
		t.Fatalf("calls=%d err=%v, want one call and the flood refusal", calls, err)
	}
}

func TestAFloodWaitPastTheDeadlineIsNotRetried(t *testing.T) {
	calls := 0
	inv := fakeInvoker(func(bin.Encoder, bin.Decoder) error {
		calls++
		return tgerr.New(420, "FLOOD_WAIT_1")
	})
	ctx, cancel := context.WithCancel(context.Background())
	sleep := func(context.Context, time.Duration) error { cancel(); return nil }
	err := floodWaitRetry(sleep).Handle(inv)(ctx, nil, nil)
	if calls != 1 || !errors.Is(mapRPCError(err), orchestration.ErrTelegramFloodWait) {
		t.Fatalf("calls=%d err=%v, want one call and the flood refusal", calls, err)
	}
}

func TestARunReadIsNotRepeatedAfterAFloodWait(t *testing.T) {
	calls := 0
	inv := fakeInvoker(func(bin.Encoder, bin.Decoder) error {
		calls++
		return tgerr.New(420, "FLOOD_WAIT_1")
	})
	sleep := func(context.Context, time.Duration) error { return nil }
	err := floodWaitRetry(sleep).Handle(inv)(orchestration.WithoutTelegramFloodRetry(context.Background()), nil, nil)
	if calls != 1 || !errors.Is(mapRPCError(err), orchestration.ErrTelegramFloodWait) {
		t.Fatalf("calls=%d err=%v, want one call and the flood refusal", calls, err)
	}
}
