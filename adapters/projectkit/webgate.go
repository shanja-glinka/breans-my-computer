package projectkit

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"
)

// The gate of the fonts is the one way of a run out of this computer (D-242): the build of an ordinary site of Next.js takes the fonts of
// Google from two addresses, and nothing else is open. The gate lives in the process of the job. Behind one address Google serves many
// sites, so the first words of a connection must name the same server as the request to the gate, or the connection ends.
//
// What stays open, by decision: what a run writes into a request to these two servers is seen by Google, and inside the encrypted
// connection the gate does not see whether another site of Google is named.

// onlyFonts is what a run is told about any other address.
const onlyFonts = "при запуске наружу открыты только шрифты Google"

const (
	helloWait = 10 * time.Second
	maxHello  = 64 << 10
	// encryptedHello is the number of the extension of TLS that hides the true name of the server (RFC 9849).
	encryptedHello = 0xfe0d
	maxClosedShown = 5
)

// fontServer returns the server of a request to the gate, when it is one of the fonts.
func fontServer(target string) (string, bool) {
	host, port, err := net.SplitHostPort(target)
	return host, err == nil && port == "443" && (host == "fonts.googleapis.com" || host == "fonts.gstatic.com")
}

// fontGate is a running gate; it keeps what it refused, for the log of the job.
type fontGate struct {
	dial   func(ctx context.Context, network, address string) (net.Conn, error)
	server *http.Server
	ctx    context.Context //nolint:containedctx // ends the connections, which outlive their requests
	stop   context.CancelFunc

	mu      sync.Mutex
	refused []string
}

// openFonts serves the gate on l until close.
func (k *Kit) openFonts(l net.Listener) *fontGate {
	g := &fontGate{dial: k.Dial}
	g.ctx, g.stop = context.WithCancel(context.Background())
	g.server = &http.Server{ReadHeaderTimeout: helloWait, MaxHeaderBytes: maxHello, Handler: http.HandlerFunc(g.serve)}
	go func() { _ = g.server.Serve(l) }()
	return g
}

func (g *fontGate) close() {
	g.stop()
	_ = g.server.Close()
}

// closed lists the addresses that were asked for and refused.
func (g *fontGate) closed() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.refused)
}

func (g *fontGate) refuse(target string) {
	target = strconv.QuoteToGraphic(target[:min(len(target), 200)])
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.refused) < maxClosedShown && !slices.Contains(g.refused, target) {
		g.refused = append(g.refused, target)
	}
}

func (g *fontGate) serve(w http.ResponseWriter, r *http.Request) {
	server, ok := fontServer(r.Host)
	if r.Method != http.MethodConnect || !ok {
		g.refuse(r.Host)
		http.Error(w, onlyFonts, http.StatusForbidden)
		return
	}
	up, err := g.dial(r.Context(), "tcp", r.Host)
	if err != nil {
		http.Error(w, "шрифты Google не отвечают", http.StatusBadGateway)
		return
	}
	defer func() { _ = up.Close() }()
	down, buffered, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}
	defer func() { _ = down.Close() }()
	defer context.AfterFunc(g.ctx, func() { _ = up.Close(); _ = down.Close() })()
	if _, err := io.WriteString(down, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return
	}
	_ = down.SetReadDeadline(time.Now().Add(helloWait))
	named, hello := helloOf(buffered)
	if named != server {
		g.refuse(named + " (под именем " + server + ")")
		return
	}
	_ = down.SetReadDeadline(time.Time{})
	if _, err := up.Write(hello); err != nil {
		return
	}
	join(up, &buffer{Conn: down, from: buffered})
}

// helloOf reads the first message of a TLS connection and returns the server it names with every byte that was read; the name is "" for
// anything else, and for a message that hides its true name.
func helloOf(from io.Reader) (server string, read []byte) {
	var kept bytes.Buffer
	seen := errors.New("seen")
	config := &tls.Config{MinVersion: tls.VersionTLS12, GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
		if !slices.Contains(hello.Extensions, encryptedHello) {
			server = hello.ServerName
		}
		return nil, seen // the gate only listens: the connection is of the two ends
	}}
	_ = tls.Server(&buffer{from: io.TeeReader(io.LimitReader(from, maxHello), &kept)}, config).HandshakeContext(context.Background())
	return server, kept.Bytes()
}

// buffer is a connection whose reads come from another reader. Without a connection it swallows what is written to it.
type buffer struct {
	net.Conn
	from io.Reader
}

func (b *buffer) Read(p []byte) (int, error) { return b.from.Read(p) }

func (b *buffer) Write(p []byte) (int, error) {
	if b.Conn == nil {
		return len(p), nil
	}
	return b.Conn.Write(p)
}

func (b *buffer) Close() error {
	if b.Conn == nil {
		return nil
	}
	return b.Conn.Close()
}

// CloseWrite tells the other end that nothing more comes.
func (b *buffer) CloseWrite() error {
	if c, ok := b.Conn.(interface{ CloseWrite() error }); ok {
		return c.CloseWrite()
	}
	return nil
}

// fontsEnv leads the programs of a command to the gate at address; what they ask this computer for goes past it.
func fontsEnv(address string) []string {
	const local = "localhost,127.0.0.1,::1"
	return []string{"HTTPS_PROXY=http://" + address, "https_proxy=http://" + address, "NO_PROXY=" + local, "no_proxy=" + local}
}
