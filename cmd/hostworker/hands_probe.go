package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/providerlogins"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/claudecli"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/claudesession"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/codexappserver"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/codexcli"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksession"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/processenv"
)

type handsProbeKey struct {
	executor, digest, profile string
}

type handsProbeResult uint8

const (
	handsChecking handsProbeResult = iota + 1
	handsPassed
	handsRejected
)

type handsAnnouncement struct {
	binary string
	proof  handsProbeKey
}

type handsProbe struct {
	ctx                 context.Context //nolint:containedctx // The background proof uses the host's lifetime.
	runner              processRunner
	bins                systemCLIs
	logins              *hostworker.LoginRegistry
	root, home, desktop string
	env                 []string
	fake                bool
	log                 *slog.Logger

	mu        sync.Mutex
	passed    map[handsProbeKey]handsProbeResult
	announced map[string]handsAnnouncement
}

// newHandsProbe holds behavioral proofs only for the lifetime of this program.
func newHandsProbe(ctx context.Context, runner processRunner, bins systemCLIs, logins *hostworker.LoginRegistry, root, home, desktop string, env []string, fake bool, log *slog.Logger) *handsProbe {
	return &handsProbe{
		ctx: ctx, runner: runner, bins: bins, logins: logins, root: root, home: home, desktop: desktop, env: env, fake: fake, log: log,
		passed: map[handsProbeKey]handsProbeResult{}, announced: map[string]handsAnnouncement{},
	}
}

// handsKey identifies a CLI and the exact approval profile it is asked to run.
func handsKey(executor, digest string) handsProbeKey {
	profile := claudesession.HandsProfileDigest()
	if executor == clisupport.Codex {
		config := strings.Join(codexcli.AppServerHandsSettings("/"), "\x00")
		profile = fmt.Sprintf("%x", sha256.Sum256([]byte(config)))
	}
	return handsProbeKey{executor: executor, digest: digest, profile: profile}
}

// observe queues a proof for the binary in this executor's inventory.
func (p *handsProbe) observe(executor string, caps ports.Capabilities) {
	if p == nil {
		return
	}
	// A wrapper may be unchanged while its native package disappeared. Do not
	// let last inventory's proof stand in for a failed observation.
	p.mu.Lock()
	delete(p.announced, executor)
	p.mu.Unlock()
	if caps.BinaryDigest == "" || !clisupport.Hands(executor, caps.CLIVersion) {
		return
	}
	var login providerlogins.Login
	if p.logins != nil {
		var ok bool
		login, ok = p.logins.Routes().Announced(executor)
		if !ok {
			login, _ = p.logins.Routes().Default(executor)
		}
	}
	owned := login.ID != "" && login.Kind != providerlogins.KindDefault
	selected, bin, err := p.resolve(executor, login, owned)
	if err != nil || selected.Digest != caps.BinaryDigest {
		return
	}
	key := p.start(executor, bin)
	p.mu.Lock()
	p.announced[executor] = handsAnnouncement{binary: caps.BinaryDigest, proof: key}
	p.mu.Unlock()
}

// pending reports only unfinished proofs of binaries in the current inventory.
func (p *handsProbe) pending() bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, a := range p.announced {
		if p.passed[a.proof] == handsChecking {
			return true
		}
	}
	return false
}

// ready verifies the executor and the binary match the recorded proof.
func (p *handsProbe) ready(executor, digest string) bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	a, ok := p.announced[executor]
	return ok && a.binary == digest && p.passed[a.proof] == handsPassed
}

// invalidate withdraws the proof immediately and prevents a pending probe from restoring it.
func (p *handsProbe) invalidate(executor, digest string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.passed[handsKey(executor, digest)] = handsRejected
}

// start launches one probe per executable and profile, including rejected copies in its memory.
func (p *handsProbe) start(executor string, bin ports.Binary) handsProbeKey {
	key := handsKey(executor, bin.Digest)
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, known := p.passed[key]; known {
		return key
	}
	p.passed[key] = handsChecking
	if p.fake {
		p.passed[key] = handsPassed
	} else {
		go func() {
			result := handsPassed
			if err := p.prove(executor, bin); err != nil {
				p.log.WarnContext(p.ctx, "assistant native approval probe failed", slog.String("executor", executor), slog.Any("error", err))
				result = handsRejected
			}
			p.mu.Lock()
			if p.passed[key] == handsChecking {
				p.passed[key] = result
			}
			p.mu.Unlock()
		}()
	}
	return key
}

// prove exercises the provider without its real credentials or a model call.
func (p *handsProbe) prove(executor string, bin ports.Binary) error {
	ctx, cancel := context.WithTimeout(p.ctx, 60*time.Second)
	defer cancel()
	if err := p.checkVersion(ctx, executor, bin); err != nil {
		return err
	}
	switch executor {
	case clisupport.Claude:
		launcher, err := claudesession.NewLauncher(claudesession.Config{Sessions: p.runner, BeforeHandsSpawn: claudecli.AssistantHandsCheck})
		if err != nil {
			return err
		}
		return claudecli.ProbeHands(ctx, bin, "", p.searchPath(), launcher)
	case clisupport.Codex:
		launcher, err := codexappserver.NewLauncher(codexappserver.Config{Sessions: p.runner})
		if err != nil {
			return err
		}
		return codexcli.CheckAppServerHands(ctx, launcher, bin, p.searchPath())
	default:
		return errors.New("unknown assistant executor")
	}
}

// checkVersion tests the pinned native executable with no account environment.
func (p *handsProbe) checkVersion(ctx context.Context, executor string, bin ports.Binary) error {
	home, err := os.MkdirTemp("", "breans-hands-version-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(home) }()
	out, err := p.runner.Run(ctx, ports.Process{
		Executable: bin, WorkspaceCLI: bin, Argv: []string{bin.Path, "--version"}, Dir: home,
		Env: []string{"HOME=" + home, "XDG_CONFIG_HOME=" + home, "PATH=" + p.searchPath()}, MaxOutput: 4096,
	})
	if err != nil {
		return err
	}
	fields := strings.Fields(string(out))
	var version string
	switch {
	case executor == clisupport.Claude && len(fields) == 3 && fields[1] == "(Claude" && fields[2] == "Code)":
		version = fields[0]
	case executor == clisupport.Codex && len(fields) == 2 && fields[0] == "codex-cli":
		version = fields[1]
	}
	if !clisupport.Hands(executor, version) {
		return errors.New("CLI version is outside the native approval range")
	}
	if executor == clisupport.Codex && !codexPackageMatches(bin.Path, version) {
		return errCodexPackage
	}
	return nil
}

// searchPath is the PATH the program runs with. A CLI installed by npm is a script, and its interpreter is found only there.
func (p *handsProbe) searchPath() string {
	for _, kv := range slices.Backward(p.env) {
		if path, ok := strings.CutPrefix(kv, "PATH="); ok && path != "" {
			return path
		}
	}
	return "/usr/bin:/bin"
}

// resolve selects the login's binary. A Claude profile wrapper selects the login environment, never the hands process itself.
func (p *handsProbe) resolve(executor string, login providerlogins.Login, owned bool) (selected, bin ports.Binary, err error) {
	if p.fake {
		bin.Digest = "fake:" + executor
		return bin, bin, nil
	}
	path := p.bins.claude
	if executor == clisupport.Codex {
		path = p.bins.codex
	}
	if owned && p.logins != nil {
		path = p.logins.SnapshotPath(login)
	}
	if path == "" {
		return selected, bin, errors.New("assistant login has no executable")
	}
	selected, err = p.runner.Resolve(path)
	bin = selected
	if err == nil && executor == clisupport.Codex {
		bin, err = p.codexHandsBinary(selected)
	}
	if err == nil && executor == clisupport.Claude && selected.LauncherTarget != "" {
		bin, err = p.runner.Resolve(clisupport.Claude)
	}
	return selected, bin, err
}

// server builds a private, login-bound native approval process for a personal conversation.
func (p *handsProbe) server(_ context.Context, executor, principal string, login providerlogins.Login, owned bool) (ports.AgentServerSpec, func() error, error) {
	var spec ports.AgentServerSpec
	_, bin, err := p.resolve(executor, login, owned)
	if err != nil {
		return spec, nil, hostworker.ErrHandsUnavailable
	}
	key := p.start(executor, bin)
	p.mu.Lock()
	passed := p.passed[key]
	p.mu.Unlock()
	if passed != handsPassed {
		return spec, nil, hostworker.ErrHandsUnavailable
	}
	spec = ports.AgentServerSpec{Principal: principal, Bin: bin.Path, Executable: bin, ClientName: "breans-host", ClientVersion: buildRelease}
	if p.fake {
		spec.Dir, spec.RequireTurnAcknowledgment = p.home, true
		return spec, nil, nil
	}
	env, err := worksession.ComputerEnv(p.home, p.desktop, p.env)
	if err != nil {
		return spec, nil, err
	}
	spec.Env = env
	switch executor {
	case clisupport.Claude:
		spec.Dir = filepath.Join(p.root, "claude-hands")
		return spec, nil, os.MkdirAll(spec.Dir, 0o700)
	case clisupport.Codex:
		root := filepath.Join(p.root, "hands-codex")
		if owned {
			root = liveLoginHome(root, login.ID, login.Generation)
		}
		// A new computer has none yet, and the session would wait for it for ever.
		if err := os.MkdirAll(root, 0o700); err != nil {
			return spec, nil, err
		}
		home, _, release, err := codexcli.AppServerHome(root, env)
		if err != nil {
			return spec, nil, err
		}
		// Codex discovers shared skills under HOME even with a private CODEX_HOME.
		spec.Env = processenv.Normalize(append(slices.Clone(env), "CODEX_HOME="+home, "HOME="+home))
		spec.Settings, spec.Dir = codexcli.AppServerHandsSettings(p.home), p.home
		return spec, release, nil
	}
	return spec, nil, hostworker.ErrHandsUnavailable
}

// threadFiles resolves only the Claude journal and companion directory of one assistant thread.
func (p *handsProbe) threadFiles(_ hostworker.ThreadRef, id string) []string {
	env, err := worksession.ComputerEnv(p.home, p.desktop, p.env)
	if err != nil {
		return nil
	}
	return claudesession.ThreadFiles(env, p.home, id)
}
