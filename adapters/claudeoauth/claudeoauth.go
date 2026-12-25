package claudeoauth

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"time"
)

// TokenURL is the provider's OAuth token endpoint, as in Claude Code 2.1.293 (checked
// there; not re-checked on 2.1.325 or 2.1.326); it must be checked again at every version
// change.
const TokenURL = "https://platform.claude.com/v1/oauth/token" //nolint:gosec // a public endpoint, not a credential

// requestTimeout bounds one request to the token endpoint.
const requestTimeout = 30 * time.Second

// maxAnswer bounds the answer body read.
const maxAnswer = 64 << 10

// Client posts refresh requests. The zero value uses [TokenURL] and a client with the timeout;
// tests set URL and HTTP to a local server.
type Client struct {
	// URL is the token endpoint; empty means [TokenURL].
	URL string
	// HTTP sends the request; nil means a client with a 30 second timeout.
	HTTP *http.Client
}

// PostToken implements hostworker.ClaudeTokenPoster.
func (c Client) PostToken(ctx context.Context, body []byte) (status int, response []byte, err error) {
	url := c.URL
	if url == "" {
		url = TokenURL
	}
	hc := &http.Client{Timeout: requestTimeout}
	if c.HTTP != nil {
		copied := *c.HTTP
		hc = &copied
	}
	// 307 and 308 would re-send the POST body, the refresh token in it, to the Location: none is followed.
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := hc.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxAnswer))
	return res.StatusCode, raw, err
}
