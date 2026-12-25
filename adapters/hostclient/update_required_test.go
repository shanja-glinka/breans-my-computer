package hostclient_test

import (
	"context"
	"errors"
	"testing"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostclient"
)

// failingTransport answers every request with err.
type failingTransport struct{ err error }

func (f failingTransport) Post(context.Context, string, string, any, any) error { return f.err }

// TestPollsMapTheUpdateRefusalToATypedError: the Orchestrator refuses a host below the release floor with a state refusal whose message is
// host_update_required; both polls return orch.ErrHostUpdateRequired and never the lost lease, while any other state refusal stays a lost
// lease (D-191 item 2, IMPL-084 phase 7 A04).
func TestPollsMapTheUpdateRefusalToATypedError(t *testing.T) {
	t.Parallel()
	update := hostclient.New(failingTransport{wire.NewError(wire.CodeInvalidState, orch.ErrHostUpdateRequired.Error())}, "host")
	if _, _, err := update.Poll(context.Background()); !errors.Is(err, orch.ErrHostUpdateRequired) || errors.Is(err, orch.ErrLeaseLost) {
		t.Fatalf("turn poll: %v", err)
	}
	if _, err := update.PollCommands(context.Background()); !errors.Is(err, orch.ErrHostUpdateRequired) || errors.Is(err, orch.ErrLeaseLost) {
		t.Fatalf("command poll: %v", err)
	}
	other := hostclient.New(failingTransport{wire.NewError(wire.CodeInvalidState, "")}, "host")
	if _, _, err := other.Poll(context.Background()); !errors.Is(err, orch.ErrLeaseLost) || errors.Is(err, orch.ErrHostUpdateRequired) {
		t.Fatalf("another state refusal: %v", err)
	}
}
