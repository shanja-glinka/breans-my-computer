package hostworker

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"time"
	"unicode/utf8"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
)

// TelegramLoginPush is the state of one QR login that this computer pushes to Orchestrator. Token is the QR link and is set only while the
// phase is waiting_scan; it lives in memory and is never stored or logged.
type TelegramLoginPush struct {
	LoginID, Phase, Code, Token string
	// Hint is the hint of the two-step password, set only while the login waits for the password.
	Hint string
}

// TelegramLoginReply is Orchestrator's answer to a push. Password is the two-step password the owner gave for the login, handed over once;
// it is empty when none waits.
type TelegramLoginReply struct {
	Password string
}

// TelegramLoginSink carries the login pushes of this computer to Orchestrator.
type TelegramLoginSink interface {
	PushTelegramLogin(ctx context.Context, in TelegramLoginPush) (TelegramLoginReply, error)
}

// Cadence of the login pushes (IMPL-084 Ф3 D6): every two seconds while the login is not terminal. The window outlasts the three minutes a
// login lives on the client, so the push of its end reaches the owner; with a window of the same length the login ended unseen and the
// window kept a dead code for minutes (9.12, live check).
const (
	telegramLoginPushInterval = 2 * time.Second
	telegramLoginPushTTL      = 3*time.Minute + ports.TelegramPasswordTTL + 30*time.Second
	// telegramLoginEndPushTimeout and telegramLoginEndPushTries bound the push of a login that could not start.
	telegramLoginEndPushTimeout = 15 * time.Second
	telegramLoginEndPushTries   = 3
)

// telegramLoginStarter is the client side of a login the owner's window asks for: the login starts under the id Messenger chose.
type telegramLoginStarter interface {
	StartQRLoginAs(ctx context.Context, id string) error
}

// TelegramLoginCommands serves [ports.CommandTelegramLoginStart]: the owner's login window asked for a new code («Получить новый код»,
// IMPL-084 9.12). The login starts under the id of the command and its state goes to the owner by the pusher, like a login an assistant starts.
type TelegramLoginCommands struct {
	Client ports.TelegramClient
	Pusher *TelegramLoginPusher
}

// Handle implements [ports.CommandHandler]. The outcome is a code only; a token or a password never reaches the report.
func (t TelegramLoginCommands) Handle(ctx context.Context, cmd ports.HostCommand, report func(ports.HostCommandUpdate)) {
	fail := func(reason string) { report(ports.HostCommandUpdate{State: ports.CommandFailed, Reason: reason}) }
	starter, ok := t.Client.(telegramLoginStarter)
	if !ok || t.Pusher == nil {
		fail("telegram_unavailable")
		return
	}
	var args ports.TelegramLoginStartArgs
	if err := json.Unmarshal(cmd.Args, &args); err != nil || args.LoginID == "" {
		fail("bad_args")
		return
	}
	if err := starter.StartQRLoginAs(ctx, args.LoginID); err != nil {
		reason := "telegram_login_failed"
		switch {
		case errors.Is(err, ports.ErrTelegramNotConfigured):
			reason = "telegram_not_configured"
		case errors.Is(err, ports.ErrTelegramClosed):
			reason = "telegram_unavailable"
		}
		// The window waits for this login: it reads the reason at once instead of a computer that does not answer.
		t.Pusher.PushEnd(ctx, args.LoginID, reason)
		fail(reason)
		return
	}
	t.Pusher.Start(args.LoginID)
	report(ports.HostCommandUpdate{State: ports.CommandCompleted})
}

// TelegramLoginPusher pushes the state of each QR login of this computer to Orchestrator until the login is terminal or three minutes have
// passed. A password the owner gave comes back on a push and goes straight to the client; the pusher keeps it nowhere else. The pusher logs
// phases and reasons only, never a token, a password or an error text that may carry one.
type TelegramLoginPusher struct {
	client   ports.TelegramClient
	sink     TelegramLoginSink
	log      *slog.Logger
	interval time.Duration
	ttl      time.Duration

	mu      sync.Mutex
	running map[string]bool
	// again marks a running login that was started anew; its pushes run once more when the current window ends.
	again map[string]bool
}

// NewTelegramLoginPusher builds the pusher of this computer's Telegram logins. A nil client or sink makes Start do nothing; log may be nil.
func NewTelegramLoginPusher(client ports.TelegramClient, sink TelegramLoginSink, log *slog.Logger) *TelegramLoginPusher {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &TelegramLoginPusher{client: client, sink: sink, log: log, interval: telegramLoginPushInterval, ttl: telegramLoginPushTTL, running: map[string]bool{}, again: map[string]bool{}}
}

// Start begins the pushes of one login. A login that is already pushed is not pushed twice; a login started again while its earlier pushes
// still run (the owner's «Получить новый код» right after the end was pushed) is pushed again once those end. A nil pusher does nothing.
func (p *TelegramLoginPusher) Start(loginID string) {
	if p == nil || p.client == nil || p.sink == nil || loginID == "" {
		return
	}
	p.mu.Lock()
	if p.running[loginID] {
		p.again[loginID] = true
		p.mu.Unlock()
		return
	}
	p.running[loginID] = true
	p.mu.Unlock()
	go p.run(loginID)
}

// PushEnd pushes one failed state of a login that could not start, with its reason code, so the owner's window reads why at once. The push
// has a bounded context of its own: the command that asked may already be past its deadline.
func (p *TelegramLoginPusher) PushEnd(ctx context.Context, loginID, code string) {
	if p == nil || p.sink == nil || loginID == "" {
		return
	}
	pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), telegramLoginEndPushTimeout)
	defer cancel()
	for range telegramLoginEndPushTries {
		_, err := p.sink.PushTelegramLogin(pctx, TelegramLoginPush{LoginID: loginID, Phase: string(ports.TelegramLoginFailed), Code: code})
		if err == nil {
			return
		}
		p.log.WarnContext(ctx, "telegram login push failed", slog.String("phase", string(ports.TelegramLoginFailed)), slog.String("code", pushErrorCode(err)))
		if pctx.Err() != nil {
			return
		}
		time.Sleep(p.interval)
	}
}

// run pushes the login until its end is pushed, its state is unknown, or the window closes; then it runs again for a login started anew
// meanwhile.
func (p *TelegramLoginPusher) run(loginID string) {
	for {
		p.runOnce(loginID)
		p.mu.Lock()
		if !p.again[loginID] {
			delete(p.running, loginID)
			p.mu.Unlock()
			return
		}
		delete(p.again, loginID)
		p.mu.Unlock()
	}
}

// runOnce is one window of pushes of the login.
func (p *TelegramLoginPusher) runOnce(loginID string) {
	ctx, cancel := context.WithTimeout(context.Background(), p.ttl)
	defer cancel()
	ticker := time.NewTicker(p.interval)
	defer ticker.Stop()
	for {
		if p.pushOnce(ctx, loginID) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// pushOnce sends the state of one login and gives the password of the answer to the client. It reports true when the end of the login has
// been pushed (an end whose push failed is pushed again on the next tick) or its state is unknown. Errors are logged by their code only.
func (p *TelegramLoginPusher) pushOnce(ctx context.Context, loginID string) bool {
	st, err := p.client.LoginState(loginID)
	if err != nil {
		p.log.WarnContext(ctx, "telegram login state unavailable")
		return true
	}
	in := TelegramLoginPush{LoginID: loginID, Phase: string(st.State), Code: st.Error}
	if st.State == ports.TelegramLoginWaitingScan {
		// No code to show: Telegram has not given the first one yet, or the code has expired while Telegram is asked again. A dead code is
		// never pushed: the window would show it as fresh (9.12, live check; Sol F4). Orchestrator refuses a wait without a code.
		if st.TokenURL == "" || (!st.Expires.IsZero() && !time.Now().Before(st.Expires)) {
			return false
		}
		in.Token = st.TokenURL
	}
	if st.State == ports.TelegramLoginPasswordNeeded {
		in.Hint = telegramHint(st.PasswordHint)
	}
	ended := st.State == ports.TelegramLoginDone || st.State == ports.TelegramLoginFailed || st.State == ports.TelegramLoginExpired
	reply, err := p.sink.PushTelegramLogin(ctx, in)
	if err != nil {
		p.log.WarnContext(ctx, "telegram login push failed", slog.String("phase", in.Phase), slog.String("code", pushErrorCode(err)))
		return false
	}
	if reply.Password != "" {
		if err := p.client.SubmitPassword(ctx, loginID, reply.Password); err != nil {
			p.log.WarnContext(ctx, "telegram password not taken", slog.String("phase", in.Phase))
		}
	}
	return ended
}

// telegramHint is the password hint as it may travel: cut to orchv1.MaxTelegramPasswordHintBytes on a rune boundary.
func telegramHint(hint string) string {
	if len(hint) <= orchv1.MaxTelegramPasswordHintBytes {
		return hint
	}
	cut := hint[:orchv1.MaxTelegramPasswordHintBytes]
	for !utf8.ValidString(cut) {
		cut = cut[:len(cut)-1]
	}
	return cut
}

// pushErrorCode is the code of a failed push as it may be logged: the wire code when it is a short word of latin letters and "_", "unknown"
// otherwise; the text of the error is never logged (it may carry what the push carried).
func pushErrorCode(err error) string {
	code := string(wire.CodeOf(err))
	if code == "" || len(code) > 40 {
		return "unknown"
	}
	for _, r := range code {
		if (r < 'a' || r > 'z') && r != '_' {
			return "unknown"
		}
	}
	return code
}
