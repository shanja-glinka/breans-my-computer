package machinehttp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

// MaxByteBody is the maximum buffered binary machine response.
const MaxByteBody int64 = 16 << 20

// PostBytes sends a signed JSON request to the configured peer and returns a
// complete bounded HTTP 200 byte response. Redirects are refused before another request
// can disclose the machine assertion or request body. Oversize and incomplete
// responses return no bytes and an unavailable error.
func (c *Client) PostBytes(ctx context.Context, path, route string, in any, maxBytes int64) (data []byte, contentType string, err error) {
	if maxBytes <= 0 || maxBytes > MaxByteBody {
		return nil, "", fmt.Errorf("invalid machine byte limit")
	}
	body, err := json.Marshal(in)
	if err != nil {
		return nil, "", fmt.Errorf("encode machine byte request: %w", err)
	}
	if len(body) > MaxBody {
		return nil, "", fmt.Errorf("machine byte request exceeds limit")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+path, bytes.NewReader(body))
	if err != nil {
		return nil, "", fmt.Errorf("build machine byte request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	injectTrace(req)
	if err := c.signer.Sign(req, route); err != nil {
		return nil, "", fmt.Errorf("sign machine byte request: %w", err)
	}
	client := *c.http
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", unavailable(err)
	}
	defer resp.Body.Close() //nolint:errcheck // read-only body
	if resp.StatusCode >= 300 && resp.StatusCode <= 399 {
		return nil, "", unavailable(fmt.Errorf("machine byte redirect refused"))
	}
	if resp.ContentLength > maxBytes {
		return nil, "", unavailable(fmt.Errorf("machine byte response exceeds limit"))
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, "", unavailable(err)
	}
	if int64(len(raw)) > maxBytes {
		return nil, "", unavailable(fmt.Errorf("machine byte response exceeds limit"))
	}
	if resp.StatusCode != http.StatusOK {
		var we wire.Error
		if json.Unmarshal(raw, &we) != nil || we.Code == "" {
			return nil, "", unavailable(fmt.Errorf("machine byte response status %d", resp.StatusCode))
		}
		if err := wire.CheckVersion(we.V); err != nil {
			return nil, "", err
		}
		return nil, "", &we
	}
	return raw, resp.Header.Get("Content-Type"), nil
}
