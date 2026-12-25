package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/agentlauncher"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/claudecli"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/codexcli"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/processenv"
)

// systemCLIs remembers only the successful probes of the system host at startup.
// Every launch hashes the executable. For isolated Claude the mandatory
// check in processRunner.StartWithFiles can do this once, at spawn.
type systemCLIs struct {
	codex, claude string
	verified      map[string]ports.Capabilities
	claudeInfo    os.FileInfo
}

// rememberClaude records a hint for preparing a spec, never a launch decision.
// Only the isolated runner rehashes the exact approved file before spawning.
// Keep aliases, owner fallbacks and profile launchers on full resolution.
func (b *systemCLIs) rememberClaude(runner systemRunner) {
	r, ok := runner.(processRunner)
	if !ok || r.isolation == nil || r.cli.armed() || !filepath.IsAbs(b.claude) || clisupport.IsClaudeWorkExecutable(b.claude) {
		return
	}
	path, err := filepath.EvalSymlinks(b.claude)
	if err != nil || path != b.claude {
		return
	}
	if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
		b.claudeInfo = info
	}
}

// claudeCandidate lets setup use the digest from the successful version probe.
// A replacement follows the usual probe path. Even an undetected in-place
// change fails the independent full digest comparison at process start.
func (b systemCLIs) claudeCandidate() (ports.Binary, bool) {
	caps := b.verified[clisupport.Claude]
	if b.claudeInfo == nil || caps.Executor != clisupport.Claude || caps.BinaryDigest == "" || caps.Blocked != "" || !clisupport.AppServer(clisupport.Claude, caps.CLIVersion) {
		return ports.Binary{}, false
	}
	info, err := os.Lstat(b.claude)
	if err != nil || !os.SameFile(info, b.claudeInfo) || info.Size() != b.claudeInfo.Size() || !info.ModTime().Equal(b.claudeInfo.ModTime()) {
		return ports.Binary{}, false
	}
	return ports.Binary{Path: b.claude, Digest: caps.BinaryDigest}, true
}

func (b systemCLIs) binary(ctx context.Context, executor string, runner ports.ProcessRunner, probe ports.CLIExecutor) (ports.Binary, error) {
	bin := b.codex
	if executor == clisupport.Claude {
		if file, ok := b.claudeCandidate(); ok {
			return file, nil
		}
		bin = b.claude
	}
	file, err := runner.Resolve(bin)
	if err != nil {
		return ports.Binary{}, fmt.Errorf("%s binary: %w", executor, err)
	}
	cached := b.verified[executor]
	if file.Digest != "" && cached.BinaryDigest == file.Digest && cached.Executor == executor && cached.Blocked == "" && clisupport.AppServer(executor, cached.CLIVersion) {
		return file, nil
	}
	if file.Digest == "" || probe == nil {
		return ports.Binary{}, errors.New("missing isolated CLI identity or probe")
	}
	caps, err := probe.Probe(ctx)
	if err != nil {
		return ports.Binary{}, err
	}
	if caps.Executor != executor || caps.BinaryDigest != file.Digest || caps.Blocked != "" || !clisupport.AppServer(executor, caps.CLIVersion) {
		return ports.Binary{}, errors.New("isolated CLI identity or support changed")
	}
	return file, nil
}

// server builds a login-bound CLI in a tree unique to the principal and
// session. Nothing in the environment is inherited from the worker.
func (b systemCLIs) server(executor string, runner ports.ProcessRunner, probe ports.CLIExecutor, isolation *agentlauncher.Launcher, bind hostworker.LoginBinder, sessions string) func(context.Context, string, string) (ports.AgentServerSpec, func() error, error) {
	return func(ctx context.Context, principal, key string) (ports.AgentServerSpec, func() error, error) {
		var zero ports.AgentServerSpec
		if principal == "" || key == "" {
			return zero, nil, errors.New("assistant server: principal or session key is empty")
		}
		file, err := b.binary(ctx, executor, runner, probe)
		if err != nil {
			return zero, nil, err
		}
		if err := bind.VerifyLogin(ctx, principal); err != nil {
			return zero, nil, fmt.Errorf("assistant %s login: %w", executor, err)
		}
		tree := systemServerTree(sessions, principal, key)
		home := filepath.Join(tree, "home")
		turn := agentlauncher.NewTurnID()
		cli := filepath.Join(tree, "attempts", turn, "cli")
		journal := filepath.Join(tree, "journal")
		spec := ports.AgentServerSpec{Bin: file.Path, Dir: home, Principal: principal, LoginBind: executor, LauncherTurn: turn, ClientName: "breans-host", ClientVersion: buildRelease}
		env := []string{"LANG=C.UTF-8", "HOME=" + home}
		if executor == clisupport.Claude {
			// Keep the worker's settings, pipe and MCP configuration outside the writable HOME.
			spec.Dir = filepath.Join(tree, "live")
			spec.Executable = file
			if err := retireClaudeAttempts(ctx, bind, tree); err != nil {
				return zero, nil, err
			}
			spec.Journals = claudecli.JournalMounts(journal)
			env = append(env, "CLAUDE_CONFIG_DIR="+cli, "CLAUDE_CODE_SUBPROCESS_ENV_SCRUB=1")
		} else {
			spec.Journals = codexcli.JournalMounts(journal)
			spec.Settings = codexcli.AppServerSettings(home, []string{cli})
			env = append(env, "CODEX_HOME="+cli)
		}
		spec.Env = processenv.Normalize(env)
		for _, dir := range append([]string{home}, spec.Journals...) {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return zero, nil, err
			}
		}
		// The attempt folder holds what only this process needs (its caches and, for Claude, a seeded login): the thread is in the journal.
		// It goes with the process, because a session whose idle server closes starts a new attempt each time it comes back (IMPL-118).
		remove := func() error { return bind.CleanupRoot(context.WithoutCancel(ctx), turn, filepath.Dir(cli)) }
		if err := bind.PrepareCLIFolder(ctx, principal, executor, cli, []string{home}); err != nil {
			return zero, nil, errors.Join(fmt.Errorf("assistant %s cli folder: %w", executor, err), remove())
		}
		release := remove
		if executor == clisupport.Claude {
			args, cleanup, err := claudecli.AssistantSessionArgs(ctx, spec.Dir)
			if err != nil {
				return zero, nil, errors.Join(err, remove())
			}
			spec.Settings = args
			untrack, err := bind.(hostworker.ClaudeSeeder).SeedClaudeCopy(ctx, principal, tree, cli, 2*hostworker.ClaudeSelfRefreshWindow, true)
			if err != nil {
				return zero, nil, errors.Join(err, cleanup(), remove())
			}
			release = func() error { untrack(); return errors.Join(cleanup(), remove()) }
			// Claude creates no child until StartThread. PrepareWorkDir shares
			// the complete tree once the basis is confirmed and the cwd exists.
		} else if err := isolation.Share(home); err != nil {
			// Codex starts a process as soon as the server launches.
			return zero, nil, errors.Join(err, remove())
		}
		return spec, release, nil
	}
}

// The unit sees its session tree. Refuse a new login while any retired
// attempt is still there, including after a worker crash. The root launcher
// checks that both the attempt and its containing session are stopped.
func retireClaudeAttempts(ctx context.Context, bind hostworker.LoginBinder, tree string) error {
	dir := filepath.Join(tree, "attempts")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := bind.CleanupRoot(ctx, entry.Name(), filepath.Join(dir, entry.Name())); err != nil {
			return err
		}
	}
	return nil
}
