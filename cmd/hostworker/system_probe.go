package main

import (
	"context"
	"slices"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/claudecli"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/codexcli"
)

// reuseSystemVersions avoids launching an extra systemd unit for --version on
// every job. Only the two isolated, host-installed executors have a static
// version probe with no login state. Keep each adapter's optional interfaces.
func (b systemCLIs) reuseSystemVersions(executors map[string]ports.CLIExecutor, r processRunner) {
	if r.isolation == nil || r.cli.armed() {
		return
	}
	for name, bin := range map[string]string{clisupport.Codex: b.codex, clisupport.Claude: b.claude} {
		c := b.verified[name]
		if bin == "" || c.Executor != name || c.Login != "" || c.BinaryDigest == "" || c.Blocked != "" || !clisupport.IsRunnable(name, c.CLIVersion) {
			continue
		}
		c.Features = slices.Clone(c.Features)
		probe := systemVersion{runner: r, bin: bin, caps: c}
		switch e := executors[name].(type) {
		case *claudecli.Executor:
			executors[name] = &systemClaude{e, probe}
		case *codexcli.Executor:
			executors[name] = &systemCodex{e, probe}
		}
	}
}

type systemVersion struct {
	runner ports.ProcessRunner
	bin    string
	caps   ports.Capabilities
}

func (v systemVersion) probe(ctx context.Context, executor ports.CLIExecutor) (ports.Capabilities, error) {
	if err := ctx.Err(); err != nil {
		return ports.Capabilities{}, err
	}
	file, err := v.runner.Resolve(v.bin)
	if err != nil {
		return ports.Capabilities{}, err
	}
	if file.Digest != v.caps.BinaryDigest || file.LauncherTarget != "" {
		return executor.Probe(ctx)
	}
	out := v.caps
	out.Features = slices.Clone(out.Features)
	return out, ctx.Err()
}

type systemClaude struct {
	*claudecli.Executor
	version systemVersion
}

// Probe checks the current binary before reusing its startup version.
func (e *systemClaude) Probe(ctx context.Context) (ports.Capabilities, error) {
	return e.version.probe(ctx, e.Executor)
}

type systemCodex struct {
	*codexcli.Executor
	version systemVersion
}

// Probe checks the current binary before reusing its startup version.
func (e *systemCodex) Probe(ctx context.Context) (ports.Capabilities, error) {
	return e.version.probe(ctx, e.Executor)
}
