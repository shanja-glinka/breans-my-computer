package hostclient_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/hostv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostclient"
)

func TestPollCommandsPreservesRequestingActor(t *testing.T) {
	t.Parallel()
	client := hostclient.New(commandTransport{}, "host")
	commands, err := client.PollCommands(context.Background())
	if err != nil || len(commands) != 2 {
		t.Fatalf("commands=%+v err=%v", commands, err)
	}
	for i, actor := range []string{"initiator", "other-actor"} {
		if commands[i].RequestedBy != actor || commands[i].HostID != "host" {
			t.Fatalf("command %d lost actor/host: %+v", i, commands[i])
		}
	}
}

type commandTransport struct{}

func (commandTransport) Post(_ context.Context, path, route string, _, out any) error {
	if path != hostv1.CommandsPollPath("host") || route != hostv1.RouteClass {
		return errors.New("unexpected command poll route")
	}
	return json.Unmarshal([]byte(`{"v":1,"commands":[{"id":"start","kind":"login_start","requestedBy":"initiator"},{"id":"input","kind":"login_input","requestedBy":"other-actor"}]}`), out)
}
