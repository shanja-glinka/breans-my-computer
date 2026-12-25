package claudecli

import (
	"strings"
	"testing"
)

// The hint is a fixed word whatever stderr carries: quoted, short, compound or
// cookie-borne secrets, addresses and e-mails never reach it.
func TestLoginHintNeverCarriesStderr(t *testing.T) {
	t.Parallel()
	secrets := []string{"q7z", "Vq7z", "k9Q", "sid", "a@b.example", "claude.ai"}
	cases := []struct {
		input string
		want  string
	}{
		{"error: access_token='q7z' rejected", "other"},
		{`{"api_key":"k9Q"} unauthorized`, "unauthorized"},
		{"cookie: sid=q7z; user a@b.example", "other"},
		{"OAuth error: invalid_grant access_token=Vq7z", "invalid_grant"},
		{"request to https://claude.ai/oauth/token failed: ETIMEDOUT", "network"},
		{"HTTP 429 Too Many Requests", "rate_limited"},
		{"State mismatch", "state_mismatch"},
		{"\x1b[31m503 Service Unavailable\x1b[0m", "provider_error"},
		{"   ", ""},
	}
	for _, c := range cases {
		got := loginHint(c.input)
		if got != c.want {
			t.Fatalf("loginHint(%q) = %q, want %q", c.input, got, c.want)
		}
		for _, s := range secrets {
			if strings.Contains(got, s) {
				t.Fatalf("hint leaks %q: %q", s, got)
			}
		}
	}
}
