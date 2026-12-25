package hostworker

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
)

// tgFloodClient answers the first read of a chat with a flood wait and counts the reads.
type tgFloodClient struct {
	*tgFakeClient
	reads int
}

func (c *tgFloodClient) History(context.Context, string, ports.TelegramHistoryQuery) ([]ports.TelegramMessage, error) {
	c.reads++
	if c.reads == 1 {
		return nil, &ports.TelegramFloodWaitError{Seconds: 120}
	}
	return []ports.TelegramMessage{{ID: 5}, {ID: 4, Outgoing: true}}, nil
}

func TestTheWatcherWaitsOutAFloodWaitAndReportsTheBinding(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	client := &tgFloodClient{tgFakeClient: tgConnected()}
	w := NewTelegramWatcher(client, nil, nil)
	w.now = func() time.Time { return now }
	watches := []orchv1.TelegramWatch{{AssignmentID: "a1", Peer: "user:42", Generation: 3}, {AssignmentID: "a2", Peer: "user:43", Generation: 1}}
	if got := w.read(t.Context(), watches); len(got) != 0 || client.reads != 1 {
		t.Fatalf("a flood wait did not end the round: %+v, %d reads", got, client.reads)
	}
	now = now.Add(time.Minute)
	if got := w.read(t.Context(), watches); len(got) != 0 || client.reads != 1 {
		t.Fatalf("the account was read during the flood wait: %d reads", client.reads)
	}
	now = now.Add(2 * time.Minute)
	got := w.read(t.Context(), watches)
	if len(got) != 2 || got[0] != (orchv1.TelegramWatchReport{AssignmentID: "a1", Peer: "user:42", Generation: 3, Account: 1, LastIn: 5, LastOut: 4}) {
		t.Fatalf("reports after the wait = %+v", got)
	}
	// A dialog of another account is not read.
	if got := w.read(t.Context(), []orchv1.TelegramWatch{{AssignmentID: "a3", Peer: "user:42", Generation: 1, Account: 2}}); len(got) != 0 {
		t.Fatalf("a dialog of another account was read: %+v", got)
	}
	// A dialog past its time limit is not read.
	ended := now.Add(-time.Second)
	if got := w.read(t.Context(), []orchv1.TelegramWatch{{AssignmentID: "a4", Peer: "user:42", Generation: 1, Until: &ended}}); len(got) != 0 {
		t.Fatalf("a dialog past its time limit was read: %+v", got)
	}
}

func TestARunReadsItsChatOnlyWhileTheLatestListHoldsItsBinding(t *testing.T) {
	// The read context runs on the wall clock, so the watcher's clock starts at it.
	now := time.Now()
	w := NewTelegramWatcher(tgConnected(), nil, nil)
	w.now = func() time.Time { return now }
	if w.Holds("a1", "user:42", 2) {
		t.Fatal("a computer without a list confirmed a binding")
	}
	limit := now.Add(time.Hour)
	w.watches, w.synced = []orchv1.TelegramWatch{{AssignmentID: "a1", Peer: "user:42", Generation: 2, Until: &limit}}, now
	if !w.Holds("a1", "user:42", 2) || w.Holds("a1", "user:42", 1) || w.Holds("a1", "user:43", 2) || w.Holds("a2", "user:42", 2) {
		t.Fatal("the binding check does not follow the list")
	}
	// A read of the run ends when the list would go stale, also in a repeat after a flood wait.
	if end, ok := w.Window("a1", "user:42", 2); !ok || !end.Equal(now.Add(telegramWatchStale)) {
		t.Fatalf("read window = %v, %v", end, ok)
	}
	// A new list waits for the reads admitted under the old one, and admits none of a binding it ended.
	kept := w.watches
	read, release, ok := w.ReadContext(t.Context(), "a1", "user:42", 2)
	if !ok || read.Err() != nil {
		t.Fatal("a read of a held binding was refused")
	}
	published := make(chan struct{})
	go func() {
		w.reads.Lock()
		w.mu.Lock()
		w.watches = []orchv1.TelegramWatch{{AssignmentID: "a1", Peer: "user:42", Generation: 3}}
		w.mu.Unlock()
		w.reads.Unlock()
		close(published)
	}()
	select {
	case <-published:
		t.Fatal("a new list took effect during an admitted read")
	case <-time.After(50 * time.Millisecond):
	}
	release()
	<-published
	if _, _, ok := w.ReadContext(t.Context(), "a1", "user:42", 2); ok {
		t.Fatal("a read of an ended binding was admitted")
	}
	w.mu.Lock()
	w.watches = kept
	w.mu.Unlock()
	now = now.Add(telegramWatchStale + time.Second)
	if w.Holds("a1", "user:42", 2) {
		t.Fatal("a stale list confirmed a binding")
	}
	w.synced = now
	now = limit
	if w.Holds("a1", "user:42", 2) {
		t.Fatal("a dialog past its time limit was confirmed")
	}
}

func TestACallOfARunStopsAtTheTimeLimitAfterTheWaitOnTelegram(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	limit := now.Add(time.Second)
	svc := NewTelegramTools(tgConnected(), &tgFakeGate{}).WithAccount(1).WithUntil(&limit, func() time.Time { return now })
	args := json.RawMessage(`{"peer":"user:42"}`)
	if _, err := svc.Call(t.Context(), ports.TelegramToolHistory, "thread:turn:1", args); err != nil {
		t.Fatalf("a read before the limit = %v", err)
	}
	now = limit
	if _, err := svc.Call(t.Context(), ports.TelegramToolHistory, "thread:turn:1", args); err == nil || err.Error() != telegramUntilPassedText {
		t.Fatalf("a read at the limit = %v", err)
	}
}

func TestOnlyAnAssignmentCallThatSetsAChatAsksTelegramForTheAccount(t *testing.T) {
	for raw, want := range map[string]bool{
		`{"ops":[{"op":"finish","id":"a1","outcome":"done"}]}`:           false,
		`{"ops":[{"op":"update","id":"a1","telegramPeer":""}]}`:          false,
		`{"ops":[{"op":"update","id":"a1","telegramPeer":null}]}`:        false,
		`{"ops":[{"op":"create","title":"t","telegramPeer":"user:42"}]}`: true,
		`not json`: false,
	} {
		if got := namesTelegramPeer(json.RawMessage(raw)); got != want {
			t.Fatalf("%s: %v", raw, got)
		}
	}
}

// tgFailingSink fails every sync after the first and stops the watcher once it has seen enough rounds.
type tgFailingSink struct {
	syncs  int
	stop   func()
	reads  []int
	client *tgFloodClient
}

func (s *tgFailingSink) SyncTelegramWatches(context.Context, []orchv1.TelegramWatchReport) (orchv1.TelegramWatchList, error) {
	s.syncs++
	s.reads = append(s.reads, s.client.reads)
	if s.syncs == 1 {
		return orchv1.TelegramWatchList{Watches: []orchv1.TelegramWatch{{AssignmentID: "a1", Peer: "user:42"}}}, nil
	}
	if s.syncs == 5 {
		s.stop()
	}
	return orchv1.TelegramWatchList{}, context.DeadlineExceeded
}

func TestTheWatcherStopsReadingWhenTheServerIsGoneTooLong(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	client := &tgFloodClient{tgFakeClient: tgConnected(), reads: 1}
	ctx, cancel := context.WithCancel(t.Context())
	sink := &tgFailingSink{stop: cancel, client: client}
	w := NewTelegramWatcher(client, sink, nil)
	w.interval, w.backoff = time.Millisecond, time.Millisecond
	w.now = func() time.Time { now = now.Add(time.Minute); return now }
	w.Run(ctx)
	// Reads go on through the first failed sync and stop once the last good one is more than telegramWatchStale old.
	if n := len(sink.reads); n < 4 || sink.reads[n-1] != sink.reads[n-2] {
		t.Fatalf("the watcher read on without the server: reads before each sync %v", sink.reads)
	}
}

func TestARunOfATelegramDialogIsServedOnlyUnderItsAccount(t *testing.T) {
	svc := NewTelegramTools(tgConnected(), &tgFakeGate{})
	args := json.RawMessage(`{"peer":"user:42"}`)
	if _, err := svc.WithAccount(2).Call(t.Context(), ports.TelegramToolHistory, "thread:turn:1", args); err == nil || err.Error() != telegramOtherAccountText {
		t.Fatalf("a call under another account = %v", err)
	}
	if _, err := svc.WithAccount(1).Call(t.Context(), ports.TelegramToolHistory, "thread:turn:1", args); err != nil {
		t.Fatalf("a call under the account of the dialog = %v", err)
	}
}
