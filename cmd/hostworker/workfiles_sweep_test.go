package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostfiles"
)

const (
	sweepOrphan   = "00000000-0000-4000-8000-0000000000a1"
	sweepWaiting  = "00000000-0000-4000-8000-0000000000a2"
	sweepSettledA = "00000000-0000-4000-8000-0000000000a3"
	sweepSettledB = "00000000-0000-4000-8000-0000000000a4"
	sweepNewcomer = "00000000-0000-4000-8000-0000000000a5"
)

func sweepStore(t *testing.T, total int64) (store *hostfiles.Store, dir string) {
	t.Helper()
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("the store of files works on darwin and linux")
	}
	dir = filepath.Join(t.TempDir(), "files")
	store, err := hostfiles.OpenStore(hostfiles.Config{Dir: dir, MaxTotalBytes: total})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store, dir
}

func putSweep(t *testing.T, store *hostfiles.Store, id, body string) {
	t.Helper()
	if _, err := store.Put(context.Background(), id, bytes.NewReader([]byte(body)), int64(len(body))); err != nil {
		t.Fatal(err)
	}
}

func present(dir, id string) bool {
	_, err := os.Lstat(filepath.Join(dir, id))
	return err == nil
}

// TestSweeperFreesWhatTheCoreKnowsAndKeepsWhatItNeeds: with the records of the work core the sweep removes the copy a refused prepare left (no
// record, older than a day), keeps a file whose transfer is not settled whatever the limit, and gives up settled files, least recently used
// first, to make room for a file about to be put, so that file is not refused with store_full; without the records (the core does not answer)
// it removes nothing but temporary files.
func TestSweeperFreesWhatTheCoreKnowsAndKeepsWhatItNeeds(t *testing.T) {
	store, dir := sweepStore(t, 20)
	for _, id := range []string{sweepOrphan, sweepWaiting, sweepSettledA, sweepSettledB} {
		putSweep(t, store, id, "01234")
	}
	old := time.Now().Add(-48 * time.Hour)
	for _, id := range []string{sweepOrphan, sweepSettledA} {
		if err := os.Chtimes(filepath.Join(dir, id), old, old); err != nil {
			t.Fatal(err)
		}
	}
	known := []workv1.KnownFile{
		{WorkID: "w", FileID: sweepWaiting},
		{WorkID: "w", FileID: sweepSettledA, Settled: true},
		{WorkID: "w", FileID: sweepSettledB, Settled: true},
	}
	var factsErr error
	sweeper := &workFileSweeper{store: store, logger: slog.New(slog.DiscardHandler), facts: func(context.Context) ([]workv1.KnownFile, error) { return known, factsErr }}

	factsErr = errors.New("the work core does not answer")
	if res, err := sweeper.sweep(context.Background(), 0); err != nil || res.OrphansRemoved != 0 || !present(dir, sweepOrphan) {
		t.Fatalf("a sweep without the records removed something: %+v %v", res, err)
	}
	factsErr = nil
	if res, err := sweeper.sweep(context.Background(), 0); err != nil || res.OrphansRemoved != 1 || present(dir, sweepOrphan) || res.Evicted != 0 {
		t.Fatalf("the sweep of the records: %+v %v", res, err)
	}

	// A put the limit would refuse frees room first: the settled copies go, the oldest first, the waiting one stays.
	adapter := workFileStore{store: store, reclaim: func(ctx context.Context, n int64) { _, _ = sweeper.sweep(ctx, n) }}
	if _, err := adapter.Put(context.Background(), sweepNewcomer, bytes.NewReader([]byte("0123456789")), 10); err != nil {
		t.Fatalf("a put that freeing room makes possible: %v", err)
	}
	if !present(dir, sweepWaiting) || !present(dir, sweepNewcomer) || present(dir, sweepSettledA) {
		t.Fatalf("after the put: waiting %v, newcomer %v, oldest settled still there %v", present(dir, sweepWaiting), present(dir, sweepNewcomer), present(dir, sweepSettledA))
	}
	// Nothing settled is left to give up beyond that: a file of unsettled copies only is refused as before.
	known = []workv1.KnownFile{{WorkID: "w", FileID: sweepWaiting}, {WorkID: "w", FileID: sweepNewcomer}, {WorkID: "w", FileID: sweepSettledB}}
	if _, err := adapter.Put(context.Background(), "00000000-0000-4000-8000-0000000000a6", bytes.NewReader([]byte("0123456789012345")), 16); !errors.Is(err, hostfiles.ErrStoreFull) {
		t.Fatalf("a store of unsettled copies: %v", err)
	}
}

// TestCaptureOfAnOutboundFileFreesRoomAndKeepsWhatIsBusy: a store at its limit of copies Core confirmed does not refuse the next outbound
// file: the capture gives up the confirmed copies (the oldest first), and one an operation holds (an upload under way, a copy a turn opened)
// stays, the room being made of the others.
func TestCaptureOfAnOutboundFileFreesRoomAndKeepsWhatIsBusy(t *testing.T) {
	store, dir := sweepStore(t, 20)
	for _, id := range []string{sweepSettledA, sweepSettledB, sweepWaiting} {
		putSweep(t, store, id, "01234")
	}
	old := time.Now().Add(-48 * time.Hour)
	for i, id := range []string{sweepSettledA, sweepSettledB} {
		at := old.Add(time.Duration(i) * time.Hour)
		if err := os.Chtimes(filepath.Join(dir, id), at, at); err != nil {
			t.Fatal(err)
		}
	}
	known := []workv1.KnownFile{
		{WorkID: "w", FileID: sweepWaiting},
		{WorkID: "w", FileID: sweepSettledA, Settled: true},
		{WorkID: "w", FileID: sweepSettledB, Settled: true},
	}
	busy := &fileBusy{}
	sweeper := &workFileSweeper{store: store, logger: slog.New(slog.DiscardHandler), busy: busy, facts: func(context.Context) ([]workv1.KnownFile, error) { return known, nil }}
	adapter := workFileStore{store: store, busy: busy, reclaim: func(ctx context.Context, n int64) { _, _ = sweeper.sweep(ctx, n) }}

	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "report.txt"), []byte("0123456789"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Without the capture's own reclaim the store (21 of 20 bytes) refuses the file: the limit is real.
	plain, err := workFileStore{store: store}.OpenSource(src)
	if err != nil {
		t.Fatal(err)
	}
	defer plain.Close() //nolint:errcheck // test
	if _, err := plain.Capture(context.Background(), "report.txt", sweepNewcomer, nil); !errors.Is(err, hostfiles.ErrStoreFull) {
		t.Fatalf("a capture into a store at its limit with nothing to free: %v", err)
	}

	// The oldest copy is held by an upload under way: it stays, and the next confirmed one goes.
	release := busy.hold(sweepSettledA)
	defer release()
	source, err := adapter.OpenSource(src)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close() //nolint:errcheck // test
	put, err := source.Capture(context.Background(), "report.txt", sweepNewcomer, nil)
	if err != nil || put.Size != 10 {
		t.Fatalf("the capture that freeing room makes possible: %+v %v", put, err)
	}
	if !present(dir, sweepNewcomer) || !present(dir, sweepSettledA) || !present(dir, sweepWaiting) || present(dir, sweepSettledB) {
		t.Fatalf("after the capture: newcomer %v, held %v, waiting %v, evicted one still there %v",
			present(dir, sweepNewcomer), present(dir, sweepSettledA), present(dir, sweepWaiting), present(dir, sweepSettledB))
	}
}
