package hostclient

import (
	"context"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/hostv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// tgLoginTransport records the call of one host route and answers the password it is given.
type tgLoginTransport struct {
	path, route string
	in          orchv1.TelegramLoginPush
	password    string
}

func (t *tgLoginTransport) Post(_ context.Context, path, route string, in, out any) error {
	t.path, t.route = path, route
	if push, ok := in.(orchv1.TelegramLoginPush); ok {
		t.in = push
	}
	if reply, ok := out.(*orchv1.TelegramLoginReply); ok {
		reply.Password = t.password
	}
	return nil
}

func TestPushTelegramLoginPostsTheStateOnTheHostRoute(t *testing.T) {
	tr := &tgLoginTransport{password: "pw-host"}
	c := &Client{http: tr, hostID: "host-1"}
	reply, err := c.PushTelegramLogin(context.Background(), hostworker.TelegramLoginPush{LoginID: "a1b2", Phase: "waiting_scan", Token: "tg://login?token=H"})
	if err != nil || reply.Password != "pw-host" {
		t.Fatalf("reply = %+v, %v; want the password", reply, err)
	}
	if tr.path != "/internal/v1/hosts/host-1/telegram:login" || tr.route != hostv1.RouteClass {
		t.Fatalf("posted to %q on route %q", tr.path, tr.route)
	}
	if tr.in.LoginID != "a1b2" || tr.in.Phase != "waiting_scan" || tr.in.Token != "tg://login?token=H" {
		t.Fatalf("posted %+v", tr.in)
	}
}
