package hostclient_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/serviceauth"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/hostv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/personalv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostclient"
)

func TestPersonalFetcherUsesOnlyConfiguredProvedChannelAndBoundsBytes(t *testing.T) {
	t.Parallel()
	public, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := serviceauth.NewPersonalSigner(key, "personal", 1)
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	verifier := serviceauth.NewPersonalVerifier(func(_ context.Context, id string) (serviceauth.PersonalPeer, bool, error) {
		return serviceauth.PersonalPeer{PublicKey: public, Generation: 1, State: "active"}, id == "personal", nil
	}, nil)
	server := httptest.NewServer(verifier.VerifyHTTP(hostv1.RouteClass, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != personalv1.ArtifactPath || r.Header.Get("X-Attachment-Fetch-Key") != "" || r.Header.Get(serviceauth.MachineHeader) != "" {
			t.Error("unexpected destination or operator credential")
		}
		var in personalv1.ArtifactRequest
		if json.NewDecoder(r.Body).Decode(&in) != nil || in.AttemptID != "owned-attempt" || in.Fence != 4 || in.MediaID != "owned-media" {
			t.Errorf("altered scope: %+v", in)
		}
		_, _ = w.Write([]byte("bounded content"))
	})))
	defer server.Close()
	fetcher := hostclient.NewPersonalFetcher(server.URL, time.Second, signer)
	locator := "personal-worker://attachment/owned-media?attempt=owned-attempt&fence=4"
	body, err := fetcher.Fetch(context.Background(), locator, 1024)
	if err != nil || string(body) != "bounded content" {
		t.Fatalf("machine channel: %q %v", body, err)
	}
	if _, err := fetcher.Fetch(context.Background(), locator, 2); err == nil {
		t.Fatal("oversized response escaped")
	}
	before := calls.Load()
	for _, bad := range []string{"https://arbitrary.invalid/object", "personal-worker://foreign/owned-media?attempt=owned-attempt&fence=4", "personal-worker://attachment/owned-media?attempt=owned-attempt&fence=4&attempt=foreign", "personal-worker://attachment/owned%2fmedia?attempt=owned-attempt&fence=4"} {
		if _, err := fetcher.Fetch(context.Background(), bad, 1024); err == nil {
			t.Fatalf("arbitrary destination/locator accepted: %s", bad)
		}
	}
	if calls.Load() != before {
		t.Fatal("invalid locators performed network reads")
	}
}

func TestPersonalFetcherNeverForwardsProofToRedirect(t *testing.T) {
	t.Parallel()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := serviceauth.NewPersonalSigner(key, "personal", 1)
	if err != nil {
		t.Fatal(err)
	}
	var reached atomic.Bool
	foreign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { reached.Store(true); w.WriteHeader(http.StatusOK) }))
	defer foreign.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, foreign.URL, http.StatusTemporaryRedirect)
	}))
	defer server.Close()
	fetcher := hostclient.NewPersonalFetcher(server.URL, time.Second, signer)
	if _, err := fetcher.Fetch(context.Background(), "personal-worker://attachment/media?attempt=id&fence=1", 1024); err == nil {
		t.Fatal("redirect became a read")
	}
	if reached.Load() {
		t.Fatal("machine proof forwarded to another recipient")
	}
}
