package hostworker

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// startingClient is a Telegram client that starts logins under a given id.
type startingClient struct {
	loginRoundClient
	started []string
	err     error
}

func (c *startingClient) StartQRLoginAs(_ context.Context, id string) error {
	c.started = append(c.started, id)
	return c.err
}

func telegramStartCommand(t *testing.T, id string) ports.HostCommand {
	t.Helper()
	args, err := json.Marshal(ports.TelegramLoginStartArgs{LoginID: id})
	if err != nil {
		t.Fatal(err)
	}
	return ports.HostCommand{ID: "cmd-1", Kind: ports.CommandTelegramLoginStart, Args: args}
}

// TestTelegramLoginCommandStartsTheLoginOfTheWindow starts the login under the id of the command and pushes its state, like a login an
// assistant starts (IMPL-084 9.12).
func TestTelegramLoginCommandStartsTheLoginOfTheWindow(t *testing.T) {
	client := &startingClient{states: []ports.TelegramLoginState{{State: ports.TelegramLoginDone}}}
	sink := &loginRoundSink{}
	pusher := NewTelegramLoginPusher(client, sink, nil)
	pusher.interval = time.Millisecond
	var got ports.HostCommandUpdate
	CommandRouter{Telegram: TelegramLoginCommands{Client: client, Pusher: pusher}}.Handle(context.Background(), telegramStartCommand(t, "login-1"), func(u ports.HostCommandUpdate) { got = u })
	if got.State != ports.CommandCompleted || len(client.started) != 1 || client.started[0] != "login-1" {
		t.Fatalf("report %+v, started %v", got, client.started)
	}
	eventuallyTrue(t, "the state of the login is pushed", func() bool { return sink.count() == 1 })
}

// TestTelegramLoginCommandPushesWhyItDidNotStart reports a login that could not start to the owner's window at once, with the reason.
func TestTelegramLoginCommandPushesWhyItDidNotStart(t *testing.T) {
	client := &startingClient{err: ports.ErrTelegramNotConfigured}
	sink := &loginRoundSink{}
	var got ports.HostCommandUpdate
	TelegramLoginCommands{Client: client, Pusher: NewTelegramLoginPusher(client, sink, nil)}.Handle(context.Background(), telegramStartCommand(t, "login-1"), func(u ports.HostCommandUpdate) { got = u })
	if got.State != ports.CommandFailed || got.Reason != "telegram_not_configured" {
		t.Fatalf("report %+v", got)
	}
	if sink.count() != 1 || sink.pushes[0].Phase != string(ports.TelegramLoginFailed) || sink.pushes[0].Code != "telegram_not_configured" || sink.pushes[0].LoginID != "login-1" {
		t.Fatalf("pushes %+v", sink.pushes)
	}
}

// TestTelegramLoginCommandRefusesBadArgsAndAMissingClient starts nothing for a command without a login id or a host without Telegram.
func TestTelegramLoginCommandRefusesBadArgsAndAMissingClient(t *testing.T) {
	client := &startingClient{}
	var got ports.HostCommandUpdate
	report := func(u ports.HostCommandUpdate) { got = u }
	TelegramLoginCommands{Client: client, Pusher: NewTelegramLoginPusher(client, &loginRoundSink{}, nil)}.Handle(context.Background(), ports.HostCommand{Kind: ports.CommandTelegramLoginStart, Args: []byte("{}")}, report)
	if got.Reason != "bad_args" || len(client.started) != 0 {
		t.Fatalf("bad args: %+v, %v", got, client.started)
	}
	TelegramLoginCommands{Client: &loginRoundClient{}, Pusher: NewTelegramLoginPusher(client, &loginRoundSink{}, nil)}.Handle(context.Background(), telegramStartCommand(t, "login-1"), report)
	if got.Reason != "telegram_unavailable" {
		t.Fatalf("no starter: %+v", got)
	}
}
