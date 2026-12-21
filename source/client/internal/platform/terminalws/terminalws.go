// Package terminalws holds the WebSocket helpers of the work session
// terminal data plane shared by the host link, the Orchestrator relay and
// the BFF edge: a signed dial, JSON frames, the attach handshake and a
// refusal. It carries no product rules and never logs frame contents.
package terminalws

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

// Dial opens a WebSocket to rawURL (http/https) after sign set the
// assertion headers on an equivalent GET request.
func Dial(ctx context.Context, rawURL string, sign func(*http.Request) error, readLimit int64) (*websocket.Conn, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, http.NoBody)
	if err != nil {
		return nil, err
	}
	if err := sign(req); err != nil {
		return nil, err
	}
	conn, resp, err := websocket.Dial(ctx, rawURL, &websocket.DialOptions{HTTPHeader: req.Header})
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		return nil, err
	}
	conn.SetReadLimit(readLimit)
	return conn, nil
}

// Conn is one JSON-framed terminal WebSocket.
type Conn struct{ c *websocket.Conn }

// Wrap frames an open WebSocket.
func Wrap(c *websocket.Conn) *Conn { return &Conn{c: c} }

// Read reads one frame.
func (c *Conn) Read(ctx context.Context) (ws1.Frame, error) {
	var f ws1.Frame
	err := wsjson.Read(ctx, c.c, &f)
	return f, err
}

// Write writes one frame.
func (c *Conn) Write(ctx context.Context, f ws1.Frame) error { return wsjson.Write(ctx, c.c, f) }

// Close ends the socket normally with reason.
func (c *Conn) Close(reason string) error { return c.c.Close(websocket.StatusNormalClosure, reason) }

// ErrInvalidAttach refuses a first frame that is not a well-formed attach.
var ErrInvalidAttach = errors.New("invalid attach frame")

// ReadAttach reads the first frame of an attach within ten seconds: an
// attach with a bounded ticket and an accepted terminal size.
func ReadAttach(ctx context.Context, conn *websocket.Conn) (ws1.Frame, error) {
	rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var f ws1.Frame
	if err := wsjson.Read(rctx, conn, &f); err != nil {
		return ws1.Frame{}, err
	}
	if f.Type != ws1.FrameAttach || f.Ticket == "" || len(f.Ticket) > 128 || !ws1.ValidSize(f.Cols, f.Rows) {
		return ws1.Frame{}, ErrInvalidAttach
	}
	return f, nil
}

// Refuse sends a closed frame with reason and closes as a policy violation.
func Refuse(ctx context.Context, conn *websocket.Conn, reason string) {
	wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_ = wsjson.Write(wctx, conn, ws1.Frame{Type: ws1.FrameClosed, Reason: reason})
	_ = conn.Close(websocket.StatusPolicyViolation, reason)
}
