package projectkit

import (
	"context"
	"net"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/tlshello"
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
	helloWait      = 10 * time.Second
	maxHello       = 64 << 10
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
	if named, wrong := tlshello.Forward(g.ctx, w, up, server); wrong {
		g.refuse(named + " (под именем " + server + ")")
	}
}

// fontsEnv leads the programs of a command to the gate at address; what they ask this computer for goes past it.
func fontsEnv(address string) []string {
	const local = "localhost,127.0.0.1,::1"
	return []string{"HTTPS_PROXY=http://" + address, "https_proxy=http://" + address, "NO_PROXY=" + local, "no_proxy=" + local}
}
