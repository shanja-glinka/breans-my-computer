package claudeusage

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// claudeClient is the usage client with a fake network.
func claudeClient(rt transport) *http.Client {
	client := NewClient()
	client.Transport = rt
	return client
}

// answer builds a usage client whose network answers every request with status and body.
func answer(status int, body string) *http.Client {
	return claudeClient(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
}

// The token goes to the fixed usage endpoint as a bearer with the OAuth beta header, the answer's
// status is returned as it is, and the supported windows are read in a fixed order.
func TestReadReadsTheWindowsAndKeepsTheStatus(t *testing.T) {
	var auth, beta, method, url string
	client := claudeClient(func(r *http.Request) (*http.Response, error) {
		auth, beta, method, url = r.Header.Get("Authorization"), r.Header.Get("anthropic-beta"), r.Method, r.URL.String()
		body := `{"seven_day":{"utilization":40.5,"resets_at":"2026-10-20T00:00:00Z"},"five_hour":{"utilization":100,"resets_at":"2026-10-13T15:00:00Z"},` +
			`"seven_day_opus":{"utilization":7},"seven_day_sonnet":{"utilization":150},"extra_usage":{"is_enabled":true,"monthly_limit":5}}`
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	status, windows, err := Read(context.Background(), client, "tok")
	if err != nil || status != 200 || auth != "Bearer tok" || beta != "oauth-2025-04-20" || method != http.MethodGet || url != usageURL {
		t.Fatalf("status=%d auth=%q beta=%q method=%q url=%q err=%v", status, auth, beta, method, url, err)
	}
	if len(windows) != 4 || windows[0].ID != "five_hour" || windows[0].UsedPercent != 100 || windows[0].WindowMinutes == nil || *windows[0].WindowMinutes != 300 ||
		windows[0].ResetsAt == nil || !windows[0].ResetsAt.Equal(time.Date(2026, 10, 13, 15, 0, 0, 0, time.UTC)) ||
		windows[1].ID != "seven_day" || *windows[1].WindowMinutes != 10080 || windows[3].ID != "seven_day_opus" || windows[3].ResetsAt != nil {
		t.Fatalf("windows: %+v", windows)
	}
	// A share above 100 is a window that is fully used, not a window to drop.
	if windows[2].ID != "seven_day_sonnet" || windows[2].UsedPercent != 100 || windows[2].RemainingPercent != 0 {
		t.Fatalf("a share past the limit: %+v", windows[2])
	}
}

// An answer with no supported windows is still a 200; a refusal or a failure carries no windows.
func TestReadStatuses(t *testing.T) {
	tests := []struct {
		name string
		code int
		body string
	}{
		{"empty object", 200, `{}`},
		{"not json", 200, `not json`},
		{"extra only", 200, `{"extra_usage":{"is_enabled":false}}`},
		{"unauthorized", 401, `{"error":"x"}`},
		{"forbidden", 403, `{"error":"x"}`},
		{"server error", 500, `{"five_hour":{"utilization":3}}`},
		{"rate limited", 429, ``},
		{"no content", 204, ``},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			status, windows, err := Read(context.Background(), answer(tc.code, tc.body), "tok")
			if err != nil || status != tc.code || len(windows) != 0 {
				t.Fatalf("status=%d windows=%v err=%v", status, windows, err)
			}
		})
	}
}

// A transport failure is an error, not a status, and the error wraps the cause; no client is an error.
func TestReadTransportFailure(t *testing.T) {
	cause := errors.New("no network")
	client := claudeClient(func(*http.Request) (*http.Response, error) { return nil, cause })
	status, windows, err := Read(context.Background(), client, "tok")
	if status != 0 || windows != nil || !errors.Is(err, cause) {
		t.Fatalf("status=%d windows=%v err=%v", status, windows, err)
	}
	if _, _, err := Read(context.Background(), nil, "tok"); err == nil {
		t.Fatal("no client must be an error")
	}
}

// The bearer token must not follow a redirect to another address: the answer's own status comes
// back after one request.
func TestReadFollowsNoRedirect(t *testing.T) {
	calls := 0
	client := claudeClient(func(*http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: http.StatusTemporaryRedirect, Header: http.Header{"Location": []string{"https://evil.invalid"}}, Body: http.NoBody}, nil
	})
	status, _, err := Read(context.Background(), client, "tok")
	if err != nil || status != http.StatusTemporaryRedirect || calls != 1 {
		t.Fatalf("status=%d calls=%d err=%v", status, calls, err)
	}
}
