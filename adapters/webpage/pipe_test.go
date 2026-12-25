package webpage

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

func TestPipeProtocol(t *testing.T) {
	fromEngine, toBrowser := io.Pipe()
	fromBrowser, toEngine := io.Pipe()
	events := make(chan Event, 4)
	c := newCDP(newPipeConn(fromBrowser, toBrowser), func(e Event) { events <- e })
	big := strings.Repeat("x", 3<<16)
	go func() {
		r := bufio.NewReader(fromEngine)
		var ids []int64
		for range 2 {
			raw, err := r.ReadBytes(0)
			if err != nil {
				return
			}
			var m struct {
				ID      int64
				Session string `json:"sessionId"`
				Method  string
			}
			_ = json.Unmarshal(raw[:len(raw)-1], &m)
			ids = append(ids, m.ID)
		}
		send := func(v any) {
			b, _ := json.Marshal(v)
			_, _ = toEngine.Write(append(b, 0))
		}
		send(map[string]any{"method": "Page.loaded", "sessionId": "s1", "params": map[string]any{"a": 1}})
		// Replies come out of order, one larger than the read buffer.
		send(map[string]any{"id": ids[1], "result": map[string]any{"v": big}})
		send(map[string]any{"id": ids[0], "error": map[string]any{"message": "no such node"}})
		_, _ = r.ReadBytes(0)
		_ = toEngine.Close()
	}()
	ctx, done := context.WithTimeout(context.Background(), 10*time.Second)
	defer done()
	type answer struct {
		v   string
		err error
	}
	results := make(chan answer, 2)
	for range 2 {
		go func() {
			var out struct{ V string }
			err := c.call(ctx, "s1", "Runtime.evaluate", nil, &out)
			results <- answer{out.V, err}
		}()
	}
	var good, failed int
	for range 2 {
		a := <-results
		switch {
		case a.err != nil && strings.Contains(a.err.Error(), "no such node"):
			failed++
		case a.err == nil && a.v == big:
			good++
		default:
			t.Errorf("answer %d bytes, %v", len(a.v), a.err)
		}
	}
	if good != 1 || failed != 1 {
		t.Fatalf("good %d failed %d", good, failed)
	}
	if e := <-events; e.Method != "Page.loaded" || e.Session != "s1" {
		t.Fatalf("event %+v", e)
	}
	// The browser goes away while a call waits.
	if err := c.call(ctx, "", "Browser.close", nil, nil); !errors.Is(err, ErrGone) {
		t.Fatalf("call on a closed pipe: %v", err)
	}
	<-c.done
	if err := c.call(ctx, "", "Browser.close", nil, nil); !errors.Is(err, ErrGone) {
		t.Fatalf("call after the pipe closed: %v", err)
	}
}

func TestPipeRefusesAHugeMessage(t *testing.T) {
	p := newPipeConn(io.LimitReader(endless{}, maxMessageBytes+1<<20), io.Discard)
	if _, err := p.read(); err == nil || !strings.Contains(err.Error(), "larger") {
		t.Fatalf("read: %v", err)
	}
}

type endless struct{}

func (endless) Read(b []byte) (int, error) {
	for i := range b {
		b[i] = 'a'
	}
	return len(b), nil
}
