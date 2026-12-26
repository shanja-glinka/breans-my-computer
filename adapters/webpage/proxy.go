package webpage

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/netguard"
)

// proxy is the only way of a look to the network: the browser resolves no names and opens no connections of its own, so every
// request of the page (its frames, scripts, redirects and sockets among them) is dialled here, where the address actually
// connected to is checked (package netguard). A name that changes its answer changes nothing: the check is of the connection.
type proxy struct {
	listener  net.Listener
	server    *http.Server
	dialer    *net.Dialer
	localPort uint16 // the one loopback port that is open; 0 is none

	mu     sync.Mutex
	failed map[string]error // why the last connection to a host failed
	stop   context.CancelFunc
	ctx    context.Context //nolint:containedctx // ends the tunnels, which outlive their requests
}

func startProxy(localPort uint16) (*proxy, error) {
	l, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	return serveProxy(l, localPort), nil
}

// ServePublic serves the same proxy on l until stop is called: whoever reaches l reaches the public addresses and nothing of this
// computer or its networks. It is the way of the installation of a project out of its own network (D-242).
func ServePublic(l net.Listener) (stop func()) { return serveProxy(l, 0).close }

// DialPublic opens one connection by the rule of the same proxy: to a public address that is not one of this computer. The gate of the
// fonts of a project's run dials with it (D-242).
func DialPublic(ctx context.Context, network, address string) (net.Conn, error) {
	return (&proxy{}).dialing().DialContext(ctx, network, address)
}

func (p *proxy) dialing() *net.Dialer {
	return &net.Dialer{Timeout: 15 * time.Second, Control: p.control}
}

func serveProxy(l net.Listener, localPort uint16) *proxy {
	p := &proxy{listener: l, localPort: localPort, failed: map[string]error{}}
	p.ctx, p.stop = context.WithCancel(context.Background())
	p.dialer = p.dialing()
	plain := &httputil.ReverseProxy{
		Rewrite: func(*httputil.ProxyRequest) {}, // the request already names its target
		Transport: &http.Transport{
			DialContext: p.dial, ResponseHeaderTimeout: time.Minute, DisableCompression: true,
		},
		FlushInterval: -1,
		// The connection is dropped without an answer: a page of the proxy must not pass for a page of the site.
		ErrorHandler: func(http.ResponseWriter, *http.Request, error) { panic(http.ErrAbortHandler) },
	}
	p.server = &http.Server{
		ReadHeaderTimeout: 10 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodConnect:
				p.tunnel(w, r)
			case r.URL.Scheme == "http" && r.URL.Host != "":
				plain.ServeHTTP(w, r)
			default:
				http.Error(w, "this is the proxy of one page look", http.StatusBadRequest)
			}
		}),
	}
	go func() { _ = p.server.Serve(l) }()
	return p
}

func publicAddress(ip netip.Addr) bool {
	return netguard.Allowed(ip) && !ofThisComputer(ip)
}

func (p *proxy) control(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err == nil && (publicAddress(ap.Addr()) || p.localPort != 0 && ap.Port() == p.localPort && ap.Addr().Unmap().IsLoopback()) {
		return nil
	}
	return netguard.ErrRefused
}

// ofThisComputer reports an address of an interface of this computer: with a public one its own services would pass for a site.
func ofThisComputer(ip netip.Addr) bool {
	all, err := net.InterfaceAddrs()
	return err != nil || slices.ContainsFunc(all, func(a net.Addr) bool {
		own, err := netip.ParsePrefix(a.String())
		return err == nil && own.Addr().WithZone("").Unmap() == ip.Unmap()
	})
}

func (p *proxy) dial(ctx context.Context, network, address string) (net.Conn, error) {
	conn, err := p.dialer.DialContext(ctx, network, address)
	if host, _, splitErr := net.SplitHostPort(address); splitErr == nil && err != nil {
		p.mu.Lock()
		p.failed[host] = err
		p.mu.Unlock()
	}
	return conn, err
}

// failure is why the last connection to host failed, or nil.
func (p *proxy) failure(host string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.failed[host]
}

func (p *proxy) tunnel(w http.ResponseWriter, r *http.Request) {
	up, err := p.dial(r.Context(), "tcp", r.Host)
	if err != nil {
		http.Error(w, "no connection", http.StatusBadGateway)
		return
	}
	defer func() { _ = up.Close() }()
	down, buffered, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}
	defer func() { _ = down.Close() }()
	defer context.AfterFunc(p.ctx, func() { _ = up.Close(); _ = down.Close() })()
	if _, err := io.WriteString(down, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(up, buffered)
		if c, ok := up.(*net.TCPConn); ok {
			_ = c.CloseWrite()
		}
	}()
	_, _ = io.Copy(down, up)
	_ = down.Close()
	<-done
}

func (p *proxy) close() {
	p.stop()
	_ = p.server.Close()
}

// args are the switches that leave the browser no other way than the proxy: no direct loopback, no UDP of WebRTC or QUIC, no
// name looked up by the browser itself.
func (p *proxy) args() []string {
	return []string{
		"--proxy-server=http://" + p.listener.Addr().String(),
		"--proxy-bypass-list=<-loopback>",
		"--host-resolver-rules=MAP * ~NOTFOUND , EXCLUDE 127.0.0.1",
		"--dns-prefetch-disable",
		"--disable-quic",
		"--force-webrtc-ip-handling-policy=disable_non_proxied_udp",
		"--webrtc-ip-handling-policy=disable_non_proxied_udp",
	}
}
