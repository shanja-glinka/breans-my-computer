// Package personalfeed reads the signed release feed of the «Мой компьютер» program over HTTP(S) for the updater of the
// program (IMPL-059 B15b). It implements personalupdate.Source: the files are read from the origin under /personal/,
// with no cookies, no credentials and no query, and a redirect is followed only to the same origin. The package holds
// the transport; the rules of the feed (what a file means, what it verifies) stay in the app and domain layers.
package personalfeed

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/personalupdate"
)

// relPattern admits the names that a feed serves: letters, digits, dots, dashes, underscores and single slashes.
var relPattern = regexp.MustCompile(`^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*$`)

// maxRedirects is the number of redirects that one request may follow.
const maxRedirects = 3

// Source reads a feed from its origin. It sends no cookies and no credentials, follows at most three redirects, and
// refuses a redirect to any other origin.
type Source struct {
	origin *url.URL
	client *http.Client
}

// New returns the feed source of an origin. The origin must pass personalupdate.ParseOrigin. A nil client gets a
// default one with a long timeout, because a payload file can be large. New copies the client it is given, and it
// replaces the copy's redirect rule and removes its cookie jar.
func New(origin string, client *http.Client) (*Source, error) {
	u, err := personalupdate.ParseOrigin(origin)
	if err != nil {
		return nil, err
	}
	c := &http.Client{Timeout: 30 * time.Minute}
	if client != nil {
		copied := *client
		c = &copied
	}
	c.Jar = nil
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= maxRedirects {
			return errors.New("too many redirects")
		}
		if !sameOrigin(req.URL, u) {
			return errors.New("a redirect to another origin is refused")
		}
		return nil
	}
	return &Source{origin: u, client: c}, nil
}

// Open fetches /personal/<rel> from the origin. A 404 response is personalupdate.ErrNotFound; any other failure is
// personalupdate.ErrTransient, and a name that is not a safe feed name is personalupdate.ErrPayload.
func (s *Source) Open(ctx context.Context, rel string) (io.ReadCloser, error) {
	if !relPattern.MatchString(rel) || strings.Contains(rel, "..") {
		return nil, fmt.Errorf("%w: unsafe feed name", personalupdate.ErrPayload)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.origin.String()+"/personal/"+rel, http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", personalupdate.ErrTransient, err)
	}
	req.Header.Set("Accept", "*/*")
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", personalupdate.ErrTransient, err)
	}
	switch resp.StatusCode {
	case http.StatusOK:
		return resp.Body, nil
	case http.StatusNotFound:
		_ = resp.Body.Close()
		return nil, personalupdate.ErrNotFound
	default:
		_ = resp.Body.Close()
		return nil, fmt.Errorf("%w: status %d for %s", personalupdate.ErrTransient, resp.StatusCode, rel)
	}
}

// sameOrigin reports whether two origins have the same scheme and host, port included.
func sameOrigin(a, b *url.URL) bool {
	return a.Scheme == b.Scheme && a.Host == b.Host
}
