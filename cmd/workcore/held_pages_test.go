package main

import (
	"context"
	"fmt"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/clock"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
)

// TestRunWaitWakesOnAChangeAtTheEndOfAHeldPage checks design fix C at the full fan-out of eight pages: a change in the last run of page
// two, and then of page eight, wakes the reconciliation with that run alone. The other seven requests keep their hold, and only the
// changed page asks again, with its new token.
func TestRunWaitWakesOnAChangeAtTheEndOfAHeldPage(t *testing.T) {
	for _, page := range []int{2, 8} {
		t.Run(fmt.Sprintf("page %d", page), func(t *testing.T) {
			checkHeldPageChange(t, page)
		})
	}
}

func TestRunWaitRearmsOnlyTheAcknowledgedPage(t *testing.T) {
	const per = workbridgev1.MaxRunsPerWait
	open := &signalOpenRuns{runs: pagedRunsOf(per + 1)}
	first, second := open.runs[0].RunID, open.runs[per].RunID
	replySecond := make(chan struct{})
	rearmed := make(chan string, 2)
	waits := runWaitFunc(func(ctx context.Context, page []workbridgev1.RunToken, _ int) ([]workbridgev1.RunToken, error) {
		id := page[0].RunID
		if page[0].Token == "" {
			if id == second {
				select {
				case <-replySecond:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			return []workbridgev1.RunToken{{RunID: id, Token: "new"}}, nil
		}
		select {
		case rearmed <- id:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		<-ctx.Done()
		return nil, ctx.Err()
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	wake := make(chan workruntime.AttemptPoints)
	done := make(chan error, 1)
	go func() { done <- runRunsWait(ctx, open, waits, wake, clock.NewSystem(), slog.New(slog.DiscardHandler)) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("watcher: %v", err)
		}
	}()
	read := func(want string) workruntime.AttemptPoints {
		t.Helper()
		select {
		case page := <-wake:
			if len(page.Refs) != 1 || page.Refs[0].RunID != want {
				t.Fatalf("page = %+v, want only %s", page.Refs, want)
			}
			return page
		case <-ctx.Done():
			t.Fatalf("page for %s did not submit its point", want)
			return workruntime.AttemptPoints{}
		}
	}
	assertRearmed := func(want string) {
		t.Helper()
		select {
		case got := <-rearmed:
			if got != want {
				t.Fatalf("page %s rearmed before publication of its point, want %s", got, want)
			}
		case <-ctx.Done():
			t.Fatalf("acknowledged page %s did not rearm", want)
		}
	}
	firstPage := read(first)
	close(replySecond)
	secondPage := read(second)
	close(secondPage.Published)
	assertRearmed(second)
	close(firstPage.Published)
	assertRearmed(first)
}

// checkHeldPageChange holds the eight pages of the open runs, lets the last run of page changed answer its wait once, and checks which
// request asked again.
func checkHeldPageChange(t *testing.T, page int) {
	t.Helper()
	const per = workbridgev1.MaxRunsPerWait
	open := &signalOpenRuns{runs: pagedRunsOf(heldFanOut * per)}
	target := open.runs[page*per-1]
	var answered atomic.Bool
	waits := &recordingWaits{handle: func(ctx context.Context, runs []workbridgev1.RunToken, _ int) ([]workbridgev1.RunToken, error) {
		if runs[len(runs)-1].RunID == target.RunID && answered.CompareAndSwap(false, true) {
			return []workbridgev1.RunToken{{RunID: target.RunID, Token: "t1"}}, nil
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	wake := make(chan workruntime.AttemptPoints, 4)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- runRunsWait(ctx, open, waits, wake, clock.NewSystem(), slog.New(slog.DiscardHandler)) }()
	got := recvWake(t, wake)
	if len(got) != 1 || got[0].ExecutionRequestID != target.ExecutionRequestID {
		t.Fatalf("wake = %+v, want only the run of the changed page", got)
	}
	waitHeldCondition(t, func() bool { return len(waits.callsOf()) > heldFanOut })
	sleepCtx(t.Context(), 100*time.Millisecond)
	count := map[string]int{}
	for _, c := range waits.callsOf() {
		count[c.runs[len(c.runs)-1].RunID]++
	}
	for i := range heldFanOut {
		last := open.runs[(i+1)*per-1].RunID
		want := 1
		if i+1 == page {
			want = 2
		}
		if count[last] != want {
			t.Fatalf("page %d was asked %d times, want %d: only the changed page asks again", i+1, count[last], want)
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
