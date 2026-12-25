package hostworker

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// loginRoundClient is the Telegram client of one QR login: its states come in order, the last one stays, and it records the passwords it takes.
type loginRoundClient struct {
	ports.TelegramClient
	mu     sync.Mutex
	states []ports.TelegramLoginState
	taken  []string
}

func (c *loginRoundClient) LoginState(string) (ports.TelegramLoginState, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.states[0]
	if len(c.states) > 1 {
		c.states = c.states[1:]
	}
	return st, nil
}

func (c *loginRoundClient) SubmitPassword(_ context.Context, _, password string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.taken = append(c.taken, password)
	return nil
}

// loginRoundSink is Orchestrator as the pusher sees it: it answers the password once, on the first password_needed push, and can refuse
// the first push.
type loginRoundSink struct {
	mu        sync.Mutex
	pushes    []TelegramLoginPush
	password  string
	failFirst bool
	handed    bool
}

func (s *loginRoundSink) PushTelegramLogin(_ context.Context, in TelegramLoginPush) (TelegramLoginReply, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pushes = append(s.pushes, in)
	if s.failFirst && len(s.pushes) == 1 {
		return TelegramLoginReply{}, errors.New("orchestrator refused the push")
	}
	if in.Phase == string(ports.TelegramLoginPasswordNeeded) && !s.handed {
		s.handed = true
		return TelegramLoginReply{Password: s.password}, nil
	}
	return TelegramLoginReply{}, nil
}

func (s *loginRoundSink) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.pushes)
}

// TestTelegramLoginRoundKeepsTheTokenAndThePasswordOutOfTheLogs runs a whole login: the code is pushed with its token, a refused push is
// logged, a wait before Telegram gave the first code is not pushed (Orchestrator refuses it), the password comes back on the push and goes to the client, and the login ends. The logs must hold neither secret.
func TestTelegramLoginRoundKeepsTheTokenAndThePasswordOutOfTheLogs(t *testing.T) {
	const token = "tg://login?token=ROUND-SECRET-TOKEN"
	const password = "ROUND-SECRET-2FA"
	client := &loginRoundClient{states: []ports.TelegramLoginState{
		{State: ports.TelegramLoginWaitingScan},
		{State: ports.TelegramLoginWaitingScan, TokenURL: token},
		{State: ports.TelegramLoginWaitingScan, TokenURL: token},
		{State: ports.TelegramLoginPasswordNeeded},
		{State: ports.TelegramLoginDone},
	}}
	sink := &loginRoundSink{password: password, failFirst: true}
	var logs bytes.Buffer
	p := NewTelegramLoginPusher(client, sink, slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	p.interval = time.Millisecond
	p.ttl = 5 * time.Second
	p.Start("login-round")
	eventuallyTrue(t, "the login ends with its done push", func() bool { return sink.count() == 4 })
	eventuallyTrue(t, "the pusher forgets the login", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return len(p.running) == 0
	})
	client.mu.Lock()
	taken := append([]string(nil), client.taken...)
	client.mu.Unlock()
	if len(taken) != 1 || taken[0] != password {
		t.Fatalf("the client took %q, want the password once", taken)
	}
	sink.mu.Lock()
	pushes := append([]TelegramLoginPush(nil), sink.pushes...)
	sink.mu.Unlock()
	if pushes[0].Token != token || pushes[1].Token != token || pushes[2].Token != "" || pushes[3].Phase != string(ports.TelegramLoginDone) {
		t.Fatalf("pushes = %+v: the token goes with waiting_scan only, and a wait before Telegram's first code is not pushed", pushes)
	}
	if !strings.Contains(logs.String(), "telegram login push failed") {
		t.Fatalf("the refused push was not logged: %q", logs.String())
	}
	for _, secret := range []string{token, password, "ROUND-SECRET"} {
		if strings.Contains(logs.String(), secret) {
			t.Fatalf("the logs carry a secret: %q", logs.String())
		}
	}
}

// TestTelegramLoginPusherStopsAfterItsWindow keeps a login that never ends: the pusher stops when its window closes.
func TestTelegramLoginPusherStopsAfterItsWindow(t *testing.T) {
	client := &loginRoundClient{states: []ports.TelegramLoginState{{State: ports.TelegramLoginWaitingScan, TokenURL: "tg://login?token=W"}}}
	sink := &loginRoundSink{}
	p := NewTelegramLoginPusher(client, sink, nil)
	p.interval = time.Millisecond
	p.ttl = 30 * time.Millisecond
	p.Start("login-window")
	eventuallyTrue(t, "the window closes", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return len(p.running) == 0
	})
	before := sink.count()
	time.Sleep(20 * time.Millisecond)
	if after := sink.count(); after != before {
		t.Fatalf("pushes went on after the window: %d then %d", before, after)
	}
}

// TestNilPusherDoesNothing keeps a tool service without a pusher working: Start on a nil pusher or without a sink pushes nothing.
func TestNilPusherDoesNothing(_ *testing.T) {
	var none *TelegramLoginPusher
	none.Start("login-none")
	NewTelegramLoginPusher(&loginRoundClient{states: []ports.TelegramLoginState{{State: ports.TelegramLoginDone}}}, nil, nil).Start("login-none")
}

// TestLoginStartsThePusherAndNamesTheSheet starts a login through the tool: the pusher takes the new login over, and the answer names the
// window to post without the token link.
func TestLoginStartsThePusherAndNamesTheSheet(t *testing.T) {
	client := &tgFakeClient{configured: true}
	sink := &loginRoundSink{}
	pusher := NewTelegramLoginPusher(client, sink, nil)
	pusher.interval = time.Millisecond
	pusher.ttl = 50 * time.Millisecond
	svc := NewTelegramTools(client, &tgFakeGate{}).WithLoginPusher(pusher)
	text, err := svc.Call(t.Context(), ports.TelegramToolLogin, "k", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "qr_login") || strings.Contains(text, "tg://") {
		t.Fatalf("login answer does not name the window or carries the link: %s", text)
	}
	eventuallyTrue(t, "the pusher takes the new login over", func() bool { return sink.count() > 0 })
	sink.mu.Lock()
	first := sink.pushes[0]
	sink.mu.Unlock()
	if first.LoginID != "login-1" || first.Token != tgSecretToken {
		t.Fatalf("the first push = %+v; want the login with its token", first)
	}
}
