package ownerdesk

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestDemandReservationsShareAnAtomicBudget(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	d, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	at := func(when time.Time) func() time.Time { return func() time.Time { return when } }
	if err := d.takeDemand(t.Context(), "public", at(now.Add(time.Millisecond))); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var count atomic.Int32
	for range 15 {
		wg.Go(func() {
			other, err := Open(root)
			if err != nil {
				t.Error(err)
				return
			}
			if err := other.takeDemand(t.Context(), "same", at(now)); err == nil {
				count.Add(1)
			} else if !errors.Is(err, ErrLimit) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if count.Load() != 9 {
		t.Fatalf("admitted %d extra reservations, want 9", count.Load())
	}
	for i := range 90 {
		if err := d.takeDemand(t.Context(), "public", at(now.Add(time.Duration(i+2)*time.Second))); err != nil {
			t.Fatal(i, err)
		}
	}
	if err := d.takeDemand(t.Context(), "public", at(now.Add(2*time.Minute))); !errors.Is(err, ErrLimit) {
		t.Fatal("hourly limit lost", err)
	}
	if err := d.takeDemand(t.Context(), "public", at(now.Add(time.Hour))); err != nil {
		t.Fatal("expired reservations still in use", err)
	}
}
