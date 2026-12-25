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
	"strconv"
	"strings"
	"sync"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
)

// loopTelegramDir is the directory of the loop root that keeps the Telegram writes whose report Orchestrator has not confirmed.
const loopTelegramDir = "telegram-effects"

// loopTelegramRetry is how long the report of a Telegram write waits before it is sent again.
const loopTelegramRetry = 15 * time.Second

// loopTelegramReportTimeout bounds one delivery of a report from the background retry.
const loopTelegramReportTimeout = 20 * time.Second

// loopEffectLink is the part of the loop link that reports the effect of a Telegram write of a live turn to Orchestrator.
type loopEffectLink interface {
	ReportEffect(ctx context.Context, commandID, traceparent string, evidence orchv1.ComputerEffectEvidence) error
}

type loopTelegramBaseKey struct{}

// withLoopTelegramBase carries the frozen scope of a Telegram call (session, conversation, agent, the turn's commands, trace) to the write gate,
// which authorizes through the same action path as every other tool of the turn.
func withLoopTelegramBase(ctx context.Context, req loopv1.ActRequest) context.Context {
	return context.WithValue(ctx, loopTelegramBaseKey{}, req)
}

func loopTelegramBaseOf(ctx context.Context) (loopv1.ActRequest, bool) {
	req, ok := ctx.Value(loopTelegramBaseKey{}).(loopv1.ActRequest)
	return req, ok && len(req.CommandIDs) > 0
}

// loopTelegramWrite is one authorized write the host has not reported yet: what the report needs, and, once the call ended, its evidence.
// It is journaled before the message is sent, so a host that dies in the middle reports the write as unknown instead of forgetting it.
type loopTelegramWrite struct {
	GrantID     string `json:"grantId"`
	EffectFence int64  `json:"effectFence"`
	RandomID    int64  `json:"randomId"`
	CommandID   string `json:"commandId"`
	Tool        string `json:"tool"`
	Trace       string `json:"trace,omitempty"`
	// Evidence is the outcome to report; nil while the call has not ended.
	Evidence *orchv1.ComputerEffectEvidence `json:"evidence,omitempty"`
	// Outcome is what the call became, kept after the report so that a repeat of the same grant replays it and never runs the call again: an
	// edit, a reaction, a read mark and a delete carry no random id that Telegram could drop the repeat by. Nil while the call has not ended.
	Outcome *telegramOutcome `json:"outcome,omitempty"`
	// Delivered is set when Orchestrator took the report. The entry then stays only as the record of the outcome, until telegramOutcomeRetention
	// has passed since At.
	Delivered bool `json:"delivered,omitempty"`
	// At is when the grant was given, in Unix milliseconds.
	At int64 `json:"at,omitempty"`
}

// prior is the outcome a repeat of the grant replays. A write that was journaled and has no outcome may be running or may have been cut off by the
// end of the host, so it is unknown and stays closed to a second run until the owner reconciles it.
func (w *loopTelegramWrite) prior() *ports.TelegramWriteReceipt {
	if w.Outcome == nil {
		return &ports.TelegramWriteReceipt{Status: ports.TelegramWriteUnknown}
	}
	r := w.Outcome.receipt()
	return &r
}

// loopTelegramGate is the write gate of the Telegram tools of a live assistant turn. Authorize asks Messenger, through Orchestrator, for the
// owner-request grant of the write; Report sends the outcome back the same way. A write that was authorized and never reported is reported as
// unknown after a restart and is never sent again by the host. The outcome of every grant stays in the journal for telegramOutcomeRetention, and a
// grant that comes back is answered with it (Prior) instead of being run again.
type loopTelegramGate struct {
	l *AssistantLoops

	// retry is how long the background delivery waits between rounds.
	retry time.Duration
	// heldWait is how long Authorize waits before it asks once more after a telegram_send_held refusal.
	heldWait time.Duration

	mu       sync.Mutex
	open     map[string]*loopTelegramWrite
	draining bool
}

var _ ports.TelegramWriteGate = (*loopTelegramGate)(nil)

func newLoopTelegramGate(l *AssistantLoops) *loopTelegramGate {
	return &loopTelegramGate{l: l, retry: loopTelegramRetry, heldWait: telegramHeldRetryWait, open: map[string]*loopTelegramWrite{}}
}

func (g *loopTelegramGate) dir() string { return filepath.Join(g.l.cfg.Root, loopTelegramDir) }

func (g *loopTelegramGate) path(grantID string) string {
	sum := sha256.Sum256([]byte(grantID))
	return filepath.Join(g.dir(), hex.EncodeToString(sum[:])+".json")
}

// Authorize asks Messenger for the grant of one write under the service's action key. A refusal, or a failure to confirm, sends nothing; a refusal
// that says an earlier write is still held is asked once more after telegramHeldRetryWait.
func (g *loopTelegramGate) Authorize(ctx context.Context, call ports.TelegramWriteCall) (ports.TelegramWriteGrant, error) {
	base, ok := loopTelegramBaseOf(ctx)
	if !ok {
		return ports.TelegramWriteGrant{}, errors.New("telegram writes are available only inside a turn of the assistant")
	}
	if _, ok := g.l.cfg.Link.(loopEffectLink); !ok {
		return ports.TelegramWriteGrant{}, errors.New(telegramWritesOffText)
	}
	cards := g.l.telegramCards
	if held := cards.shown(call.ActionKey); held != nil {
		return ports.TelegramWriteGrant{}, held
	}
	write := loopv1.TelegramWriteArgs{Peer: call.Peer, ArgsDigest: call.ArgsDigest, Text: call.Text, PeerTitle: call.PeerTitle}
	args, err := json.Marshal(write)
	if err != nil {
		return ports.TelegramWriteGrant{}, err
	}
	req := base
	req.Tool, req.ActionKey, req.Arguments = call.Tool, call.ActionKey, args
	receipt, err := g.l.act(ctx, req)
	if err == nil && receipt.Status != loopv1.ActApplied && receipt.Code == ports.TelegramCodeHeld {
		// An earlier write of the pair is still being confirmed, which usually takes seconds: ask once more before giving up.
		if !sleep(ctx, g.heldWait) {
			return ports.TelegramWriteGrant{}, ctx.Err()
		}
		receipt, err = g.l.act(ctx, req)
	}
	var held *heldTelegram
	if err == nil && receipt.Code == loopv1.CodeTelegramNeedsPress && cards != nil {
		// The session has read another person's words: the owner sees exactly what would go and presses (D-227 item 4).
		if held, err = cards.prepare(ctx, call, base.Arguments, g.l.agentNameOf(threadOfKey(call.ActionKey), base.CommandIDs)); err != nil {
			return ports.TelegramWriteGrant{}, fmt.Errorf("nothing was sent, and the action could not be shown to the owner: %w", err)
		}
		write.Card, write.PeerTitle = &held.card, held.title
		if req.Arguments, err = json.Marshal(write); err != nil {
			return ports.TelegramWriteGrant{}, err
		}
		receipt, err = g.l.act(ctx, req)
		if err == nil && receipt.TelegramCardID != "" {
			return ports.TelegramWriteGrant{}, cards.hold(ctx, held, receipt)
		}
		cards.discard(held)
	}
	if err != nil {
		return ports.TelegramWriteGrant{}, errors.New("nothing was sent: the product did not answer. Tell the owner that this did not go, and do it again only when they ask")
	}
	if receipt.Status != loopv1.ActApplied {
		return ports.TelegramWriteGrant{}, errors.New(loopTelegramRefusal(receipt))
	}
	grant, ok := receipt.Grant()
	if !ok || grant.RandomID == 0 {
		return ports.TelegramWriteGrant{}, errors.New("the product did not grant the write, so nothing was sent")
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pruneLocked(ctx)
	if earlier, replay := g.open[grant.GrantID]; replay {
		return ports.TelegramWriteGrant{GrantID: grant.GrantID, RandomID: grant.RandomID, Prior: earlier.prior()}, nil
	}
	w := &loopTelegramWrite{
		GrantID: grant.GrantID, EffectFence: grant.EffectFence, RandomID: grant.RandomID, CommandID: base.CommandIDs[0], Tool: call.Tool, Trace: base.Trace,
		At: g.l.cfg.Now().UnixMilli(),
	}
	if err := g.save(w); err != nil {
		return ports.TelegramWriteGrant{}, fmt.Errorf("the write could not be journaled on this computer, so nothing was sent: %w", err)
	}
	g.open[grant.GrantID] = w
	return ports.TelegramWriteGrant{GrantID: grant.GrantID, RandomID: grant.RandomID}, nil
}

// pruneLocked drops the delivered entries whose outcome has been kept for telegramOutcomeRetention. Caller holds g.mu.
func (g *loopTelegramGate) pruneLocked(ctx context.Context) {
	cutoff := g.l.cfg.Now().Add(-telegramOutcomeRetention).UnixMilli()
	for id, w := range g.open {
		if !w.Delivered || w.At >= cutoff {
			continue
		}
		delete(g.open, id)
		if err := os.Remove(g.path(id)); err != nil && !errors.Is(err, os.ErrNotExist) {
			g.l.cfg.Log.WarnContext(ctx, "telegram effect journal not removed", slog.String("grant", id), slog.Any("error", err))
		}
	}
}

// Report journals the outcome of a granted write and sends it to Orchestrator. A report that cannot be sent stays journaled and is retried in
// the background, so the outcome is never lost with the process.
func (g *loopTelegramGate) Report(ctx context.Context, grant ports.TelegramWriteGrant, receipt ports.TelegramWriteReceipt) error {
	g.mu.Lock()
	w := g.open[grant.GrantID]
	if w == nil {
		g.mu.Unlock()
		return errors.New("the grant is not open on this computer")
	}
	evidence := loopTelegramEvidence(w, receipt)
	w.Evidence = &evidence
	w.Outcome = telegramOutcomeOf(receipt)
	err := g.save(w)
	g.mu.Unlock()
	if err != nil {
		g.kick()
		return err
	}
	return g.deliver(ctx, w)
}

// deliver sends the evidence of one write. A report Orchestrator took, or refused for good, ends the delivery: the entry stays as the record of the
// outcome until the retention has passed; any other failure keeps it undelivered and starts the background retry.
func (g *loopTelegramGate) deliver(ctx context.Context, w *loopTelegramWrite) error {
	link, ok := g.l.cfg.Link.(loopEffectLink)
	g.mu.Lock()
	evidence := w.Evidence
	g.mu.Unlock()
	if !ok || evidence == nil {
		return errors.New(telegramWritesOffText)
	}
	err := link.ReportEffect(ctx, w.CommandID, w.Trace, *evidence)
	if err != nil && !errors.Is(err, orch.ErrStaleFence) && !errors.Is(err, orch.ErrNotFound) && !errors.Is(err, orch.ErrInvalid) {
		g.kick()
		return err
	}
	if err != nil {
		g.l.cfg.Log.WarnContext(ctx, "telegram effect report refused", slog.String("grant", w.GrantID), slog.Any("error", err))
	}
	g.mu.Lock()
	w.Delivered = true
	if saveErr := g.save(w); saveErr != nil {
		g.l.cfg.Log.WarnContext(ctx, "telegram effect journal not updated", slog.String("grant", w.GrantID), slog.Any("error", saveErr))
	}
	g.mu.Unlock()
	return err
}

// save writes the journal entry of a write durably. Caller holds g.mu.
func (g *loopTelegramGate) save(w *loopTelegramWrite) error {
	if err := os.MkdirAll(g.dir(), 0o700); err != nil {
		return err
	}
	return g.l.writeDurable(g.path(w.GrantID), func() ([]byte, error) { return json.Marshal(w) })
}

// kick starts the background retry of the reports that are journaled and not yet taken, unless it already runs.
func (g *loopTelegramGate) kick() {
	ctx := g.l.ctx
	if ctx == nil || ctx.Err() != nil {
		return
	}
	g.mu.Lock()
	if g.draining {
		g.mu.Unlock()
		return
	}
	g.draining = true
	g.mu.Unlock()
	g.l.sessionsWG.Go(func() { g.drain(ctx) })
}

// drain sends every journaled report, again and again until Orchestrator took each one or the runtime ends.
func (g *loopTelegramGate) drain(ctx context.Context) {
	for {
		pending := g.reportable()
		if len(pending) == 0 {
			return
		}
		for _, w := range pending {
			call, cancel := context.WithTimeout(loopTrace(ctx, w.Trace), loopTelegramReportTimeout)
			_ = g.deliver(call, w)
			cancel()
		}
		select {
		case <-ctx.Done():
			g.mu.Lock()
			g.draining = false
			g.mu.Unlock()
			return
		case <-time.After(g.retry):
		}
	}
}

// reportable lists the writes with an outcome to report; when there are none it ends the retry under the same lock, so a report journaled
// at that moment starts a new one.
func (g *loopTelegramGate) reportable() []*loopTelegramWrite {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []*loopTelegramWrite
	for _, w := range g.open {
		if w.Evidence != nil && !w.Delivered {
			out = append(out, w)
		}
	}
	if len(out) == 0 {
		g.draining = false
	}
	slices.SortFunc(out, func(a, b *loopTelegramWrite) int { return strings.Compare(a.GrantID, b.GrantID) })
	return out
}

// recover reads the journal of the previous run. A write that was authorized and has no outcome may or may not have reached Telegram, so it is
// reported as unknown (the owner is asked); it is never sent again here. The delivered entries come back as the record of their outcomes.
func (g *loopTelegramGate) recover(ctx context.Context) {
	entries, err := os.ReadDir(g.dir())
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			g.l.cfg.Log.WarnContext(ctx, "telegram effect journal unreadable", slog.Any("error", err))
		}
		return
	}
	g.mu.Lock()
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(g.dir(), e.Name()))
		var w loopTelegramWrite
		if err != nil || json.Unmarshal(raw, &w) != nil || w.GrantID == "" || w.CommandID == "" || w.EffectFence < 1 || g.path(w.GrantID) != filepath.Join(g.dir(), e.Name()) {
			g.l.cfg.Log.WarnContext(ctx, "telegram effect journal entry invalid", slog.String("entry", e.Name()))
			continue
		}
		if w.Evidence == nil && !w.Delivered {
			w.Evidence = &orchv1.ComputerEffectEvidence{EffectGrantID: w.GrantID, EffectFence: w.EffectFence, Status: orchv1.EffectUnknown}
			w.Outcome = &telegramOutcome{Status: ports.TelegramWriteUnknown}
			if err := g.save(&w); err != nil {
				g.l.cfg.Log.WarnContext(ctx, "telegram effect journal not updated", slog.String("grant", w.GrantID), slog.Any("error", err))
			}
		}
		g.open[w.GrantID] = &w
	}
	g.pruneLocked(ctx)
	pending := false
	for _, w := range g.open {
		pending = pending || !w.Delivered
	}
	g.mu.Unlock()
	if pending {
		g.kick()
	}
}

// loopTelegramEvidence is the report of a write's outcome: sent, with its readback receipt; refused by Telegram before it changed anything, with
// the proof that nothing can click for the grant any more; or unknown.
func loopTelegramEvidence(w *loopTelegramWrite, receipt ports.TelegramWriteReceipt) orchv1.ComputerEffectEvidence {
	out := orchv1.ComputerEffectEvidence{EffectGrantID: w.GrantID, EffectFence: w.EffectFence}
	switch receipt.Status {
	case ports.TelegramWriteConfirmed:
		out.Status, out.ReceiptID = orchv1.EffectConfirmed, loopTelegramReceiptID(w, receipt)
	case ports.TelegramWriteFailed:
		out.Status, out.StopProof = orchv1.EffectNotClicked, orchv1.StopSenderClosed
	default:
		out.Status = orchv1.EffectUnknown
	}
	return out
}

// loopTelegramReceiptID names what Telegram gave as "peer:id[,id]", or "dedup:<random id>" when it recognized the write as already sent.
func loopTelegramReceiptID(w *loopTelegramWrite, receipt ports.TelegramWriteReceipt) string {
	if len(receipt.MessageIDs) == 0 {
		return "dedup:" + strconv.FormatInt(w.RandomID, 10)
	}
	ids := make([]string, len(receipt.MessageIDs))
	for i, id := range receipt.MessageIDs {
		ids[i] = strconv.Itoa(id)
	}
	return receipt.PeerRef + ":" + strings.Join(ids, ",")
}

// loopTelegramRefusal is the text the model reads when Messenger refused a write.
func loopTelegramRefusal(receipt loopv1.ActReceipt) string {
	text := strings.TrimSpace(receipt.Text)
	switch {
	case text == "" && receipt.Code == "":
		return "the write was refused and nothing was sent"
	case receipt.Code == "":
		return text + " Nothing was sent."
	case text == "":
		return "the write was refused (" + receipt.Code + ") and nothing was sent"
	}
	return text + " (" + receipt.Code + ") Nothing was sent."
}

// agentNameOf is the name of the agent of the thread, as the inputs the turn took carry it. It signs what the agent sends. An empty name signs
// as the agent of Breans without a name.
func (l *AssistantLoops) agentNameOf(threadID string, commandIDs []string) string {
	l.mu.Lock()
	s := l.threads[threadID]
	l.mu.Unlock()
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range commandIDs {
		if in := s.st.Inputs[id]; in != nil && in.Args.AgentName != "" {
			return in.Args.AgentName
		}
	}
	return ""
}

// telegramCall serves one Telegram tool call of a turn. The scope of a write is the thread and the turn, so a repeat of an identical write in
// the turn meets the same grant and the same random id. A run of a Telegram dialog (scope) is served only under the account that watches
// its chat (account, 0 before the first report).
func (l *AssistantLoops) telegramCall(ctx context.Context, req loopv1.ActRequest, call ports.ToolCall, run telegramRunScope) ports.ToolResult {
	if l.telegram == nil {
		return ports.ToolResult{Text: "Telegram is not available on this computer."}
	}
	if run.peer != "" && run.account == 0 {
		return ports.ToolResult{Text: "The computer has not confirmed the Telegram account of this correspondence yet, so nothing was read or sent. It does within a minute of the assignment; the next run goes on."}
	}
	tools := l.telegram.WithAgent(l.agentNameOf(call.ThreadID, req.CommandIDs)).WithAccount(run.account)
	if run.peer != "" {
		// The limit is checked again after the waits on Telegram; a read also needs the watcher's latest list to hold the same binding, so a
		// rebinding or an ended dialog closes the chat to this run within one sync. Messenger checks the binding of every write itself.
		tools = tools.WithUntil(run.until, l.cfg.Now).WithReadWindow(func(ctx context.Context) (context.Context, context.CancelFunc, error) {
			if l.telegramWatch == nil {
				return ctx, func() {}, errors.New(telegramBindingClosedText)
			}
			read, cancel, ok := l.telegramWatch.ReadContext(ctx, run.assignment, run.peer, run.generation)
			if !ok {
				return ctx, cancel, errors.New(telegramBindingClosedText)
			}
			return read, cancel, nil
		})
	}
	text, err := tools.Call(withLoopTelegramBase(ctx, req), call.Tool, call.ThreadID+":"+call.TurnID, call.Arguments)
	if shown, ok := errors.AsType[*telegramCardShown](err); ok {
		return ports.ToolResult{Success: true, Text: shown.answer()}
	}
	if err != nil {
		return ports.ToolResult{Text: err.Error()}
	}
	return ports.ToolResult{Success: true, Text: telegramSentAnswer(call.Tool, call.Arguments, text, run.peer)}
}

// telegramRunScope is what bounds the Telegram calls of a run of a Telegram dialog (D-194 item 2); the zero value bounds nothing.
type telegramRunScope struct {
	peer       string
	account    int64
	until      *time.Time
	assignment string
	generation int64
}

// telegramBindingClosedText answers a read of a run whose dialog the computer's latest list no longer holds as it was.
const telegramBindingClosedText = "this computer cannot confirm that the correspondence is still bound to this chat: it was changed or ended, or the computer has not synced it within the last minutes. Nothing was read. Look at the assignment; if it is still yours, the next run goes on"

// namesTelegramPeer reports whether an assignments call sets the chat of a Telegram dialog, the only operation that needs the account of this
// computer; any other call does not wait on Telegram.
func namesTelegramPeer(args json.RawMessage) bool {
	var in struct {
		Ops []struct {
			TelegramPeer *string `json:"telegramPeer"`
		} `json:"ops"`
	}
	if json.Unmarshal(args, &in) != nil {
		return false
	}
	for _, op := range in.Ops {
		if op.TelegramPeer != nil && strings.TrimSpace(*op.TelegramPeer) != "" {
			return true
		}
	}
	return false
}
