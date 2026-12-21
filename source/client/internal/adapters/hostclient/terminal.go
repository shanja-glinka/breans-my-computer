package hostclient

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/terminalws"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/hostv1"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

// RequestSigner signs one outgoing request; both the shared host key and a
// personal machine key implement it.
type RequestSigner interface {
	Sign(req *http.Request, route string) error
}

// TerminalLink dials the host's single outbound terminal link to
// Orchestrator (work sessions, концепт 09 §4). The host needs no inbound
// port: browsers reach its terminals only through this link.
type TerminalLink struct {
	url    string
	signer RequestSigner
}

var _ ports.TerminalLink = (*TerminalLink)(nil)

// NewTerminalLink builds the dialer of hostID against the Orchestrator base URL.
func NewTerminalLink(baseURL, hostID string, signer RequestSigner) (*TerminalLink, error) {
	u, err := url.Parse(strings.TrimSuffix(baseURL, "/") + ws1.HostLinkPath(hostID))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || signer == nil {
		return nil, errors.New("invalid terminal link URL")
	}
	return &TerminalLink{url: u.String(), signer: signer}, nil
}

// Dial implements [ports.TerminalLink]; the upgrade carries a fresh host
// assertion (route class host, which a personal machine key also signs)
// bound to the link path.
func (l *TerminalLink) Dial(ctx context.Context) (ports.TerminalConn, error) {
	return DialTerminal(ctx, l.url, hostv1.RouteClass, l.signer, 2*ws1.MaxLinkFrameBytes)
}

// DialTerminal opens a terminal WebSocket to rawURL (http/https) signed for route.
func DialTerminal(ctx context.Context, rawURL, route string, signer RequestSigner, readLimit int64) (ports.TerminalConn, error) {
	conn, err := terminalws.Dial(ctx, rawURL, func(req *http.Request) error { return signer.Sign(req, route) }, readLimit)
	if err != nil {
		return nil, err
	}
	return terminalws.Wrap(conn), nil
}
