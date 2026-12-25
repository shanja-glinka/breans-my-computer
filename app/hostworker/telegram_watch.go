package hostworker

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
)

// TelegramWatchSink syncs the Telegram dialogs of assignments this computer watches with Orchestrator (D-194 item 2).
type TelegramWatchSink interface {
	SyncTelegramWatches(ctx context.Context, reports []orchv1.TelegramWatchReport) (orchv1.TelegramWatchList, error)
}

const (
	// telegramWatchInterval is how often the computer reads the watched chats: an incoming message wakes the agent within it.
	telegramWatchInterval = 20 * time.Second
	// telegramWatchBackoff is the pause after a failed sync, such as a server that does not know the route yet.
	telegramWatchBackoff = time.Minute
	// telegramWatchPage is how many of the newest messages of a chat one read takes; it only has to hold the newest incoming and outgoing.
	telegramWatchPage = 20
	// telegramWatchCall bounds one sync or one read.
	telegramWatchCall = 15 * time.Second
	// telegramWatchStale is how long the dialogs of the last answer are read while the server cannot be reached: after it the computer
	// stops reading until a sync succeeds again, so a correspondence ended meanwhile is not read on.
	telegramWatchStale = 2 * time.Minute
)

// TelegramWatcher reads the chats of the Telegram dialogs of the owner's assignments and reports the newest incoming and outgoing message
// ids to the server, which wakes the agent for an unanswered incoming message (D-194 item 2). It starts with the computer, so after the
// computer was off the first read catches up at once. It sends no word of the chats; a chat of another account is not read.
type TelegramWatcher struct {
	client   ports.TelegramClient
	sink     TelegramWatchSink
	log      *slog.Logger
	interval time.Duration
	backoff  time.Duration
	now      func() time.Time
	// quietUntil is when Telegram lets the account be read again after a flood wait; zero when it asked for none.
	quietUntil time.Time

	// mu guards the latest list of dialogs and when it came, which the runs of the dialogs check before every read (see Holds).
	mu      sync.Mutex
	watches []orchv1.TelegramWatch
	synced  time.Time
	// reads is held shared by every read of a run for as long as its requests run, and exclusively while a new list is put in place: a list
	// that ends or changes a dialog takes effect only after the reads admitted under the old one have ended, and no read is admitted under
	// the old list after it (see ReadContext).
	reads sync.RWMutex
}

// NewTelegramWatcher builds the watcher of this computer. A nil client or sink makes Run return at once; log may be nil.
func NewTelegramWatcher(client ports.TelegramClient, sink TelegramWatchSink, log *slog.Logger) *TelegramWatcher {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &TelegramWatcher{client: client, sink: sink, log: log, interval: telegramWatchInterval, backoff: telegramWatchBackoff, now: time.Now}
}

// Run syncs and reads until ctx ends: it gets the dialogs, reads their chats, reports at once what it read and waits for the next round.
func (w *TelegramWatcher) Run(ctx context.Context) {
	if w == nil || w.client == nil || w.sink == nil {
		return
	}
	failing := false
	for ctx.Err() == nil {
		reports := w.read(ctx, w.current())
		call, cancel := context.WithTimeout(ctx, telegramWatchCall)
		list, err := w.sink.SyncTelegramWatches(call, reports)
		// The list is as fresh as the answer, however long it then waits for the reads admitted under the previous one.
		answered := w.now()
		cancel()
		pause := w.interval
		switch {
		case err != nil:
			if !failing {
				w.log.WarnContext(ctx, "telegram dialogs sync failed", slog.String("error", err.Error()))
			}
			failing, pause = true, w.backoff
		default:
			if failing {
				w.log.InfoContext(ctx, "telegram dialogs sync works again")
			}
			known := len(w.current()) > 0
			failing = false
			w.reads.Lock()
			w.mu.Lock()
			w.watches, w.synced = list.Watches, answered
			w.mu.Unlock()
			w.reads.Unlock()
			if !known && len(list.Watches) > 0 {
				// The first answer names dialogs not read yet, such as after the computer was off: read them now.
				pause = 0
			}
		}
		if pause > 0 && !sleep(ctx, pause) {
			return
		}
	}
}

// current is the latest list of dialogs while it is fresh: once the last successful sync is older than telegramWatchStale the computer reads
// no chat until the server answers again, so a correspondence ended meanwhile is not read on.
func (w *TelegramWatcher) current() []orchv1.TelegramWatch {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.synced.IsZero() || w.now().Sub(w.synced) > telegramWatchStale {
		return nil
	}
	return w.watches
}

// readDeadline is when one read of a watched chat must end: telegramWatchCall from now, or earlier at the dialog's time limit or when the list
// goes stale.
func (w *TelegramWatcher) readDeadline(watch orchv1.TelegramWatch) time.Time {
	end := w.now().Add(telegramWatchCall)
	w.mu.Lock()
	if !w.synced.IsZero() {
		end = minTime(end, w.synced.Add(telegramWatchStale))
	}
	w.mu.Unlock()
	if watch.Until != nil {
		end = minTime(end, *watch.Until)
	}
	return end
}

// minTime is the earlier of two times.
func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

// listStale reports a list whose last successful sync is older than telegramWatchStale; a computer with no list yet has nothing to read.
func (w *TelegramWatcher) listStale() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return !w.synced.IsZero() && w.now().Sub(w.synced) > telegramWatchStale
}

// Holds reports whether the latest fresh list of dialogs still holds the assignment with the same chat and binding, and its time limit has not
// passed. A run of a Telegram dialog reads its chat only while it does (D-194 item 2): a rebinding, an ended dialog or a shortened limit closes
// the chat to a run prepared before it within one sync.
func (w *TelegramWatcher) Holds(assignmentID, peer string, generation int64) bool {
	_, ok := w.Window(assignmentID, peer, generation)
	return ok
}

// ReadContext admits a read of a run of the dialog: ok is false when the latest fresh list does not hold the dialog as it was. An admitted read
// runs in the returned context until release is called: it ends at the dialog's Window, it is one request with no repeat after a flood wait,
// and while it runs no new list is put in place, so every request of the read, a repeat inside the Telegram library included, goes out under
// the list that admitted it, and a list that ends the dialog admits no read after it.
func (w *TelegramWatcher) ReadContext(ctx context.Context, assignmentID, peer string, generation int64) (read context.Context, release context.CancelFunc, ok bool) {
	w.reads.RLock()
	end, ok := w.Window(assignmentID, peer, generation)
	if !ok {
		w.reads.RUnlock()
		return ctx, func() {}, false
	}
	read, cancel := context.WithDeadline(ports.WithoutTelegramFloodRetry(ctx), end)
	var once sync.Once
	return read, func() {
		once.Do(func() {
			cancel()
			w.reads.RUnlock()
		})
	}, true
}

// Window is how long a read of the dialog may run: until the list goes stale or the dialog's time limit, whichever is first; ok is false when
// the latest fresh list does not hold the dialog as it was (see Holds). A read and its repeat after a flood wait end at that time.
func (w *TelegramWatcher) Window(assignmentID, peer string, generation int64) (time.Time, bool) {
	if w == nil {
		return time.Time{}, false
	}
	now := w.now()
	w.mu.Lock()
	synced, watches := w.synced, w.watches
	w.mu.Unlock()
	if synced.IsZero() || now.Sub(synced) > telegramWatchStale {
		return time.Time{}, false
	}
	for _, watch := range watches {
		if watch.AssignmentID != assignmentID {
			continue
		}
		if watch.Peer != peer || watch.Generation != generation || watch.Until != nil && !now.Before(*watch.Until) {
			return time.Time{}, false
		}
		end := synced.Add(telegramWatchStale)
		if watch.Until != nil {
			end = minTime(end, *watch.Until)
		}
		return end, true
	}
	return time.Time{}, false
}

// read reads the newest page of each watched chat of this computer's account and returns what it saw; an empty result means nothing to
// report. A flood wait of Telegram ends the round and keeps the account unread until the wait has passed.
func (w *TelegramWatcher) read(ctx context.Context, watches []orchv1.TelegramWatch) []orchv1.TelegramWatchReport {
	if len(watches) == 0 || w.now().Before(w.quietUntil) {
		return nil
	}
	call, cancel := context.WithTimeout(ctx, telegramWatchCall)
	st, err := w.client.Status(call)
	cancel()
	if w.floodWait(ctx, err) {
		return nil
	}
	account := telegramAccountOf(st.Self.Ref)
	if err != nil || !st.LoggedIn || account == 0 {
		return nil
	}
	var out []orchv1.TelegramWatchReport
	for _, watch := range watches {
		if w.listStale() {
			// The list went stale while the round read: the rest waits for the next sync.
			return out
		}
		if watch.Account != 0 && watch.Account != account || watch.Until != nil && !w.now().Before(*watch.Until) {
			continue
		}
		// The read ends at the dialog's time limit and when the list goes stale, also in a repeat after a flood wait.
		call, cancel := context.WithDeadline(ctx, w.readDeadline(watch))
		msgs, err := w.client.History(call, watch.Peer, ports.TelegramHistoryQuery{Limit: telegramWatchPage})
		cancel()
		if w.floodWait(ctx, err) {
			return out
		}
		if err != nil {
			w.log.DebugContext(ctx, "telegram dialog read failed", slog.String("assignment", watch.AssignmentID), slog.String("error", err.Error()))
			continue
		}
		r := orchv1.TelegramWatchReport{AssignmentID: watch.AssignmentID, Peer: watch.Peer, Generation: watch.Generation, Account: account}
		for _, m := range msgs {
			id := int64(m.ID)
			if m.Outgoing {
				r.LastOut = max(r.LastOut, id)
			} else {
				r.LastIn = max(r.LastIn, id)
			}
		}
		out = append(out, r)
	}
	return out
}

// floodWait keeps the account unread for as long as a flood wait of Telegram in err asks; it reports whether err was one.
func (w *TelegramWatcher) floodWait(ctx context.Context, err error) bool {
	flood, ok := errors.AsType[*ports.TelegramFloodWaitError](err)
	if !ok {
		return false
	}
	w.quietUntil = w.now().Add(time.Duration(max(flood.Seconds, 1)) * time.Second)
	w.log.WarnContext(ctx, "telegram asked to wait before reading the dialogs", slog.Int("seconds", flood.Seconds))
	return true
}

// telegramAccountOf reads the account id of a "user:<id>" reference; 0 for anything else.
func telegramAccountOf(ref string) int64 {
	id, ok := strings.CutPrefix(ref, "user:")
	if !ok {
		return 0
	}
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}
