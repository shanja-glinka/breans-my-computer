package claudeoauth

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestPostTokenSendsJSONAndReturnsStatusAndBody(t *testing.T) {
	var got string
	var kind string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		got, kind = string(raw), r.Header.Get("Content-Type")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
	}))
	defer srv.Close()
	status, body, err := Client{URL: srv.URL}.PostToken(context.Background(), []byte(`{"a":1}`))
	if err != nil || status != http.StatusBadRequest || string(body) != `{"error":"invalid_grant"}` || got != `{"a":1}` || kind != "application/json" {
		t.Fatalf("status=%d body=%s got=%s kind=%s err=%v", status, body, got, kind, err)
	}
}

// The endpoint and the timeout are those of the pinned CLI (2.1.293).
func TestWireConstantsMatchThePinnedCLI(t *testing.T) {
	if TokenURL != "https://platform.claude.com/v1/oauth/token" || requestTimeout != 30*time.Second {
		t.Fatalf("url %q, timeout %v", TokenURL, requestTimeout)
	}
}

// A 307 or 308 would make the default client send the same POST, the refresh token in its body, to
// the Location. Nothing is followed: the status comes back, and the second address is never asked,
// whether the client is the default or one a caller supplied.
func TestPostTokenFollowsNoRedirect(t *testing.T) {
	for _, code := range []int{http.StatusTemporaryRedirect, http.StatusPermanentRedirect, http.StatusFound} {
		for name, hc := range map[string]*http.Client{"default": nil, "supplied": {Timeout: time.Second}} {
			var hits atomic.Int32
			var target string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/other" {
					hits.Add(1)
					return
				}
				http.Redirect(w, r, target+"/other", code)
			}))
			target = srv.URL
			status, _, err := Client{URL: srv.URL, HTTP: hc}.PostToken(context.Background(), []byte(`{"refresh_token":"secret"}`))
			srv.Close()
			if err != nil || status != code || hits.Load() != 0 {
				t.Errorf("%d/%s: status=%d err=%v followed=%d", code, name, status, err, hits.Load())
			}
		}
	}
}

func TestPostTokenReportsTransportFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	url := srv.URL
	srv.Close()
	if _, _, err := (Client{URL: url}).PostToken(context.Background(), nil); err == nil {
		t.Fatal("a closed server must be an error")
	}
}
