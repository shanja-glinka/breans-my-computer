package logincallback

import (
	"errors"
	"net/url"
	"strings"
	"testing"
)

func TestBoundCallback(t *testing.T) {
	t.Parallel()
	for _, redirect := range []string{"http://127.0.0.1:1455/auth/callback", "http://127.0.0.1:1457/auth/callback", "https://platform.claude.com/oauth/code/callback"} {
		t.Run(redirect, func(t *testing.T) {
			t.Parallel()
			expected, err := New("https://provider.example/authorize?state=bound-state&redirect_uri="+url.QueryEscape(redirect), []string{redirect})
			if err != nil {
				t.Fatal(err)
			}
			valid := redirect + "?code=secret&state=bound-state"
			target, code, state, err := expected.Parse(valid)
			if err != nil || target.String() != valid || code != "secret" || state != "bound-state" {
				t.Fatalf("valid callback rejected: %v", err)
			}
			for _, raw := range []string{
				redirect + "?code=secret&state=other", redirect + "?code=secret&state=bound-state&state=bound-state", redirect + "?code=secret&code=other&state=bound-state", redirect + "?state=bound-state", redirect + "?code=secret&state=bound-state#fragment", redirect + "?code=secret%0Ainjected&state=bound-state", redirect + "?code=secret%23injected&state=bound-state", redirect + "?code=secret&state=bound-state&extra=a&extra=b", strings.Replace(valid, "/callback", "/other", 1), strings.Replace(valid, "://", "://user@", 1), "https://evil.example/auth/callback?code=secret&state=bound-state", strings.Repeat("a", 4097),
			} {
				if _, _, _, err := expected.Parse(raw); !errors.Is(err, ErrInvalid) {
					t.Fatalf("expected sanitized rejection; got %v", err)
				}
			}
		})
	}
}

func TestAuthorizationRejectsUnknownRedirectAndState(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{
		"https://provider.example/?state=s&redirect_uri=http://127.0.0.1:22/auth/callback",
		"https://provider.example/?state=s&state=s&redirect_uri=http://127.0.0.1:1455/auth/callback",
		"https://provider.example/?state=s%23x&redirect_uri=http://127.0.0.1:1455/auth/callback",
		"https://provider.example/?redirect_uri=http://127.0.0.1:1455/auth/callback",
	} {
		if _, err := New(raw, []string{"http://127.0.0.1:1455/auth/callback"}); !errors.Is(err, ErrInvalid) {
			t.Fatalf("expected sanitized rejection: %v", err)
		}
	}
}
