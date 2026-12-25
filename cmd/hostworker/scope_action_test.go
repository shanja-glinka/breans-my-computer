package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/personalv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

type noSign struct{}

func (noSign) Sign(*http.Request, string) error { return nil }

// TestApprovedExecutorsLineNamesTheSetOrNone: an empty set is the word the launcher passes as HOST_PERSONAL_EXECUTOR for a
// computer connected with its program alone, and the config reads that word back as an empty, valid set (D-173).
func TestApprovedExecutorsLineNamesTheSetOrNone(t *testing.T) {
	for _, tc := range []struct {
		set  []string
		line string
	}{{nil, "none"}, {[]string{}, "none"}, {[]string{"codex"}, "codex"}, {[]string{"claude", "codex"}, "claude,codex"}} {
		got := approvedExecutorsLine(tc.set)
		if got != tc.line {
			t.Fatalf("%v: %q, want %q", tc.set, got, tc.line)
		}
		back := config.HostWorkerConfig{PersonalExecutor: got}.PersonalExecutors()
		if back == nil || len(back) != len(tc.set) {
			t.Fatalf("%q reads back as %v", got, back)
		}
	}
}

func TestReadApprovedScopeReturnsTheSetOfTheOrchestrator(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != personalv1.ScopePath {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(personalv1.ScopeResponse{Header: wire.V1(), Executors: []string{"claude"}, State: "active"})
	}))
	defer srv.Close()
	out, err := readApprovedScope(context.Background(), machinehttp.NewClient(srv.URL, time.Second, noSign{}))
	if err != nil || !reflect.DeepEqual(out.Executors, []string{"claude"}) || out.State != "active" {
		t.Fatalf("%+v, %v", out, err)
	}
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "no", http.StatusForbidden) }))
	defer failing.Close()
	if _, err := readApprovedScope(context.Background(), machinehttp.NewClient(failing.URL, time.Second, noSign{})); err == nil {
		t.Fatal("a refusal read as a set")
	}
}

// TestACoreOnlyComputerStartsWithNoProvider (D-173): HOST_PERSONAL_EXECUTOR=none is a valid personal configuration, selects no
// executor, principal or login folder, and asks for no CLI, so the program starts, registers and reports an empty provider set.
func TestACoreOnlyComputerStartsWithNoProvider(t *testing.T) {
	cfg := personalConfig(t)
	cfg.PersonalExecutor = config.PersonalExecutorNone
	if err := cfg.ValidatePersonal(); err != nil {
		t.Fatal(err)
	}
	executors := map[string]ports.CLIExecutor{"codex": nil, "claude": nil}
	principals := []ports.PrincipalInfo{{ID: cfg.HostID + "-codex", Provider: "codex"}, {ID: cfg.HostID + "-claude", Provider: "claude"}}
	homes := map[string]hostworker.PrincipalHome{cfg.HostID + "-codex": {}, cfg.HostID + "-claude": {}}
	selectedExecutors, selectedPrincipals, selectedHomes, files := selectPersonalRuntime(cfg, executors, principals, homes)
	if len(selectedExecutors) != 0 || len(selectedPrincipals) != 0 || len(selectedHomes) != 0 || len(files) != 0 {
		t.Fatalf("a computer with no provider selected %v %v %v %v", selectedExecutors, selectedPrincipals, selectedHomes, files)
	}
	if err := requireOwnCLI(cfg, resolveOnly{}); err != nil {
		t.Fatalf("no provider asks for no CLI: %v", err)
	}
}
