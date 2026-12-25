package workbridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

// rawPoll keeps the raw body of the last poll that a test server received.
type rawPoll struct {
	mu   sync.Mutex
	body []byte
}

// last returns the raw body of the last poll.
func (p *rawPoll) last() []byte {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.body
}

// rawPollCore starts a test server that keeps the raw body of each poll and answers it with answer.
func rawPollCore(t *testing.T, answer any) (*httptest.Server, *rawPoll) {
	t.Helper()
	p := &rawPoll{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var buf bytes.Buffer
		if _, err := buf.ReadFrom(r.Body); err != nil {
			t.Errorf("read poll body: %v", err)
		}
		p.mu.Lock()
		p.body = buf.Bytes()
		p.mu.Unlock()
		machinehttp.WriteJSON(w, http.StatusOK, answer)
	}))
	t.Cleanup(srv.Close)
	return srv, p
}

// TestPollWithoutTypedWorkKeepsTheOrdinaryBody checks that a bridge without the typed option polls with the body it always sent:
// the raw bytes carry no contract version.
func TestPollWithoutTypedWorkKeepsTheOrdinaryBody(t *testing.T) {
	srv, poll := rawPollCore(t, workbridgev1.CommandsResponse{Header: wire.V1()})
	if _, err := newBridge(t, srv, fixedStates{}).PollCommands(context.Background(), 1); err != nil {
		t.Fatalf("poll: %v", err)
	}
	want, err := json.Marshal(workbridgev1.HostCommandsRequest{Header: wire.V1(), Limit: 1, WaitMS: workbridgev1.MaxWaitMS})
	if err != nil {
		t.Fatal(err)
	}
	if got := poll.last(); !bytes.Equal(got, want) {
		t.Fatalf("ordinary poll body %s, want %s", got, want)
	}
}

// TestPollWithTypedWorkAsksForTheContractVersion checks that the typed option adds the contract version to the poll, refuses an
// answer that does not pass the validation (a typed command without the version), and delivers a valid typed answer.
func TestPollWithTypedWorkAsksForTheContractVersion(t *testing.T) {
	cmd, _ := typedAckCommand(t)

	srv, poll := rawPollCore(t, workbridgev1.CommandsResponse{Header: wire.V1(), Commands: []workbridgev1.Command{cmd}})
	bridge := newBridge(t, srv, fixedStates{})
	WithTypedWork()(bridge)
	cmds, err := bridge.PollCommands(context.Background(), 1)
	if err == nil || cmds != nil || !errors.Is(err, workleasev1.ErrInvalid) {
		t.Fatalf("invalid typed answer: %+v, %v; want it refused as invalid", cmds, err)
	}
	var body map[string]any
	if err := json.Unmarshal(poll.last(), &body); err != nil {
		t.Fatal(err)
	}
	if body["workContractVersion"] != float64(workbridgev1.WorkCommandVersion) {
		t.Fatalf("typed poll body %s carries no contract version", poll.last())
	}

	valid, _ := rawPollCore(t, workbridgev1.CommandsResponse{Header: wire.V1(), WorkContractVersion: workbridgev1.WorkCommandVersion, Commands: []workbridgev1.Command{cmd}})
	typed := newBridge(t, valid, fixedStates{})
	WithTypedWork()(typed)
	cmds, err = typed.PollCommands(context.Background(), 1)
	if err != nil || len(cmds) != 1 || cmds[0].WorkInput == nil {
		t.Fatalf("valid typed answer: %+v, %v; want the typed command delivered", cmds, err)
	}
}
