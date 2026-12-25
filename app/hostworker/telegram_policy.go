package hostworker

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// telegramSendBurst is how many writes the account of this host may make at once; the bucket of the core's own send-rate limit starts full.
const telegramSendBurst = 5

// telegramSendRefill is how long the bucket takes to take back one write: five writes at once, then one every twelve seconds (five a minute). The
// core limits its own rate before Telegram does, so a model that loops never reaches the flood wait of the account.
const telegramSendRefill = 12 * time.Second

// telegramOutcomeRetention is how long a host keeps the outcome of a granted write after Orchestrator took its report, so that a repeat of the same
// grant replays the outcome instead of changing the chat again (D-191 item 6: the records of the live loop live fourteen days).
const telegramOutcomeRetention = 14 * 24 * time.Hour

// telegramSignatureLead opens the signature line of a message an agent sends for the owner when the owner asked to sign it (D-194).
const telegramSignatureLead = "[Агент Breans"

// telegramSendLimiter is the token bucket of the writes of one Telegram account. It is shared by every service copy of the host, so the live loop
// and the Work attempts draw from the same bucket. A nil limiter admits everything.
type telegramSendLimiter struct {
	mu     sync.Mutex
	now    func() time.Time
	tokens float64
	at     time.Time
	// wait sleeps for d and reports false when ctx ended first.
	wait func(ctx context.Context, d time.Duration) bool
}

// newTelegramSendLimiter builds a full bucket that reads time from now.
func newTelegramSendLimiter(now func() time.Time) *telegramSendLimiter {
	return &telegramSendLimiter{now: now, tokens: telegramSendBurst, at: now(), wait: sleep}
}

// fill gives back the tokens the time since the last call earned. Caller holds l.mu.
func (l *telegramSendLimiter) fill() {
	now := l.now()
	if d := now.Sub(l.at); d > 0 {
		l.tokens = min(telegramSendBurst, l.tokens+float64(d)/float64(telegramSendRefill))
	}
	l.at = now
}

// telegramSendCost is what n messages cost in the bucket: one token a message, at least one. A call never costs more than the whole bucket,
// because a forward carries at most telegramForwardMax messages and its signed line.
func telegramSendCost(n int) float64 { return float64(min(max(n, 1), telegramSendBurst)) }

// telegramForwardMax is how many messages one forward carries: with its signed line it costs the whole bucket at most (IMPL-084 phase 7 A12).
const telegramForwardMax = telegramSendBurst - 1

// telegramRateWaitMax bounds how long a granted write waits for the bucket; the bucket refills a whole burst in telegramSendBurst refills.
const telegramRateWaitMax = telegramSendBurst*telegramSendRefill + time.Second

// errTelegramRateLimited is the failure of a granted write that could not wait for the send bucket any longer: nothing was sent.
var errTelegramRateLimited = errors.New("too many Telegram writes in a short time and the call could not wait any longer; nothing was sent, make the call again later")

// telegramLimiters holds the one send bucket of each Telegram client of the process: the live loop and the Work attempts of the host use the same
// account, so they draw from the same bucket whichever service copy makes the call (IMPL-084 phase 7 A12).
var telegramLimiters sync.Map //nolint:gochecknoglobals // one bucket per Telegram account of the process, shared by every service copy

// telegramLimiterOf returns the bucket of client, made on first use. A nil client has its own bucket, which a service without a client never uses.
func telegramLimiterOf(client ports.TelegramClient) *telegramSendLimiter {
	if client == nil {
		return newTelegramSendLimiter(time.Now)
	}
	l, _ := telegramLimiters.LoadOrStore(client, newTelegramSendLimiter(time.Now))
	return l.(*telegramSendLimiter)
}

// telegramWaitMargin is the time a write keeps, after its wait for the bucket, for its grant, its Telegram call and the lookup of a recorded
// outcome; a wait that would leave less before the call's deadline is not begun.
const telegramWaitMargin = 5 * time.Second

// ready waits until the bucket holds the cost of n messages, for at most telegramRateWaitMax, and takes nothing: the write asks for its grant
// only after the wait, so a grant is never held while the bucket refills (IMPL-084 phase 7 R3-03, R5-01). It fails at once when the wait would pass
// that bound or leave less than telegramWaitMargin before the deadline of ctx, so the grant that follows is still asked for with a live
// context (R4-02), and it fails when ctx ends.
func (l *telegramSendLimiter) ready(ctx context.Context, n int) error {
	bound := time.Now().Add(telegramRateWaitMax)
	if deadline, ok := ctx.Deadline(); ok && deadline.Add(-telegramWaitMargin).Before(bound) {
		bound = deadline.Add(-telegramWaitMargin)
	}
	for {
		d, ok := l.peek(n)
		if ok {
			return nil
		}
		if time.Now().Add(d).After(bound) {
			return errTelegramRateLimited
		}
		if !l.wait(ctx, d) {
			return errors.Join(errTelegramRateLimited, ctx.Err())
		}
	}
}

// reserve takes the cost of n messages out of the bucket. When the bucket holds less it takes nothing and returns how long to wait.
func (l *telegramSendLimiter) reserve(n int) (time.Duration, bool) { return l.admit(n, true) }

// peek reports whether the bucket holds the cost of n messages, or how long to wait for it, and takes nothing.
func (l *telegramSendLimiter) peek(n int) (time.Duration, bool) { return l.admit(n, false) }

// admit is reserve when take is set and peek otherwise.
func (l *telegramSendLimiter) admit(n int, take bool) (time.Duration, bool) {
	if l == nil {
		return 0, true
	}
	need := telegramSendCost(n)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.fill()
	if l.tokens >= need {
		if take {
			l.tokens -= need
		}
		return 0, true
	}
	return time.Duration((need - l.tokens) * float64(telegramSendRefill)), false
}

// telegramSignatureHeader is the signature line of the agent: "[Breans agent · <name>] in Russian", or without the name when the agent's name is not known.
// The name is cut and cleaned like the name of a chat in a receipt, and its brackets are replaced so it cannot close the line.
func telegramSignatureHeader(agent string) string {
	name := strings.NewReplacer("[", "(", "]", ")").Replace(telegramLabelOf(agent))
	if name == "" {
		return telegramSignatureLead + "]"
	}
	return telegramSignatureLead + " · " + name + "]"
}

// withoutLeadingSignature drops a signature line of an agent at the start of the new text of an edit, as older versions put it, with the
// blank line after it: an edit that copies such a message neither keeps a signature the owner did not ask for nor gets a second one at the
// end. A new message is sent as written.
func withoutLeadingSignature(text string) string {
	if !strings.HasPrefix(text, telegramSignatureLead) {
		return text
	}
	line, rest, _ := strings.Cut(text, "\n")
	if !strings.HasSuffix(line, "]") {
		return text
	}
	return strings.TrimLeft(rest, "\n")
}

// signed returns the text of a message the agent sends or edits. A message goes as the owner wrote it through the agent, without a signature,
// unless the owner asked to sign it (D-194, which replaces the signature of every send in D-187 item 7 and D-191 item 5); then the signature
// line of the agent is the last line. A text that already ends with this agent's signature line is kept as it is, so an edit that copies a
// signed message is not signed twice; an empty text becomes the signature alone, which is what a signed file without a caption carries. The
// signed text must still fit one message.
func (t *TelegramTools) signed(text string, sign bool) (string, error) {
	if !sign {
		return text, nil
	}
	footer := telegramSignatureHeader(t.agent)
	out := text + "\n\n" + footer
	switch {
	case text == "":
		out = footer
	case text == footer || strings.HasSuffix(text, "\n"+footer):
		out = text
	}
	if utf8.RuneCountInString(out) > telegramTextMax {
		return "", fmt.Errorf("%w: the text with the signature of the agent holds at most %d characters", ports.ErrTelegramInvalidInput, telegramTextMax)
	}
	return out, nil
}

// telegramReplay answers a write whose grant already has a recorded outcome, without running it again. A confirmed outcome answers as the first
// run did; a failed one says nothing was changed and that the same action is not run again; an outcome that is not known stays closed to the call
// until the owner reconciles it.
func telegramReplay(tool, peer string, prior ports.TelegramWriteReceipt) (string, error) {
	peerRef := prior.PeerRef
	if peerRef == "" {
		peerRef = peer
	}
	switch prior.Status {
	case ports.TelegramWriteConfirmed:
		return telegramJSON(telegramWriteView{Status: "already_sent", MessageIDs: prior.MessageIDs, Peer: peerRef}), nil
	case ports.TelegramWriteFailed:
		reason := prior.Code
		if reason == "" {
			reason = "refused"
		}
		return "", fmt.Errorf("the %s call was refused earlier (%s) and changed nothing; it is not run again under the same action: ask the owner what to do", tool, reason)
	}
	return "", fmt.Errorf("telegram did not confirm the %s call earlier, so its outcome is unknown: it is never run again, ask the owner", tool)
}

// telegramOutcome is the outcome of a write as a host journal keeps it. The error text of a failure and the text of the write are not kept.
type telegramOutcome struct {
	Status     ports.TelegramWriteStatus `json:"status"`
	MessageIDs []int                     `json:"messageIds,omitempty"`
	PeerRef    string                    `json:"peerRef,omitempty"`
	// Peer is the name the owner reads for the chat; empty when none is known.
	Peer string `json:"peer,omitempty"`
	// Code is the safe code of a failed write; empty when there is none.
	Code string `json:"code,omitempty"`
}

// telegramOutcomeOf keeps the part of a receipt a journal retains.
func telegramOutcomeOf(r ports.TelegramWriteReceipt) *telegramOutcome {
	return &telegramOutcome{Status: r.Status, MessageIDs: append([]int(nil), r.MessageIDs...), PeerRef: r.PeerRef, Peer: r.Peer, Code: r.Code}
}

// receipt returns the outcome as the receipt a caller replays.
func (o *telegramOutcome) receipt() ports.TelegramWriteReceipt {
	return ports.TelegramWriteReceipt{Status: o.Status, MessageIDs: append([]int(nil), o.MessageIDs...), PeerRef: o.PeerRef, Peer: o.Peer, Code: o.Code}
}
