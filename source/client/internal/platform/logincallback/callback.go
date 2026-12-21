package logincallback

import (
	"errors"
	"net/url"
	"slices"
	"strings"
	"unicode"
)

// ErrInvalid is a sanitized rejection that never includes OAuth material.
var ErrInvalid = errors.New("invalid login callback URL")

// Expected binds a callback destination and state to one CLI login challenge.
type Expected struct {
	redirect string
	state    string
}

// New extracts the callback from an authorization URL and requires an exact
// match in the adapter's pinned redirect allowlist.
func New(authorization string, redirects []string) (*Expected, error) {
	u, err := parse(authorization)
	if err != nil {
		return nil, ErrInvalid
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil || !single(q, "state") || !single(q, "redirect_uri") {
		return nil, ErrInvalid
	}
	redirect := q.Get("redirect_uri")
	if slices.Contains(redirects, redirect) {
		return &Expected{redirect: redirect, state: q.Get("state")}, nil
	}
	return nil, ErrInvalid
}

// Parse accepts one complete callback URL for this challenge. Its returned
// URL is constructed from the trusted redirect, never the supplied authority.
func (e *Expected) Parse(raw string) (target *url.URL, code, state string, err error) {
	if e == nil {
		return nil, "", "", ErrInvalid
	}
	u, err := parse(raw)
	if err != nil {
		return nil, "", "", ErrInvalid
	}
	target, _ = url.Parse(e.redirect)
	if u.Scheme != target.Scheme || u.Host != target.Host || u.EscapedPath() != target.EscapedPath() {
		return nil, "", "", ErrInvalid
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil || !single(q, "code") || !single(q, "state") || q.Get("state") != e.state {
		return nil, "", "", ErrInvalid
	}
	for _, values := range q {
		if len(values) != 1 || strings.ContainsAny(values[0], "#\r\n") || strings.IndexFunc(values[0], unicode.IsControl) >= 0 {
			return nil, "", "", ErrInvalid
		}
	}
	target.RawQuery = q.Encode()
	return target, q.Get("code"), q.Get("state"), nil
}

func single(q url.Values, key string) bool {
	return len(q[key]) == 1 && q.Get(key) != "" && !strings.Contains(q.Get(key), "#") && strings.IndexFunc(q.Get(key), unicode.IsControl) < 0
}

func parse(raw string) (*url.URL, error) {
	if raw == "" || len(raw) > 4096 || strings.IndexFunc(raw, unicode.IsControl) >= 0 {
		return nil, ErrInvalid
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Fragment != "" || strings.Contains(raw, "#") || u.Opaque != "" || u.Host == "" {
		return nil, ErrInvalid
	}
	return u, nil
}
