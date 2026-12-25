// Package inmemoryhttp runs task-owned httptest servers over net.Pipe without opening a network port.
package inmemoryhttp

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// New starts a real HTTP server and client connected by in-memory pipes and registers their cleanup with t.
// It exercises HTTP requests and responses in sandboxes that prohibit even loopback socket listeners.
func New(t *testing.T, handler http.Handler) *httptest.Server {
	t.Helper()
	l := &listener{connections: make(chan net.Conn), done: make(chan struct{})}
	s := &httptest.Server{Listener: l, Config: &http.Server{Handler: handler, ReadHeaderTimeout: time.Second}}
	s.Start()
	s.Client().Transport = &http.Transport{DialContext: l.dial, DisableKeepAlives: true}
	t.Cleanup(s.Close)
	return s
}

type listener struct {
	connections chan net.Conn
	done        chan struct{}
	once        sync.Once
}

func (l *listener) Accept() (net.Conn, error) {
	select {
	case c := <-l.connections:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *listener) Close() error { l.once.Do(func() { close(l.done) }); return nil }

func (*listener) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1} }

func (l *listener) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	client, server := net.Pipe()
	select {
	case l.connections <- server:
		return client, nil
	case <-ctx.Done():
		_ = client.Close()
		_ = server.Close()
		return nil, ctx.Err()
	case <-l.done:
		_ = client.Close()
		_ = server.Close()
		return nil, net.ErrClosed
	}
}
