package hostclient

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/attachment"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// fetchKeyHeader is Core's attachment fetch header (httpapi).
const fetchKeyHeader = "X-Attachment-Fetch-Key"

// Fetcher implements [ports.AttachmentFetcher] against Core's private
// attachment route with ATTACHMENT_FETCH_KEY; the signed URL itself bounds
// the run, media and expiry. It is safe for concurrent use.
type Fetcher struct {
	key  string
	http *http.Client
}

var _ ports.AttachmentFetcher = (*Fetcher)(nil)

// NewFetcher builds the fetcher; an empty key makes every fetch fail, which
// the host reports as unreadable content, never as a failed turn.
func NewFetcher(key string, timeout time.Duration) *Fetcher {
	return &Fetcher{key: key, http: &http.Client{Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

// Fetch implements [ports.AttachmentFetcher].
func (f *Fetcher) Fetch(ctx context.Context, url string, limit int64) ([]byte, error) {
	if f.key == "" {
		return nil, fmt.Errorf("attachment fetch key not configured")
	}
	url, err := attachment.SignFetchLocator(url, f.key)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return nil, err
	}
	req.Header.Set(fetchKeyHeader, f.key)
	resp, err := f.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close() //nolint:errcheck // read-only body
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("сервер ответил %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, fmt.Errorf("содержимое больше %d байт", limit)
	}
	return body, nil
}
