package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/taskclient"
	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/taskworkspace"
	"github.com/shanja-glinka/agent-threads/services/main/internal/app/taskexecution"
	task "github.com/shanja-glinka/agent-threads/services/main/internal/domain/instrumental"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	taskports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/instrumental"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/taskisolation"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/taskjournal"
)

// instrumentalRunner composes the existing worker's optional consumer. It receives
// only the enrolled host signer and has a separate filesystem from credential HOME.
func instrumentalRunner(cfg config.HostWorkerConfig, state string, signer machinehttp.Signer) (ports.InstrumentalTaskExecutor, func(), error) {
	settings, err := config.LoadInstrumentalHost()
	if err != nil {
		return nil, nil, err
	}
	if !settings.Enabled() {
		return nil, func() {}, nil
	}
	runner := processRunner{} // taskisolation itself owns systemd/bwrap; ordinary launcher stays separate.
	tools := make([]taskisolation.Tool, 0, len(settings.Tools))
	for _, t := range settings.Tools {
		tools = append(tools, taskisolation.Tool{ID: t.ID, Argv: t.Argv, Binary: ports.Binary{Path: t.Binary.Path, Digest: t.Binary.Digest}})
	}
	isolationConfig := taskisolation.Config{SystemdRun: ports.Binary{Path: settings.SystemdRun.Path, Digest: settings.SystemdRun.Digest}, Bubblewrap: ports.Binary{Path: settings.Bubblewrap.Path, Digest: settings.Bubblewrap.Digest}, ReadOnlyRoots: settings.ReadOnlyRoots, Tools: tools}
	executor, err := taskisolation.New(runner, isolationConfig)
	if err != nil {
		return nil, nil, err
	}
	workspaceDir := filepath.Join(state, "instrumental-workspaces")
	journalDir := filepath.Join(state, "instrumental-stops")
	for _, dir := range []string{workspaceDir, journalDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, nil, err
		}
	}
	workspace, err := taskworkspace.New(workspaceDir)
	if err != nil {
		return nil, nil, err
	}
	root, err := os.OpenRoot(journalDir)
	if err != nil {
		_ = workspace.Close()
		return nil, nil, err
	}
	cleanup := func() { _ = root.Close(); _ = workspace.Close() }
	journal, err := taskjournal.New(root)
	if err != nil {
		cleanup()
		return nil, nil, err
	}
	http := machinehttp.NewClient(cfg.OrchURL, cfg.MachineHTTPTimeout, signer)
	var once sync.Once
	ready := false
	handler, err := taskexecution.NewHostExecutor(taskexecution.HostConfig{HostID: cfg.HostID, Repository: func(p taskports.Proof, id, owner, project string) taskports.Repository {
		return taskclient.NewInstrumental(http, p, id, owner, project)
	}, Workspace: workspace, Executor: executor, Journal: journal, RuntimeReady: func(ctx context.Context, name string) bool {
		if !slices.Contains(settings.Executors, name) {
			return false
		}
		once.Do(func() { ready = probeInstrumental(ctx, runner, isolationConfig, workspace) })
		return ready
	}})
	if err != nil {
		cleanup()
		return nil, nil, err
	}
	return handler, cleanup, nil
}

// probeInstrumental executes a fixed local JSON print under the actual isolation
// path. It invokes no registered provider tool, model, network or credential HOME.
func probeInstrumental(ctx context.Context, runner ports.ProcessRunner, cfg taskisolation.Config, workspace taskports.Workspace) bool {
	printf, err := runner.Resolve("/usr/bin/printf")
	if err != nil {
		return false
	}
	cfg.Tools = []taskisolation.Tool{{ID: "runtime-probe", Argv: []string{printf.Path, "{\"isolated\":true}"}, Binary: printf}}
	executor, err := taskisolation.New(runner, cfg)
	if err != nil {
		return false
	}
	accepted := task.Task{ID: "runtime-probe", RootID: "runtime-probe", Version: 1, ConnectionID: "runtime-probe", CLIGrantID: "runtime-probe", BaselineRevision: "runtime-probe", Intent: "non-inference isolation probe", Scope: task.Scope{OwnerID: "runtime-probe", ProjectID: "runtime-probe", Paths: []string{"probe"}, Tools: []string{"runtime-probe"}}, Bounds: task.Bounds{MaxFiles: 8, MaxWorkspaceBytes: 1 << 20, MaxOutputBytes: 1024, TimeoutMS: 10000, MaxRSSMB: 64, MaxProcesses: 16}}
	accepted.Workspace = task.Snapshot{TaskID: accepted.ID, OwnerID: accepted.Scope.OwnerID, ProjectID: accepted.Scope.ProjectID, BaselineRevision: accepted.BaselineRevision}
	if accepted.Workspace.Seal() != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	lease, err := workspace.Restore(ctx, accepted)
	if err != nil {
		return false
	}
	defer func() { _ = lease.Close() }()
	result, err := executor.Execute(ctx, accepted, lease, taskports.Request{Tool: "runtime-probe", Input: []byte("{}")})
	return err == nil && result.Stopped && string(result.Output) == "{\"isolated\":true}"
}
