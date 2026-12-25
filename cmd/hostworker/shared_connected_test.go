package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/serviceauth"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/hostv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/personalv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/fakecli"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostclient"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/personalkey"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// sharedConnectedConfig is a shared worker on another machine: no HMAC key, no attachment key,
// a sealed machine key under HOST_SHARED_KEY_ROOT and the public Orchestrator URL.
func sharedConnectedConfig(t *testing.T) config.HostWorkerConfig {
	t.Helper()
	return config.HostWorkerConfig{HostID: "worker-eu-1", OrchURL: "https://threads.example.test", SharedKeyRoot: filepath.Join(t.TempDir(), "shared-key"), MachineHTTPTimeout: time.Second, VaultKeyID: "managed", VaultKey: base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{9}, 32))}
}

func createSharedIdentity(t *testing.T, cfg config.HostWorkerConfig) personalkey.Identity {
	t.Helper()
	keys, err := cfg.VaultKeys()
	if err != nil {
		t.Fatal(err)
	}
	store, err := personalkey.New(cfg.SharedKeyRoot, cfg.VaultKeyID, keys)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := store.Create(cfg.HostID)
	if err != nil {
		t.Fatal(err)
	}
	return identity
}

func TestSharedConnectedTransportSignsWithTheMachineKeyAndNeverTheHMACKey(t *testing.T) {
	cfg := sharedConnectedConfig(t)
	if _, _, err := hostTransport(cfg); err == nil {
		t.Fatal("missing machine key regenerated silently")
	}
	identity := createSharedIdentity(t, cfg)
	signer, fetcher, err := hostTransport(cfg)
	if err != nil || fetcher == nil {
		t.Fatalf("startup failed: %v", err)
	}
	peers := func(context.Context, string) (serviceauth.KeyPeer, bool, error) {
		return serviceauth.KeyPeer{PublicKey: identity.PublicKey, Generation: identity.Generation, State: "active"}, true, nil
	}
	req := httptest.NewRequest(http.MethodPost, "http://orch/internal/v1/hosts/worker-eu-1/assignments:poll", bytes.NewBufferString(`{"v":1}`))
	if err := signer.Sign(req, hostv1.RouteClass); err != nil {
		t.Fatal(err)
	}
	if req.Header.Get(serviceauth.SharedMachineHeader) == "" || req.Header.Get(serviceauth.MachineHeader) != "" || req.Header.Get(serviceauth.PersonalMachineHeader) != "" {
		t.Fatalf("wrong startup proof: %v", req.Header)
	}
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	response := httptest.NewRecorder()
	serviceauth.NewSharedVerifier(peers, nil).VerifyHTTP(hostv1.RouteClass, ok).ServeHTTP(response, req.Clone(context.Background()))
	if response.Code != http.StatusNoContent {
		t.Fatalf("shared proof denied: %d", response.Code)
	}
	// The same bytes are no personal proof and no HMAC proof.
	req.Header.Set(serviceauth.PersonalMachineHeader, req.Header.Get(serviceauth.SharedMachineHeader))
	req.Header.Del(serviceauth.SharedMachineHeader)
	response = httptest.NewRecorder()
	serviceauth.NewPersonalVerifier(func(context.Context, string) (serviceauth.PersonalPeer, bool, error) {
		return serviceauth.PersonalPeer{PublicKey: identity.PublicKey, Generation: identity.Generation, State: "active"}, true, nil
	}, nil).VerifyHTTP(hostv1.RouteClass, ok).ServeHTTP(response, req)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("shared proof accepted as personal: %d", response.Code)
	}
	cfg.HostID = "another-worker"
	if _, _, err := hostTransport(cfg); err == nil {
		t.Fatal("foreign identity accepted")
	}
}

func TestSharedConnectedTransportRefusesHMACKeysEvenWhenTheKeyExists(t *testing.T) {
	cfg := sharedConnectedConfig(t)
	createSharedIdentity(t, cfg)
	for name, mutate := range map[string]func(*config.HostWorkerConfig){
		"orchestrator hmac": func(c *config.HostWorkerConfig) { c.OrchKey = strings.Repeat("k", 40) },
		"attachment key":    func(c *config.HostWorkerConfig) { c.AttachmentFetchKey = strings.Repeat("a", 40) },
		"plain http":        func(c *config.HostWorkerConfig) { c.OrchURL = "http://threads.example.test" },
	} {
		t.Run(name, func(t *testing.T) {
			bad := cfg
			mutate(&bad)
			if _, _, err := hostTransport(bad); err == nil {
				t.Fatal("unsafe shared connected transport accepted")
			}
		})
	}
}

// TestSharedConnectedAttachmentsComeThroughTheOrchestrator proves that the fetcher of a connected
// worker asks the Orchestrator over its key proof, carries no Core attachment key, and refuses a
// direct Core address.
func TestSharedConnectedAttachmentsComeThroughTheOrchestrator(t *testing.T) {
	cfg := sharedConnectedConfig(t)
	identity := createSharedIdentity(t, cfg)
	var seenPath string
	var seen http.Header
	verifier := serviceauth.NewSharedVerifier(func(context.Context, string) (serviceauth.KeyPeer, bool, error) {
		return serviceauth.KeyPeer{PublicKey: identity.PublicKey, Generation: identity.Generation, State: "active"}, true, nil
	}, nil)
	verified := verifier.VerifyHTTP(hostv1.RouteClass, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(body), `"mediaId":"media-1"`) || !strings.Contains(string(body), `"fence":3`) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte("png-bytes"))
	}))
	// The verifier strips the proof headers from the handler request, so they are read before it.
	orchestrator := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPath, seen = r.URL.Path, r.Header.Clone()
		verified.ServeHTTP(w, r)
	}))
	defer orchestrator.Close()
	cfg.OrchURL = orchestrator.URL // loopback http is allowed for a local stack
	_, fetcher, err := hostTransport(cfg)
	if err != nil {
		t.Fatal(err)
	}
	got, err := fetcher.Fetch(context.Background(), "personal-worker://attachment/media-1?attempt=11111111-1111-4111-8111-111111111111&fence=3", 1024)
	if err != nil || string(got) != "png-bytes" {
		t.Fatalf("fetch = %q, %v", got, err)
	}
	if seenPath != personalv1.ArtifactPath {
		t.Fatalf("path = %s", seenPath)
	}
	for _, header := range []string{serviceauth.MachineHeader, serviceauth.PersonalMachineHeader, "Authorization", "X-Attachment-Key"} {
		if seen.Get(header) != "" {
			t.Fatalf("header %s sent to the Orchestrator", header)
		}
	}
	if seen.Get(serviceauth.SharedMachineHeader) == "" {
		t.Fatal("the artifact request was not signed with the machine key")
	}
	if _, err := fetcher.Fetch(context.Background(), "https://core.internal/internal/v1/attachments/media-1?run=r&expires=1&token=t", 1024); err == nil {
		t.Fatal("a connected worker fetched a Core address directly")
	}
}

// TestSharedConnectedBaseWithTrailingSlashStillSignsAndVerifies proves that HOST_ORCH_URL with a
// trailing slash is normalised at load: registration and polling reach the exact signed path, not
// "//internal/v1/..." that the mux would redirect to another path.
func TestSharedConnectedBaseWithTrailingSlashStillSignsAndVerifies(t *testing.T) {
	var identity personalkey.Identity
	var paths []string
	verified := serviceauth.NewSharedVerifier(func(context.Context, string) (serviceauth.KeyPeer, bool, error) {
		return serviceauth.KeyPeer{PublicKey: identity.PublicKey, Generation: identity.Generation, State: "active"}, true, nil
	}, nil).VerifyHTTP(hostv1.RouteClass, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		if r.URL.Path == hostv1.RegisterPath {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"v":1,"generation":1}`))
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	// A ServeMux redirects a "//" path to the cleaned one, as the real Orchestrator does.
	mux := http.NewServeMux()
	mux.Handle("/", verified)
	orchestrator := httptest.NewServer(mux)
	defer orchestrator.Close()

	cfgEnv := sharedConnectedConfig(t)
	for name, value := range map[string]string{
		"HOST_ID": cfgEnv.HostID, "HOST_ORCH_URL": orchestrator.URL + "/", "HOST_ORCH_KEY": "", "HOST_ATTACHMENT_FETCH_KEY": "", "HOST_FAKE": "true",
		"HOST_SHARED_KEY_ROOT": cfgEnv.SharedKeyRoot, "HOST_SHARED_PROVIDERS": "", "HOST_PERSONAL_KEY_ROOT": "", "HOST_PERSONAL_EXECUTOR": "",
		"HOST_PROVIDER_VAULT_KEY_ID": cfgEnv.VaultKeyID, "HOST_PROVIDER_VAULT_KEY": cfgEnv.VaultKey, "HOST_PROVIDER_VAULT_PREVIOUS_KEYS": "", "HOST_AGENT_USER": "",
	} {
		t.Setenv(name, value)
	}
	cfg, err := config.LoadHostWorker()
	if err != nil || cfg.OrchURL != orchestrator.URL {
		t.Fatalf("loaded base = %q, %v", cfg.OrchURL, err)
	}
	identity = createSharedIdentity(t, cfg)
	signer, _, err := hostTransport(cfg)
	if err != nil {
		t.Fatal(err)
	}
	link := hostclient.New(machinehttp.NewClient(cfg.OrchURL, cfg.MachineHTTPTimeout, signer), cfg.HostID)
	if _, _, _, err := link.Register(context.Background(), ports.HostRegistration{HostID: cfg.HostID, Version: "test"}); err != nil {
		t.Fatalf("register: %v", err)
	}
	if _, ok, err := link.Poll(context.Background()); err != nil || ok {
		t.Fatalf("poll = %v, %v", ok, err)
	}
	if want := []string{hostv1.RegisterPath, hostv1.PollPath(cfg.HostID)}; len(paths) != 2 || paths[0] != want[0] || paths[1] != want[1] {
		t.Fatalf("verified paths = %v, want %v", paths, want)
	}
}

func TestSelectSharedRuntimeKeepsOnlyTheInstalledProviders(t *testing.T) {
	cfg := sharedConnectedConfig(t)
	executors := map[string]ports.CLIExecutor{"codex": fakecli.New("codex", 0), "claude": fakecli.New("claude", 0)}
	principals := []ports.PrincipalInfo{{ID: cfg.HostID + "-codex", Provider: "codex", Executors: []string{"codex"}}, {ID: cfg.HostID + "-claude", Provider: "claude", Executors: []string{"claude"}}}
	homes := map[string]hostworker.PrincipalHome{cfg.HostID + "-codex": {}, cfg.HostID + "-claude": {}}
	files := map[string][]string{cfg.HostID + "-codex": {"auth.json"}, cfg.HostID + "-claude": {".credentials.json"}}

	es, ps, hs, fs := selectSharedRuntime(cfg, executors, principals, homes, files)
	if len(es) != 2 || len(ps) != 2 || len(hs) != 2 || len(fs) != 2 {
		t.Fatal("an unrestricted worker lost a provider")
	}
	cfg.SharedProviders = []string{"claude"}
	es, ps, hs, fs = selectSharedRuntime(cfg, executors, principals, homes, files)
	if len(es) != 1 || es["claude"] == nil || len(ps) != 1 || ps[0].ID != cfg.HostID+"-claude" || len(hs) != 1 || len(fs) != 1 || fs[cfg.HostID+"-claude"][0] != ".credentials.json" {
		t.Fatalf("restricted worker kept foreign providers: executors=%d principals=%+v homes=%d files=%d", len(es), ps, len(hs), len(fs))
	}
	// Another mode is never filtered by this list.
	cfg.SharedKeyRoot = ""
	if es, ps, _, _ = selectSharedRuntime(cfg, executors, principals, homes, files); len(es) != 2 || len(ps) != 2 {
		t.Fatal("legacy startup filtered by the shared provider list")
	}
}
