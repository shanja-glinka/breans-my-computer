package hostclient

import (
	"context"
	"encoding/json"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/hostv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/toolv1"
)

// LoopClient is the host's client of the assistant-loop host routes (IMPL-083); it shares the signed transport of its [Client].
type LoopClient struct{ c *Client }

var _ ports.LoopBarrierLink = LoopClient{}

// Loops returns the client of the assistant-loop host routes.
func (c *Client) Loops() LoopClient { return LoopClient{c: c} }

// Act implements [ports.LoopLink]: one tool call of an assistant session.
func (l LoopClient) Act(ctx context.Context, in loopv1.ActRequest) (loopv1.ActReceipt, error) {
	in.Header = wire.V1()
	var out loopv1.ActReceipt
	if err := l.c.http.Post(ctx, loopv1.HostActPath(l.c.hostID), hostv1.RouteClass, in, &out); err != nil {
		return loopv1.ActReceipt{}, translate(err)
	}
	if err := out.ValidateFor(in); err != nil {
		return loopv1.ActReceipt{}, err
	}
	return out, nil
}

// Write obtains a bounded protected-write window or records its completion.
func (l LoopClient) Write(ctx context.Context, in loopv1.WriteRequest) (loopv1.WriteResponse, error) {
	in.Header = wire.V1()
	var out loopv1.WriteResponse
	if err := l.c.http.Post(ctx, loopv1.HostWritePath(l.c.hostID), hostv1.RouteClass, in, &out); err != nil {
		return loopv1.WriteResponse{}, translate(err)
	}
	if err := out.ValidateFor(in); err != nil {
		return loopv1.WriteResponse{}, err
	}
	return out, nil
}

// Read asks Orchestrator for the text result of a protected turn's call.
func (l LoopClient) Read(ctx context.Context, in loopv1.ReadRequest) (toolv1.Response, error) {
	in.Header = wire.V1()
	var out toolv1.Response
	if err := l.c.http.Post(ctx, loopv1.HostReadPath(l.c.hostID), hostv1.RouteClass, in, &out); err != nil {
		return toolv1.Response{}, translate(err)
	}
	if err := loopv1.ValidateReadResponse(out); err != nil {
		return toolv1.Response{}, err
	}
	return out, nil
}

// ReportEffect sends the host's report of a Telegram write of a live turn to Orchestrator: the evidence of the grant's effect, as a receipt of
// the turn's first command under the fence of its grant. Orchestrator checks it against the host, the command and the grant, and relays it to
// Messenger. A report seen before changes nothing, so a repeat after a lost answer is safe.
func (l LoopClient) ReportEffect(ctx context.Context, commandID, traceparent string, evidence orchv1.ComputerEffectEvidence) error {
	if commandID == "" || evidence.Validate() != nil {
		return orch.ErrInvalid
	}
	raw, err := json.Marshal(evidence)
	if err != nil {
		return err
	}
	return l.c.Receipts(ctx, commandID, []orch.Receipt{{
		AttemptID: commandID, Kind: orch.ReceiptKind(hostv1.ReceiptComputerEffect), Seq: 1, Fence: loopv1.TelegramEffectFence, Body: raw, Trace: traceparent,
	}})
}
