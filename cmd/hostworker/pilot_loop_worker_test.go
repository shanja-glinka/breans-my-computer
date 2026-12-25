package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/idgen"
	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/processhost"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/fakecli"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostclient"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostjournal"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/loginfolder"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// TestPilotLoopWorker is the explicitly selected hostworker executable for the
// isolated Messenger pilot.
func TestPilotLoopWorker(t *testing.T) {
	if os.Getenv("BREANS_PILOT_LOOP_WORKER") != "1" {
		t.Skip("requires an isolated local pilot stack")
	}
	cfg, err := config.LoadHostWorker()
	if err != nil {
		t.Fatal(err)
	}
	state, err := filepath.Abs(cfg.StateRoot)
	if err != nil {
		t.Fatal(err)
	}
	orch, err := url.Parse(cfg.OrchURL)
	if err != nil || orch.Scheme != "http" || orch.Hostname() != "127.0.0.1" || orch.Port() == "" || orch.User != nil {
		t.Fatal("pilot worker requires a loopback Orchestrator")
	}
	if !cfg.Fake || cfg.HostID != "local" || cfg.PersonalKeyRoot != "" || cfg.SharedKeyRoot != "" || !strings.Contains(state, "/.artifacts/dev/stacks/") {
		t.Fatal("pilot worker requires local fake inventory with isolated dev stack state")
	}
	if !processhost.PipeWriteDeadlinesSupported() {
		t.Fatal("pilot worker requires deadline-capable process pipes")
	}
	ctx, cancel := signal.NotifyContext(t.Context(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	signer, _, err := hostTransport(cfg)
	if err != nil {
		t.Fatal(err)
	}
	machine := machinehttp.NewClient(cfg.OrchURL, cfg.MachineHTTPTimeout, signer).WithoutRedirects()
	link := hostclient.New(machine, cfg.HostID)
	principal := fakePrincipalID(cfg)
	folders, err := loginfolder.New(ctx, loginfolder.Config{
		Root: filepath.Join(state, "principals"), Migrated: filepath.Join(state, "login-migration"),
		Files: map[string][]string{principal: {"auth.json"}}, IDs: idgen.NewRandom(), Log: log,
	})
	if err != nil {
		t.Fatal(err)
	}
	credentials := hostworker.NewCredentials(map[string]hostworker.PrincipalHome{
		principal: {Flow: &fakecli.Login{File: "auth.json", Delay: 5 * time.Minute}},
	}, nil, folders, log)
	journal, err := hostjournal.New(filepath.Join(state, "receipts"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := journal.Close(); err != nil {
			t.Error(err)
		}
	})

	executors := map[string]ports.CLIExecutor{}
	for _, name := range wire.RuntimeExecutors() {
		executors[name] = fakecli.NewWithMode(name, time.Duration(cfg.FakeDelayMS)*time.Millisecond, fakecli.MutualReplyMode(cfg.FakeContinue)).WithMeasuredUsage()
	}
	runner := processRunner{}
	bin, env, probe := newPilotCodex(t, state, runner)
	executors["codex"] = pilotCodexJobs{CLIExecutor: executors["codex"], probe: probe}
	assistant, err := newAssistantLoops(true, bin, "", executors, runner, filepath.Join(state, "pilot-assistant"), env, link.Loops(), nil, link.UpdateCommand, log)
	if err != nil {
		t.Fatal(err)
	}
	worker := hostworker.New(link, hostworker.Config{
		HostID: cfg.HostID, Version: cfg.Release, StateRoot: state, Concurrency: cfg.Concurrency, Journal: journal,
		Principals: []ports.PrincipalInfo{{ID: principal, Provider: fakeProvider(cfg), AuthMode: "fake", Executors: wire.RuntimeExecutors()}},
		Executors:  executors, Credentials: credentials, Commands: hostworker.CommandRouter{Default: credentials, Loops: assistant},
		DiscussionLink: hostclient.NewLink(machine), AssistantLoop: true, AssistantExecutor: assistant.Serves, AssistantWriteFence: assistant.SupportsWriteFence,
	}, log)
	loops := hostworker.NewLoops(ctx)
	defer func() {
		loops.Stop()
		loops.Join()
	}()
	if err := startAssistantSessions(loops, assistant, log); err != nil {
		t.Fatal(err)
	}
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", cfg.HealthAddr)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", pilotLoopHealth(cfg, worker.Ready(), worker.RegisteredVersions))
	health := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	defer func() {
		if err := health.Close(); err != nil {
			t.Error(err)
		}
	}()
	failures := make(chan error, 2)
	loops.Go(func(context.Context) { failures <- health.Serve(listener) })
	loops.Go(func(ctx context.Context) { failures <- worker.Run(ctx) })
	select {
	case <-ctx.Done():
	case err := <-failures:
		if ctx.Err() == nil {
			t.Fatalf("pilot worker stopped: %v", err)
		}
	}
}

// pilotLoopHealth reports the fixture's actual fake mode and registered inventory.
// Core's operations probe uses the host ID to attach these observations to the
// Orchestrator row before Core can offer its synthetic principal to Messenger.
func pilotLoopHealth(cfg config.HostWorkerConfig, ready <-chan struct{}, versions func() map[string]string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		routes := registeredRoutes(nil, ready, versions)
		status, code := "ok", http.StatusOK
		if routes == nil {
			status, code = "starting", http.StatusServiceUnavailable
		}
		machinehttp.WriteJSON(w, code, map[string]any{
			"status": status, "host": cfg.HostID, "fake": cfg.Fake, "pilotLoop": true,
			"launcherConfigured": false, "nativeToolsReadiness": "per-job-guard", "concurrency": cfg.Concurrency, "routes": routes,
		})
	}
}

func TestPilotLoopHealthReportsFakeInventory(t *testing.T) {
	ready := make(chan struct{})
	cfg := config.HostWorkerConfig{HostID: "local", Fake: true}
	handler := pilotLoopHealth(cfg, ready, func() map[string]string {
		return map[string]string{"codex": pilotCodexVersion, "claude": "fake"}
	})
	request := httptest.NewRequest(http.MethodGet, "/healthz", http.NoBody)
	starting := httptest.NewRecorder()
	handler.ServeHTTP(starting, request)
	if starting.Code != http.StatusServiceUnavailable {
		t.Fatalf("before registration, health status = %d", starting.Code)
	}
	close(ready)
	registered := httptest.NewRecorder()
	handler.ServeHTTP(registered, request)
	var health struct {
		Status string            `json:"status"`
		Host   string            `json:"host"`
		Fake   bool              `json:"fake"`
		Pilot  bool              `json:"pilotLoop"`
		Routes map[string]string `json:"routes"`
	}
	if err := json.Unmarshal(registered.Body.Bytes(), &health); err != nil {
		t.Fatal(err)
	}
	if registered.Code != http.StatusOK || health.Status != "ok" || health.Host != "local" || !health.Fake || !health.Pilot ||
		health.Routes["codex"] != "ok "+pilotCodexVersion || health.Routes["claude"] != "ok fake" {
		t.Fatalf("registered health = %d %+v", registered.Code, health)
	}
}

// pilotCodexJobs preserves normal fake jobs and advertises the version and
// binary digest checked on the actual fixture app-server executable.
type pilotCodexJobs struct {
	ports.CLIExecutor
	probe ports.CLIExecutor
}

func (e pilotCodexJobs) Probe(ctx context.Context) (ports.Capabilities, error) {
	cli, err := e.probe.Probe(ctx)
	if err != nil || cli.Blocked != "" {
		return cli, err
	}
	jobs, err := e.CLIExecutor.Probe(ctx)
	jobs.CLIVersion, jobs.BinaryDigest = cli.CLIVersion, cli.BinaryDigest
	return jobs, err
}
