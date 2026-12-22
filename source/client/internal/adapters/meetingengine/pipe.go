package meetingengine

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"
)

// The DevTools pipe protocol: a browser started with --remote-debugging-pipe reads commands from its descriptor 3 and writes
// replies and events to its descriptor 4, each a JSON message ended by a zero byte. No port is opened.

// maxMessageBytes bounds one message of the browser (a screenshot is the largest).
const maxMessageBytes = 32 << 20

// writeLimit bounds one write to a browser that has stopped reading.
const writeLimit = 5 * time.Second

type pipeConn struct {
	r     *bufio.Reader
	mu    sync.Mutex
	w     io.Writer
	ends  []any
	limit time.Duration
}

func newPipeConn(r io.Reader, w io.Writer) *pipeConn {
	return &pipeConn{r: bufio.NewReaderSize(r, 1<<16), w: w, ends: []any{w, r}, limit: writeLimit}
}

// shut closes both ends: after a failed write the stream is torn, and the end of reading ends the browser.
func (p *pipeConn) shut() {
	for _, end := range p.ends {
		if c, ok := end.(io.Closer); ok {
			_ = c.Close()
		}
	}
}

func (p *pipeConn) read() ([]byte, error) {
	var msg []byte
	for {
		part, err := p.r.ReadSlice(0)
		if len(msg)+len(part) > maxMessageBytes {
			return nil, fmt.Errorf("meetingengine: a browser message is larger than %d bytes", maxMessageBytes)
		}
		msg = append(msg, part...)
		switch {
		case err == nil:
			return msg[:len(msg)-1], nil
		case errors.Is(err, bufio.ErrBufferFull):
		default:
			return nil, err
		}
	}
}

func (p *pipeConn) write(msg []byte) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if d, ok := p.w.(interface{ SetWriteDeadline(time.Time) error }); ok {
		_ = d.SetWriteDeadline(time.Now().Add(p.limit))
	}
	_, err := p.w.Write(append(msg, 0))
	return err
}

// errBrowserGone reports that the browser closed the pipe.
var errBrowserGone = errors.New("meetingengine: the browser is gone")

type cdpEvent struct {
	Session string
	Method  string
	Params  json.RawMessage
}

type cdpReply struct {
	result json.RawMessage
	err    error
}

// cdp is a minimal DevTools client with flat sessions. Events reach handle on one goroutine in order; a handler that calls
// back into the browser does so on its own goroutine.
type cdp struct {
	conn   *pipeConn
	events chan cdpEvent
	// done is closed when reading ends, dispatched when the last event has been handled.
	done       chan struct{}
	dispatched chan struct{}
	mu         sync.Mutex
	next       int64
	pending    map[int64]chan cdpReply
	closed     bool
}

func newCDP(conn *pipeConn, handle func(cdpEvent)) *cdp {
	c := &cdp{
		conn: conn, events: make(chan cdpEvent, 1024), done: make(chan struct{}), dispatched: make(chan struct{}),
		pending: map[int64]chan cdpReply{},
	}
	go func() {
		defer close(c.dispatched)
		for e := range c.events {
			handle(e)
		}
	}()
	go c.readLoop()
	return c
}

func (c *cdp) readLoop() {
	defer func() {
		c.mu.Lock()
		c.closed = true
		for id, ch := range c.pending {
			ch <- cdpReply{err: errBrowserGone}
			delete(c.pending, id)
		}
		c.mu.Unlock()
		close(c.events)
		close(c.done)
	}()
	for {
		raw, err := c.conn.read()
		if err != nil {
			return
		}
		var m struct {
			ID      int64           `json:"id"`
			Session string          `json:"sessionId"`
			Method  string          `json:"method"`
			Params  json.RawMessage `json:"params"`
			Result  json.RawMessage `json:"result"`
			Error   *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(raw, &m); err != nil {
			continue
		}
		if m.Method != "" {
			c.events <- cdpEvent{Session: m.Session, Method: m.Method, Params: m.Params}
			continue
		}
		c.mu.Lock()
		ch := c.pending[m.ID]
		delete(c.pending, m.ID)
		c.mu.Unlock()
		if ch == nil {
			continue
		}
		reply := cdpReply{result: m.Result}
		if m.Error != nil {
			reply.err = errors.New("meetingengine: browser: " + m.Error.Message)
		}
		ch <- reply
	}
}

// call runs one method in a session ("" is the browser) and unmarshals the result into out when it is not nil.
func (c *cdp) call(ctx context.Context, session, method string, params, out any) error {
	if params == nil {
		params = struct{}{}
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return errBrowserGone
	}
	c.next++
	id := c.next
	ch := make(chan cdpReply, 1)
	c.pending[id] = ch
	c.mu.Unlock()
	forget := func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}
	msg, err := json.Marshal(struct {
		ID      int64  `json:"id"`
		Session string `json:"sessionId,omitempty"`
		Method  string `json:"method"`
		Params  any    `json:"params"`
	}{id, session, method, params})
	if err == nil {
		if err = c.conn.write(msg); err != nil {
			c.conn.shut()
		}
	}
	if err != nil {
		forget()
		return fmt.Errorf("meetingengine: %s: %w", method, err)
	}
	select {
	case <-ctx.Done():
		forget()
		return ctx.Err()
	case r := <-ch:
		if r.err != nil {
			return fmt.Errorf("%s: %w", method, r.err)
		}
		if out == nil {
			return nil
		}
		return json.Unmarshal(r.result, out)
	}
}
