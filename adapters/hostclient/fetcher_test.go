package hostclient_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/attachments"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/attachment"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostclient"
)

func TestFetcherSignsTokenlessLocatorOnlyAtImmediateHTTPRead(t *testing.T) {
	expires := time.Now().Add(time.Minute).Truncate(time.Millisecond)
	key := "fixture-shared-fetch-key"
	reads := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reads++
		q := r.URL.Query()
		if r.Header.Get("X-Attachment-Fetch-Key") != key || attachment.VerifyFetch(key, q.Get("token"), q.Get("run"), "media", expires, time.Now()) != nil {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte("actual-object-bytes"))
	}))
	defer server.Close()
	signed := attachments.BuildFetchURL(server.URL, "run", "media", expires, attachment.SignFetch(key, "run", "media", expires))
	locator, err := attachment.DetachFetch(signed, "run", "media")
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(locator)
	if err != nil || parsed.Query().Has("token") {
		t.Fatalf("bearer remains durable: %v", err)
	}
	fetcher := hostclient.NewFetcher(key, time.Second)
	for _, input := range []string{locator, signed} {
		data, err := fetcher.Fetch(context.Background(), input, 100)
		if err != nil || string(data) != "actual-object-bytes" {
			t.Fatalf("immediate fetch: %v %q", err, data)
		}
	}
	if reads != 2 || strings.Contains(locator, "token=") {
		t.Fatal("signed legacy/PC locator contract changed")
	}
	if _, err := attachment.DetachFetch(signed, "other-run", "media"); err == nil {
		t.Fatal("foreign run locator accepted")
	}
	if _, err := attachment.DetachFetch(signed, "run", "other-media"); err == nil {
		t.Fatal("foreign media locator accepted")
	}
}

func TestFetcherNeverForwardsFetchKeyThroughRedirect(t *testing.T) {
	foreignReads := 0
	foreign := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { foreignReads++ }))
	defer foreign.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, foreign.URL, http.StatusTemporaryRedirect)
	}))
	defer source.Close()
	locator := attachments.BuildFetchURL(source.URL, "run", "media", time.Now().Add(time.Minute), "")
	if _, err := hostclient.NewFetcher("fixture-key", time.Second).Fetch(context.Background(), locator, 10); err == nil || foreignReads != 0 {
		t.Fatalf("redirect disclosed fetch capability: %v reads=%d", err, foreignReads)
	}
}
