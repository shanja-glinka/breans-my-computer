package hostworker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// workTelegramDir is the directory of the host state that keeps the Telegram writes of Work attempts whose receipt the work core has not taken.
const workTelegramDir = "telegram-work-effects"

// telegramHeldRetryWait is how long a write gate waits before it asks once more after a telegram_send_held refusal: the earlier write is
// usually reported within seconds.
const telegramHeldRetryWait = 3 * time.Second

// workTelegramRetry is how long the report of a Work write waits before it is sent to the work core again.
const workTelegramRetry = 15 * time.Second

// workTelegramReportTimeout bounds one delivery of a report from the background retry.
const workTelegramReportTimeout = 20 * time.Second

// workTelegramWrite is one granted write of a Work attempt whose receipt the work core has not taken. It is journaled before the message is sent, so
// a host that dies in the middle reports the write as unknown instead of forgetting it. The text of the write is never kept.
type workTelegramWrite struct {
	GrantID  string                       `json:"grantId"`
	RandomID int64                        `json:"randomId"`
	Tool     string                       `json:"tool"`
	Binding  ports.WorkParticipantBinding `json:"binding"`
	// Receipt is the outcome to report; nil while the call has not ended.
	Receipt *telegramOutcome `json:"receipt,omitempty"`
}

// workTelegramJournal keeps the Telegram writes of the Work attempts of this host until the work core has their receipts. It is shared by every
// attempt; each attempt takes its own gate from it. A write that was granted and never reported is reported as unknown after a restart and is
// never sent again by the host.
type workTelegramJournal struct {
	dir    string
	caller ports.WorkTelegramCaller
	log    *slog.Logger
	// retry is how long the background delivery waits between rounds.
	retry time.Duration

	mu       sync.Mutex
	open     map[string]*workTelegramWrite
	draining bool
	ctx      context.Context
	wg       sync.WaitGroup
}

// newWorkTelegramJournal builds the journal under root, for the work core behind caller.
func newWorkTelegramJournal(root string, caller ports.WorkTelegramCaller, log *slog.Logger) *workTelegramJournal {
	return &workTelegramJournal{dir: filepath.Join(root, workTelegramDir), caller: caller, log: log, retry: workTelegramRetry, open: map[string]*workTelegramWrite{}}
}

func (j *workTelegramJournal) path(grantID string) string {
	sum := sha256.Sum256([]byte(grantID))
	return filepath.Join(j.dir, hex.EncodeToString(sum[:])+".json")
}

// workTelegramGate is the write gate of the Telegram tools of one Work attempt: Authorize asks the work core, over the socket and with the
// binding of the attempt, for the grant of the write; Report gives it the receipt. It implements [ports.TelegramWriteGate].
type workTelegramGate struct {
	j        *workTelegramJournal
	binding  ports.WorkParticipantBinding
	heldWait time.Duration
}

var _ ports.TelegramWriteGate = (*workTelegramGate)(nil)

// gate returns the write gate of the attempt the binding names.
func (j *workTelegramJournal) gate(binding ports.WorkParticipantBinding) *workTelegramGate {
	return &workTelegramGate{j: j, binding: binding, heldWait: telegramHeldRetryWait}
}

// Authorize asks the work core for the grant of one write. A refusal, or a failure to confirm, sends nothing; a refusal that says an earlier write
// is still held is asked once more after telegramHeldRetryWait. The grant is journaled before it is returned, so no message leaves this
// computer without a record of the write.
func (g *workTelegramGate) Authorize(ctx context.Context, call ports.TelegramWriteCall) (ports.TelegramWriteGrant, error) {
	grant, err := g.j.caller.TelegramAuthorize(ctx, g.binding, call)
	if refused, ok := errors.AsType[*ports.TelegramWriteRefused](err); ok && refused.Code == ports.TelegramCodeHeld {
		if !sleep(ctx, g.heldWait) {
			return ports.TelegramWriteGrant{}, ctx.Err()
		}
		grant, err = g.j.caller.TelegramAuthorize(ctx, g.binding, call)
	}
	if refused, ok := errors.AsType[*ports.TelegramWriteRefused](err); ok {
		return ports.TelegramWriteGrant{}, refused
	}
	if err != nil {
		return ports.TelegramWriteGrant{}, errors.New("the work core did not confirm the write, so its outcome is unknown: it is never sent again, ask the owner")
	}
	if grant.GrantID == "" || grant.RandomID == 0 {
		return ports.TelegramWriteGrant{}, errors.New("the work core did not grant the write, so nothing was sent")
	}
	g.j.mu.Lock()
	defer g.j.mu.Unlock()
	if earlier, replay := g.j.open[grant.GrantID]; replay {
		// The journal already holds this grant, so an earlier run of it is not reported yet: it is never run again, and its entry is never
		// overwritten. A run that has no outcome yet may still be running or may have been cut off; that stays unknown.
		prior := &ports.TelegramWriteReceipt{Status: ports.TelegramWriteUnknown}
		if earlier.Receipt != nil {
			r := earlier.Receipt.receipt()
			prior = &r
		}
		return ports.TelegramWriteGrant{GrantID: grant.GrantID, RandomID: grant.RandomID, Prior: prior}, nil
	}
	w := &workTelegramWrite{GrantID: grant.GrantID, RandomID: grant.RandomID, Tool: call.Tool, Binding: g.binding}
	if err := g.j.save(w); err != nil {
		return ports.TelegramWriteGrant{}, fmt.Errorf("the write could not be journaled on this computer, so nothing was sent: %w", err)
	}
	g.j.open[grant.GrantID] = w
	return grant, nil
}

// Report journals the outcome of a granted write and gives it to the work core. A report the work core cannot take now stays journaled and is
// retried in the background, so the outcome is never lost with the process.
func (g *workTelegramGate) Report(ctx context.Context, grant ports.TelegramWriteGrant, receipt ports.TelegramWriteReceipt) error {
	j := g.j
	j.mu.Lock()
	w := j.open[grant.GrantID]
	if w == nil {
		j.mu.Unlock()
		return errors.New("the grant is not open on this computer")
	}
	w.Receipt = telegramOutcomeOf(receipt)
	err := j.save(w)
	j.mu.Unlock()
	if err != nil {
		j.kick()
		return err
	}
	return j.deliver(ctx, w)
}

// deliver gives the receipt of one write to the work core. A report the work core took, or refused for good (it never gave that grant), ends the
// journal entry; any other failure keeps it and starts the background retry.
func (j *workTelegramJournal) deliver(ctx context.Context, w *workTelegramWrite) error {
	j.mu.Lock()
	receipt := w.Receipt
	j.mu.Unlock()
	if receipt == nil {
		return errors.New("the write has no outcome to report")
	}
	err := j.caller.TelegramReport(ctx, w.Binding, ports.TelegramWriteGrant{GrantID: w.GrantID, RandomID: w.RandomID},
		ports.TelegramWriteReceipt{Status: receipt.Status, MessageIDs: receipt.MessageIDs, PeerRef: receipt.PeerRef, Peer: receipt.Peer, Code: receipt.Code})
	if _, refused := errors.AsType[*ports.TelegramWriteRefused](err); err != nil && !refused {
		j.kick()
		return err
	}
	if err != nil {
		j.log.WarnContext(ctx, "work telegram report refused", slog.String("grant", w.GrantID), slog.Any("error", err))
	}
	j.mu.Lock()
	delete(j.open, w.GrantID)
	if rmErr := os.Remove(j.path(w.GrantID)); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
		j.log.WarnContext(ctx, "work telegram journal not removed", slog.String("grant", w.GrantID), slog.Any("error", rmErr))
	}
	j.mu.Unlock()
	return err
}

// save writes the journal entry of a write durably. Caller holds j.mu.
func (j *workTelegramJournal) save(w *workTelegramWrite) error {
	if err := os.MkdirAll(j.dir, 0o700); err != nil {
		return err
	}
	raw, err := json.Marshal(w)
	if err != nil {
		return err
	}
	path := j.path(w.GrantID)
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600) //nolint:gosec // the path is this host's own state file, named by a digest
	if err != nil {
		return err
	}
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	dir, err := os.Open(j.dir)
	if err != nil {
		return err
	}
	defer dir.Close() //nolint:errcheck // read-only handle
	return dir.Sync()
}

// kick starts the background retry of the receipts that are journaled and not yet taken, unless it already runs.
func (j *workTelegramJournal) kick() {
	j.mu.Lock()
	ctx := j.ctx
	if ctx == nil || ctx.Err() != nil || j.draining {
		j.mu.Unlock()
		return
	}
	j.draining = true
	j.mu.Unlock()
	j.wg.Go(func() { j.drain(ctx) })
}

// drain gives every journaled receipt to the work core, again and again until it took each one or the host stops.
func (j *workTelegramJournal) drain(ctx context.Context) {
	for {
		pending := j.reportable()
		if len(pending) == 0 {
			return
		}
		for _, w := range pending {
			call, cancel := context.WithTimeout(ctx, workTelegramReportTimeout)
			_ = j.deliver(call, w)
			cancel()
		}
		if !sleep(ctx, j.retry) {
			j.mu.Lock()
			j.draining = false
			j.mu.Unlock()
			return
		}
	}
}

// reportable lists the writes with an outcome to report; when there are none it ends the retry under the same lock, so a report journaled at
// that moment starts a new one.
func (j *workTelegramJournal) reportable() []*workTelegramWrite {
	j.mu.Lock()
	defer j.mu.Unlock()
	var out []*workTelegramWrite
	for _, w := range j.open {
		if w.Receipt != nil {
			out = append(out, w)
		}
	}
	if len(out) == 0 {
		j.draining = false
	}
	slices.SortFunc(out, func(a, b *workTelegramWrite) int { return strings.Compare(a.GrantID, b.GrantID) })
	return out
}

// admitsTelegram asks the work core whether the attempt the binding names may be offered the Telegram tools at all: it must serve the owner's own
// assignment in the owner's private Work, the audience a write is held to. The reads of the owner's chats are held to it as well, because the
// account of a personal computer must not be read for another person's Work. Any refusal or failure of the link answers no.
func (j *workTelegramJournal) admitsTelegram(ctx context.Context, binding ports.WorkParticipantBinding) (signer string, admitted bool) {
	grant, err := j.caller.TelegramAuthorize(ctx, binding, ports.TelegramWriteCall{
		Tool: ports.TelegramReadScopeTool, ActionKey: "read-scope:" + binding.HostAttemptID, Peer: "telegram", Summary: "offer the Telegram tools to this attempt",
	})
	if err == nil {
		return grant.Signer, true
	}
	if refused, ok := errors.AsType[*ports.TelegramWriteRefused](err); ok {
		j.log.InfoContext(ctx, "telegram tools not offered to a work attempt", slog.String("code", refused.Code))
		return "", false
	}
	j.log.WarnContext(ctx, "telegram audience of a work attempt not confirmed", slog.Any("error", err))
	return "", false
}

// readCheck is the check each Telegram read of a Work attempt runs before it reads (IMPL-084 phase 7 A13): the audience is asked again, so a read
// after the Work stopped being the owner's own assignment in the owner's private Work is refused, not only the reads at the start of the attempt.
func (j *workTelegramJournal) readCheck(binding ports.WorkParticipantBinding) func(context.Context) error {
	return func(ctx context.Context) error {
		if _, ok := j.admitsTelegram(ctx, binding); !ok {
			return &ports.TelegramWriteRefused{Code: "telegram_audience_changed", Message: "The Telegram tools are no longer available to this attempt: it does not serve the owner's own assignment in the owner's private Work any more."}
		}
		return nil
	}
}

// Recover reads the journal of the previous run and starts the background delivery for the whole run of the host. A write that was granted and
// has no outcome may or may not have reached Telegram, so it is reported as unknown; it is never sent again here. ctx bounds the delivery.
func (j *workTelegramJournal) Recover(ctx context.Context) {
	j.mu.Lock()
	j.ctx = ctx
	entries, err := os.ReadDir(j.dir)
	if err != nil {
		j.mu.Unlock()
		if !errors.Is(err, os.ErrNotExist) {
			j.log.WarnContext(ctx, "work telegram journal unreadable", slog.Any("error", err))
		}
		return
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(j.dir, e.Name()))
		var w workTelegramWrite
		if err != nil || json.Unmarshal(raw, &w) != nil || w.GrantID == "" || w.Binding.Ref.WorkID == "" || w.Binding.Ref.ExecutionRequestID == "" || j.path(w.GrantID) != filepath.Join(j.dir, e.Name()) {
			j.log.WarnContext(ctx, "work telegram journal entry invalid", slog.String("entry", e.Name()))
			continue
		}
		if w.Receipt == nil {
			w.Receipt = &telegramOutcome{Status: ports.TelegramWriteUnknown}
			if err := j.save(&w); err != nil {
				j.log.WarnContext(ctx, "work telegram journal not updated", slog.String("grant", w.GrantID), slog.Any("error", err))
			}
		}
		j.open[w.GrantID] = &w
	}
	pending := len(j.open) > 0
	j.mu.Unlock()
	if pending {
		j.kick()
	}
}

// Wait blocks until the background delivery has ended; it ends with the context given to Recover.
func (j *workTelegramJournal) Wait() { j.wg.Wait() }
