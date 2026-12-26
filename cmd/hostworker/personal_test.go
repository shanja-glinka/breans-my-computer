package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/serviceauth"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/hostv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/fakecli"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/personalkey"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

func personalConfig(t *testing.T) config.HostWorkerConfig {
	t.Helper()
	return config.HostWorkerConfig{HostID: "owner-machine", OrchURL: "http://127.0.0.1:18616", PersonalKeyRoot: filepath.Join(t.TempDir(), "private-key"), PersonalExecutor: "codex", Concurrency: 1, MachineHTTPTimeout: time.Second, VaultKeyID: "managed", VaultKey: base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{8}, 32))}
}

func TestActualStartupTransportRequiresStoredPrivateKeyAndSignsNoOperatorSecrets(t *testing.T) {
	cfg := personalConfig(t)
	if _, _, err := hostTransport(cfg); err == nil {
		t.Fatal("missing state regenerated silently")
	}
	keys, err := cfg.VaultKeys()
	if err != nil {
		t.Fatal(err)
	}
	store, err := personalkey.New(cfg.PersonalKeyRoot, cfg.VaultKeyID, keys)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := store.Create(cfg.HostID)
	if err != nil {
		t.Fatal(err)
	}
	signer, fetcher, err := hostTransport(cfg)
	if err != nil || fetcher == nil {
		t.Fatalf("startup failed: %v", err)
	}
	verifier := serviceauth.NewPersonalVerifier(func(context.Context, string) (serviceauth.PersonalPeer, bool, error) {
		return serviceauth.PersonalPeer{PublicKey: identity.PublicKey, Generation: identity.Generation, State: "active"}, true, nil
	}, nil)
	req := httptest.NewRequest(http.MethodPost, "http://orch"+hostv1.RegisterPath, bytes.NewBufferString(`{"v":1}`))
	if err := signer.Sign(req, hostv1.RouteClass); err != nil {
		t.Fatal(err)
	}
	if req.Header.Get(serviceauth.MachineHeader) != "" || req.Header.Get(serviceauth.PersonalMachineHeader) == "" {
		t.Fatal("wrong startup proof")
	}
	runID := req.URL.Query().Get("processRunId")
	if runID == "" {
		t.Fatal("personal registration lacks its process")
	}
	response := httptest.NewRecorder()
	verifier.VerifyHTTP(hostv1.RouteClass, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })).ServeHTTP(response, req)
	if response.Code != http.StatusNoContent {
		t.Fatalf("startup proof denied: %d", response.Code)
	}
	next := httptest.NewRequest(http.MethodPost, hostv1.RegisterPath, http.NoBody)
	if err := signer.Sign(next, hostv1.RouteClass); err != nil || next.URL.Query().Get("processRunId") != runID {
		t.Fatalf("inventory refresh changed the process: %v", err)
	}
	next.URL.RawQuery = ""
	response = httptest.NewRecorder()
	verifier.VerifyHTTP(hostv1.RouteClass, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("unsigned process accepted")
	})).ServeHTTP(response, next)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("registration with the process stripped: %d", response.Code)
	}
	cfg.HostID = "another-machine"
	if _, _, err := hostTransport(cfg); err == nil {
		t.Fatal("foreign identity accepted")
	}
}

func TestActualStartupFiltersRuntimePrincipalsHomesAndVaultSlots(t *testing.T) {
	for _, fake := range []bool{false, true} {
		cfg := personalConfig(t)
		cfg.Fake = fake
		executors := map[string]ports.CLIExecutor{"codex": fakecli.New("codex", 0), "claude": fakecli.New("claude", 0)}
		principals := []ports.PrincipalInfo{{ID: cfg.HostID + "-codex", Executors: []string{"codex"}}, {ID: cfg.HostID + "-claude", Executors: []string{"claude"}}, {ID: cfg.HostID + "-fake", Executors: []string{"codex", "claude"}}}
		homes := map[string]hostworker.PrincipalHome{cfg.HostID + "-codex": {}, cfg.HostID + "-claude": {}, cfg.HostID + "-fake": {}}
		want := cfg.HostID + "-codex"
		if fake {
			// A personal fake host announces the principal of its owner's enrollment, the one an approved scope names, and no other.
			principals = []ports.PrincipalInfo{{ID: fakePrincipalID(cfg), Executors: []string{"codex", "claude"}}}
			homes = map[string]hostworker.PrincipalHome{fakePrincipalID(cfg): {}}
		}
		es, ps, hs, loginFiles := selectPersonalRuntime(cfg, executors, principals, homes)
		if len(es) != 1 || es["codex"] == nil || len(ps) != 1 || ps[0].ID != want || len(ps[0].Executors) != 1 || ps[0].Executors[0] != "codex" || len(hs) != 1 {
			t.Fatal("startup leaked another runtime/principal/home")
		}
		if !fake && (len(loginFiles) != 1 || loginFiles[want][0] != "auth.json") {
			t.Fatal("foreign credential slot opened")
		}
		cfg.PersonalKeyRoot = ""
		principals = []ports.PrincipalInfo{{ID: cfg.HostID + "-codex", Executors: []string{"codex"}}, {ID: cfg.HostID + "-claude", Executors: []string{"claude"}}, {ID: cfg.HostID + "-fake", Executors: []string{"codex", "claude"}}}
		homes = map[string]hostworker.PrincipalHome{cfg.HostID + "-codex": {}, cfg.HostID + "-claude": {}, cfg.HostID + "-fake": {}}
		es, ps, hs, loginFiles = selectPersonalRuntime(cfg, executors, principals, homes)
		if len(es) != 2 || len(ps) != 3 || len(hs) != 3 || len(loginFiles) != 2 {
			t.Fatal("legacy shared startup changed")
		}
	}
}

func TestFakePrincipalIDIsTheEnrolledOneOnAPersonalHost(t *testing.T) {
	cfg := personalConfig(t)
	cfg.Fake = true
	if got, want := fakePrincipalID(cfg), cfg.HostID+"-codex"; got != want {
		t.Fatalf("personal fake principal = %q, want the enrolled %q", got, want)
	}
	if got := fakeProvider(cfg); got != "codex" {
		t.Fatalf("personal fake provider = %q, want the enrolled executor", got)
	}
	cfg.PersonalKeyRoot = ""
	if got, want := fakePrincipalID(cfg), cfg.HostID+"-fake"; got != want {
		t.Fatalf("shared fake principal = %q, want %q", got, want)
	}
	if got := fakeProvider(cfg); got != "fake" {
		t.Fatalf("shared fake provider = %q, want fake", got)
	}
}
