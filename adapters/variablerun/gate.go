package variablerun

import (
	"context"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/netguard"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/tlshello"
)

func startGate(ctx context.Context, l net.Listener, g *gate) func() {
	ctx, cancel := context.WithCancel(ctx)
	// Request lines and TLS errors may themselves contain a variable.
	srv := &http.Server{
		Handler: g, ReadHeaderTimeout: 10 * time.Second, MaxHeaderBytes: 64 << 10,
		BaseContext: func(net.Listener) context.Context { return ctx },
		ErrorLog:    log.New(io.Discard, "", 0),
	}
	// The parent may still be waiting for the sandbox to exit at grant expiry.
	// Close the listener now. Hijacked tunnels track the same context in Forward.
	stop := context.AfterFunc(ctx, func() { _ = srv.Close(); _ = l.Close() })
	go func() { _ = srv.Serve(l) }()
	return func() { stop(); cancel(); _ = srv.Close(); _ = l.Close() }
}

type dialer func(ctx context.Context, address string) (net.Conn, error)

// gate lets a command reach the allowed names only and remembers what it refused.
type gate struct {
	allowed []string
	dial    dialer

	mu      sync.Mutex
	refused []string // names outside the list
	silent  []string // allowed names that did not answer
}

const maxRefusals = 5

// keep adds a name for the answer to the agent. Anything that is not a plain
// host name is left out.
func (g *gate) keep(to *[]string, host string) {
	// Keep the port until filtering. It can be part of a protected value.
	if len(host) > 259 || strings.Trim(host, hostLetters) != "" {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if host != "" && len(*to) < maxRefusals && !slices.Contains(*to, host) {
		*to = append(*to, host)
	}
}

const hostLetters = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789.-_:"

func (g *gate) kept() (refused, silent []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.refused), slices.Clone(g.silent)
}

func dialPublic(ctx context.Context, address string) (net.Conn, error) {
	d := net.Dialer{Timeout: 10 * time.Second, Control: publicOnly}
	return d.DialContext(ctx, "tcp", address)
}

// Anchor DNS lookups at the root, retaining the exact owner-approved name for TLS.
func (g *gate) destination(r *http.Request) (server, address string) {
	host, port, err := net.SplitHostPort(r.Host)
	if err != nil || port != "443" || r.Method != http.MethodConnect || r.Host != host+":443" || !slices.Contains(g.allowed, host) {
		return "", ""
	}
	return host, net.JoinHostPort(host+".", port)
}

func (g *gate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	host, addr := g.destination(r)
	if host == "" || r.Context().Err() != nil {
		if name, _, _ := strings.Cut(r.Host, ":"); !slices.Contains(g.allowed, name) {
			g.keep(&g.refused, r.Host)
		}
		// Only the client of plain HTTP shows this text. It never repeats the request.
		http.Error(w, "Refused by the computer: this command may only use HTTPS on port 443 of its allowed addresses.", http.StatusForbidden)
		return
	}
	up, err := g.dial(r.Context(), addr)
	if err != nil {
		g.keep(&g.silent, host)
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	defer func() { _ = up.Close() }()
	if named, mismatch := tlshello.Forward(r.Context(), w, up, host); mismatch {
		g.keep(&g.refused, named)
	}
}

// publicOnly checks the actual destination after DNS resolution, including
// public addresses belonging to a local interface.
func publicOnly(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil || !netguard.Allowed(ap.Addr()) {
		return netguard.ErrRefused
	}
	local, err := net.InterfaceAddrs()
	if err != nil {
		return netguard.ErrRefused
	}
	for _, a := range local {
		if own, err := netip.ParsePrefix(a.String()); err == nil && own.Addr().Unmap() == ap.Addr().Unmap() {
			return netguard.ErrRefused
		}
	}
	return nil
}
