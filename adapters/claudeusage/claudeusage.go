// Package claudeusage reads the quota windows of a Claude login that the host holds.
package claudeusage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/operations"
)

// usageURL is the one origin the access token is sent to.
const usageURL = "https://api.anthropic.com/api/oauth/usage"

// NewClient is the HTTP client of [Read]: bounded in time, and it never follows
// a redirect, so the bearer token cannot leave the fixed origin.
func NewClient() *http.Client {
	return &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
}

// Read is the one request to the Claude usage endpoint: the access token goes to the
// fixed origin only, and the HTTP status of the answer is returned as it is, because a refusal
// (401, 403) and a failure are different findings. The windows are the supported ones in a fixed
// order, and only on a 200 (an answer with none, or one that is not JSON, is still a 200 with no
// windows). The provider's text is never returned. client is [NewClient]'s: it never
// follows a redirect, so the token cannot leave the origin. A transport failure is an error with
// status 0.
func Read(ctx context.Context, client *http.Client, token string) (status int, windows []operations.Window, err error) {
	if client == nil {
		return 0, nil, errors.New("claude usage: no HTTP client")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, usageURL, http.NoBody)
	if err != nil {
		return 0, nil, fmt.Errorf("claude usage: build request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("anthropic-beta", "oauth-2025-04-20")
	res, err := client.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("claude usage: request: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return res.StatusCode, nil, nil
	}
	// Extra-usage has a different schema; decode only supported quota fields.
	var raw map[string]json.RawMessage
	if json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&raw) != nil {
		return res.StatusCode, nil, nil
	}
	return res.StatusCode, parseWindows(raw), nil
}

func parseWindows(raw map[string]json.RawMessage) []operations.Window {
	var windows []operations.Window
	body := make(map[string]struct {
		Used  *float64   `json:"utilization"`
		Reset *time.Time `json:"resets_at"`
	})
	for _, key := range []string{"five_hour", "seven_day", "seven_day_sonnet", "seven_day_opus"} {
		item := body[key]
		if json.Unmarshal(raw[key], &item) != nil {
			continue
		}
		minutes := 10080
		if key == "five_hour" {
			minutes = 300
		}
		if v, ok := operations.NewWindow(key, item.Used, item.Reset, &minutes); ok {
			windows = append(windows, v)
		}
	}
	return windows
}
