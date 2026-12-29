package workapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/localchatv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/localdiscussionv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
)

// ErrAnswerTooLarge reports an answer above [MaxResponseBytes].
var ErrAnswerTooLarge = errors.New("workapi: the answer is larger than the limit")

// errNotUnixDial reports a dialer that did not return a Unix socket connection.
var errNotUnixDial = errors.New("workapi: the dialed connection is not a unix socket")

// Client sends requests to the socket of a running work core. It holds no database and opens none;
// each call is one connection, bounded by the timeout.
type Client struct {
	path    string
	timeout time.Duration
}

// NewClient returns a client of the socket at path. timeout bounds each call and must be positive.
func NewClient(path string, timeout time.Duration) *Client {
	return &Client{path: path, timeout: timeout}
}

// Do encodes req, sends it and decodes the answer. The error is a transport failure or an answer that does not
// fit the protocol: a failed operation is in workv1.Response.Error and is not an error here. A zero req.V is set
// to [workv1.Version]. An answer must be a JSON object of protocol version [workv1.Version] and must carry the
// field its operation promises, such as the state of a load or the receipt of a command.
func (c *Client) Do(ctx context.Context, req workv1.Request) (workv1.Response, error) {
	if req.V == 0 {
		req.V = workv1.Version
	}
	body, err := json.Marshal(req)
	if err != nil {
		return workv1.Response{}, fmt.Errorf("encode request: %w", err)
	}
	raw, err := c.exchange(ctx, body)
	if err != nil {
		return workv1.Response{}, err
	}
	return decodeAnswer(req.Op, raw)
}

// errBadAnswer reports an answer that is not a JSON object of the protocol or that lacks the field its operation promises.
var errBadAnswer = errors.New("workapi: the work core sent an answer that does not fit the protocol")

// errUnsupportedAnswer reports an answer of another protocol version.
var errUnsupportedAnswer = errors.New("workapi: the work core answers with another protocol version")

// decodeAnswer decodes the answer to op and checks that it fits the protocol. A failed answer is returned as it
// is. A successful answer must carry the field of its operation: the state of a load, the text of a message or a
// result, and the receipt of a register or a command. A works answer has no field of its own, because an empty
// list is absent from the answer.
func decodeAnswer(op string, raw []byte) (workv1.Response, error) {
	if first := bytes.TrimLeft(raw, " \t\r\n"); len(first) == 0 || first[0] != '{' {
		return workv1.Response{}, errBadAnswer
	}
	var resp workv1.Response
	if err := json.Unmarshal(raw, &resp); err != nil {
		return workv1.Response{}, fmt.Errorf("%w: %w", errBadAnswer, err)
	}
	if resp.V != workv1.Version {
		return workv1.Response{}, errUnsupportedAnswer
	}
	if resp.Error != nil {
		return resp, nil
	}
	if !carries(op, resp) {
		return workv1.Response{}, errBadAnswer
	}
	return resp, nil
}

// carries reports whether a successful answer holds the field that op promises.
func carries(op string, resp workv1.Response) bool {
	switch op {
	case OpFileTranscript:
		return resp.Transcript != nil
	case localdiscussionv1.Op:
		return resp.LocalDiscussion != nil
	case localchatv1.OpCreate:
		return resp.LocalChat != nil && resp.LocalChat.Created != nil
	case localchatv1.OpPost:
		return resp.LocalChat != nil && resp.LocalChat.Posted != nil
	case localchatv1.OpHistory:
		return resp.LocalChat != nil && resp.LocalChat.History != nil
	case localchatv1.OpReady:
		return resp.LocalChat != nil && resp.LocalChat.Ready != nil
	case localchatv1.OpClaim:
		return resp.LocalChat != nil && resp.LocalChat.Claim != nil
	case localchatv1.OpComplete:
		return resp.LocalChat != nil && resp.LocalChat.Completed != nil
	case localchatv1.OpPlan:
		return resp.LocalChat != nil && resp.LocalChat.Plans != nil
	case localchatv1.OpGrant, localchatv1.OpRevoke, localchatv1.OpPlanEvent:
		return resp.LocalChat != nil && resp.LocalChat.Recorded
	case workv1.OpLoad:
		return resp.State != nil
	case workv1.OpMessages:
		return resp.Messages != nil
	case workv1.OpMessage:
		return resp.Message != nil
	case workv1.OpItem:
		return resp.Item != nil
	case workv1.OpQuestion:
		return resp.Question != nil
	case workv1.OpResult:
		return resp.Result != nil
	case workv1.OpHistory:
		return resp.History != nil
	case workv1.OpTimerSchedule, workv1.OpTimerInspect, workv1.OpTimerCancel:
		return resp.Timer != nil
	case workv1.OpTimerList:
		return resp.Timers != nil
	case workv1.OpAgentInbox:
		return resp.AgentInbox != nil
	case workv1.OpAgentCoordination:
		return resp.AgentCoordination != nil
	case workv1.OpAgentCreateLocal, workv1.OpAgentCreateWork, workv1.OpAgentInvite:
		return resp.AgentCreation != nil
	case workv1.OpAgentOwnProfile:
		return resp.AgentOwnProfile != nil
	case workv1.OpAgentPlan:
		return resp.LocalPlans != nil
	case workv1.OpAgentReady:
		return resp.AgentReady != nil
	case workv1.OpLocalPlanEvent, workv1.OpAgentPostGrant, workv1.OpAgentPostRevoke, workv1.OpWorks, OpPing, OpPendingFiles, OpPendingOutFiles, OpKnownFiles:
		return true
	}
	return resp.Receipt != nil
}

// exchange sends one request document and returns the answer document as the server wrote it. It is
// the transport under [Client.Do], and [Client.Do] checks the answer before any caller reads it.
func (c *Client) exchange(ctx context.Context, body []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", c.path)
	if err != nil {
		return nil, fmt.Errorf("connect to work core: %w", err)
	}
	defer func() { _ = conn.Close() }()
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return nil, errNotUnixDial
	}
	if deadline, ok := ctx.Deadline(); ok {
		if err := uc.SetDeadline(deadline); err != nil {
			return nil, fmt.Errorf("set deadline: %w", err)
		}
	}
	// A canceled ctx ends a blocked write or read at once; the deadline alone would wait for the timeout.
	stop := context.AfterFunc(ctx, func() { _ = uc.SetDeadline(time.Unix(1, 0)) })
	defer stop()
	if _, err := uc.Write(body); err != nil {
		return nil, fmt.Errorf("send request: %w", err)
	}
	// The end of the request is the close of its write side; the server reads to that end.
	if err := uc.CloseWrite(); err != nil {
		return nil, fmt.Errorf("end request: %w", err)
	}
	answer, err := io.ReadAll(io.LimitReader(uc, MaxResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read answer: %w", err)
	}
	if len(answer) > MaxResponseBytes {
		return nil, ErrAnswerTooLarge
	}
	return answer, nil
}

// RemoteError is a refusal of the work core to a call whose answer is not a workv1.Response: its code and its fixed
// sentence.
type RemoteError struct {
	Code    string
	Message string
}

// Error describes the refusal by its code and sentence.
func (e *RemoteError) Error() string { return "work core refused: " + e.Code + ": " + e.Message }

// Workspace asks the work core which folder belongs to a work (workv1.OpWorkspace). The host worker of this computer
// calls it at the start of a turn with the container id Core gave the work, which the work core stored when Core
// confirmed the registration. The answer holds the real path, freshly checked, and the mode; a refusal is a
// *RemoteError whose message names a reason word and no path.
func (c *Client) Workspace(ctx context.Context, containerID string) (workv1.WorkspaceAnswer, error) {
	return c.workspace(ctx, workspacePayload{ContainerID: containerID})
}

// ProjectWorkspace resolves the box of a live attempt. The caller must first open its participant binding and use a
// client deadline that admits Git operations. No filesystem path crosses the machine boundary.
func (c *Client) ProjectWorkspace(ctx context.Context, containerID string, binding workskillv1.Binding, mode string) (workv1.WorkspaceAnswer, error) {
	return c.workspace(ctx, workspacePayload{ContainerID: containerID, Project: &binding, Mode: mode})
}

func (c *Client) workspace(ctx context.Context, request workspacePayload) (workv1.WorkspaceAnswer, error) {
	payload, err := json.Marshal(request)
	if err != nil {
		return workv1.WorkspaceAnswer{}, fmt.Errorf("encode request: %w", err)
	}
	body, err := json.Marshal(workv1.Request{V: workv1.Version, Op: workv1.OpWorkspace, Payload: payload})
	if err != nil {
		return workv1.WorkspaceAnswer{}, fmt.Errorf("encode request: %w", err)
	}
	raw, err := c.exchange(ctx, body)
	if err != nil {
		return workv1.WorkspaceAnswer{}, err
	}
	var reply workspaceReply
	if err := json.Unmarshal(raw, &reply); err != nil {
		return workv1.WorkspaceAnswer{}, fmt.Errorf("%w: %w", errBadAnswer, err)
	}
	if reply.V != workv1.Version {
		return workv1.WorkspaceAnswer{}, errUnsupportedAnswer
	}
	if reply.Error != nil {
		return workv1.WorkspaceAnswer{}, &RemoteError{Code: reply.Error.Code, Message: reply.Error.Message}
	}
	if reply.Workspace == nil {
		return workv1.WorkspaceAnswer{}, errBadAnswer
	}
	return *reply.Workspace, nil
}

// Ping asks the work core whether it serves requests (OpPing). It returns nil only for a well-formed answer of the protocol
// without a refusal; a connection that is refused, an answer that does not come within the client's timeout (or before ctx
// ends), a malformed answer and a refusal are errors. The connection is closed on every path.
func (c *Client) Ping(ctx context.Context) error {
	resp, err := c.Do(ctx, workv1.Request{Op: OpPing})
	if err != nil {
		return err
	}
	if resp.Error != nil {
		return &RemoteError{Code: resp.Error.Code, Message: resp.Error.Message}
	}
	return nil
}
