package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/agentlauncher"
	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/opsprobe"
	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/processhost"
	"github.com/shanja-glinka/agent-threads/services/main/internal/app/hostworker"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// claudeCheckFetcher is the Claude read of the principal checks (IMPL-059 B12, D-92 item 9): the
// access token of the host-held login goes to the provider's usage endpoint and nowhere else, with
// no CLI and no refresh token, through the one owner [opsprobe.ReadClaudeUsage]. The status of the
// answer is kept, because a refusal (401, 403) and a failure are different findings.
func claudeCheckFetcher() hostworker.ClaudeUsageFetcher {
	return claudeCheckFetcherOver(opsprobe.NewClaudeUsageClient())
}

// claudeCheckFetcherOver is [claudeCheckFetcher] over the given usage client (tests fake the network).
func claudeCheckFetcherOver(client *http.Client) hostworker.ClaudeUsageFetcher {
	return hostworker.NewClaudeFetcher(func(ctx context.Context, accessToken string) (int, json.RawMessage, error) {
		status, windows, err := opsprobe.ReadClaudeUsage(ctx, client, accessToken)
		if err != nil {
			return 0, nil, err
		}
		raw, err := json.Marshal(windows)
		if err != nil {
			return 0, nil, fmt.Errorf("claude usage windows: %w", err)
		}
		return status, raw, nil
	})
}

// usageProbe runs the Codex quota probe as a turn of the root launcher (IMPL-058, D-92 item 9). It
// is the cycle a provider turn takes: the probe runs, and only then does the completion proof
// return. The probe answers for both providers; the quota keeps the entry of the provider it
// probed. The Claude quota is not probed (no CLI runs for it): [claudeCheckFetcher] reads it.
//
// A Codex probe runs in a root of
// its own, SESSIONS/probe-<turn>, with a CLI folder inside it and the principal's login
// as the one bound file (IMPL-059 B2b): the folder is made by the launcher and seeded, and the
// root is removed, through the launcher, after a run whose end is proven. The substitution check
// is not made here: [hostworker.Quota] makes it before it holds the principal's folder, because
// the probe runs under that hold and the check clears a substituted login under the exclusive
// lock. A probe whose end the launcher cannot prove leaves its root, because its unit may still
// run; the startup sweep removes it after the stop is proven.
func usageProbe(isolation *agentlauncher.Launcher, login hostworker.LoginBinder, log *slog.Logger) func(context.Context, string, string, string) ([]byte, error) {
	return func(ctx context.Context, principal, providerID, _ string) ([]byte, error) {
		if providerID != "codex" {
			return nil, errors.New("quota probe: only the Codex quota is probed")
		}
		cfg := processhost.Config{Grace: 2 * time.Second, MaxOutput: 64 << 10, MaxRSSKB: 512 << 10}
		return codexProbe(ctx, isolation, login, log, cfg, principal)
	}
}

// codexProbe is the Codex probe in its own root. Nothing is started without the login bind.
func codexProbe(ctx context.Context, isolation *agentlauncher.Launcher, login hostworker.LoginBinder, log *slog.Logger, cfg processhost.Config, principal string) ([]byte, error) {
	if login == nil {
		return nil, errors.New("quota probe: the login bind is unavailable")
	}
	turn := agentlauncher.NewTurnID()
	root := isolation.ProbeRoot(turn)
	home := filepath.Join(root, "home")
	cli := filepath.Join(home, ".codex")
	// removeRoot removes the probe root once the unit of the probe is proven gone (or never ran).
	removeRoot := func() {
		if err := isolation.CleanupRoot(context.WithoutCancel(ctx), turn, root); err != nil && log != nil {
			log.WarnContext(ctx, "probe root not removed", slog.String(hostworker.EventKey, hostworker.EventAttemptRootNotRemoved), slog.String("reason", "cleanup_root_failed"))
		}
	}
	if err := login.PrepareCLIFolder(ctx, principal, "codex", cli, nil); err != nil {
		removeRoot()
		return nil, err
	}
	// The probe root is named after the unit, so the unit id is chosen here (LauncherTurn).
	p := ports.Process{
		Principal: principal, LoginBind: "codex", LauncherTurn: turn,
		Argv: []string{agentlauncher.UsageProbe, "--codex-home", cli},
		Env:  []string{"HOME=" + home, "LANG=C.UTF-8", "CODEX_HOME=" + cli},
	}
	out, err := isolatedRun(ctx, isolation, cfg, p)
	if !errors.Is(err, ports.ErrCredentialRecovery) {
		removeRoot()
	}
	return out, err
}
