package hostclient

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/hostv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/personalv1"
)

// PersonalRequestSigner authenticates a request with only this machine's private key.
type PersonalRequestSigner interface {
	Sign(*http.Request, string) error
}

// PersonalFetcher reads assignment-scoped bytes through the configured Orchestrator.
// It receives neither Core's pair key nor the shared operator attachment fetch secret.
type PersonalFetcher struct {
	base   string
	http   *http.Client
	signer PersonalRequestSigner
}

var _ ports.AttachmentFetcher = (*PersonalFetcher)(nil)

// NewPersonalFetcher reuses the machine's existing outbound channel; redirects are refused.
func NewPersonalFetcher(baseURL string, timeout time.Duration, signer PersonalRequestSigner) *PersonalFetcher {
	return &PersonalFetcher{base: strings.TrimSuffix(baseURL, "/"), http: &http.Client{Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, signer: signer}
}

// Fetch accepts only a personal assignment locator and bounds the binary response to limit.
// Arbitrary HTTP destinations, forged attempt/media pairs and stale fences never grant a read.
func (f *PersonalFetcher) Fetch(ctx context.Context, locator string, limit int64) ([]byte, error) {
	u, err := url.Parse(locator)
	if err != nil || u.Scheme != "personal-worker" || u.Host != "attachment" || u.User != nil || u.Fragment != "" || limit < 1 || limit > 16<<20 || f.signer == nil {
		return nil, fmt.Errorf("personal artifact unavailable")
	}
	q := u.Query()
	mediaID := strings.TrimPrefix(u.Path, "/")
	fence, err := strconv.ParseInt(q.Get("fence"), 10, 64)
	if err != nil || fence < 1 || q.Get("attempt") == "" || len(q) != 2 || len(q["attempt"]) != 1 || len(q["fence"]) != 1 || mediaID == "" || strings.ContainsAny(mediaID, "/\\") {
		return nil, fmt.Errorf("invalid personal artifact locator")
	}
	body, err := json.Marshal(personalv1.ArtifactRequest{Header: wire.V1(), AttemptID: q.Get("attempt"), Fence: fence, MediaID: mediaID, MaxBytes: limit})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, f.base+personalv1.ArtifactPath, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if err := f.signer.Sign(req, hostv1.RouteClass); err != nil {
		return nil, err
	}
	resp, err := f.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close() //nolint:errcheck // read-only response
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("personal artifact status %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > limit {
		return nil, fmt.Errorf("personal artifact exceeds bound")
	}
	return raw, nil
}
