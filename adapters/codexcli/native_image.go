package codexcli

import (
	"context"
	"errors"
	"path/filepath"
	"strings"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/processenv"
)

var _ ports.NativeImageExecutor = (*Executor)(nil)

// GenerateNativeImage uses the Work turn's verified personal Codex login without any model-visible workspace or extra provider key.
func (e *Executor) GenerateNativeImage(ctx context.Context, turn ports.Turn, prompt string) (_ ports.TurnResult, err error) {
	if !e.cfg.OwnLogin || turn.LoginBind != "" || turn.ProviderAPIKey != "" || prompt == "" {
		return ports.TurnResult{}, errors.New("native Codex image generation requires the selected ChatGPT login")
	}
	if e.cfg.NativeImages == nil {
		return ports.TurnResult{}, errors.New("native Codex image runner is unavailable")
	}
	bin, err := e.cfg.Runner.Resolve(e.cfg.Bin)
	if err != nil {
		return ports.TurnResult{}, err
	}
	if turn.WorkspaceProbeDigest != "" && bin.Digest != turn.WorkspaceProbeDigest {
		return ports.TurnResult{}, errors.New("native image executable changed after Work admission")
	}
	env := e.env(ports.Turn{Env: turn.Env})
	if launchesWithAPIKey(env) {
		return ports.TurnResult{}, errors.New("native Codex image generation is unavailable for the selected API key")
	}
	home, err := prepareBatchHome(turn.Home, env)
	if err != nil {
		return ports.TurnResult{}, err
	}
	defer func() { err = errors.Join(err, home.close()) }()
	settings := append([]string(nil), e.cfg.Overrides...)
	settings = append(settings, AppServerSettings(home.path, []string{home.sourceHome, home.sourceAlias})...)
	return e.cfg.NativeImages(ctx, ports.AgentServerSpec{
		Bin: bin.Path, Executable: bin, Dir: filepath.Clean(home.path), Principal: turn.Principal,
		Env: processenv.Normalize(append(env, "CODEX_HOME="+home.path)), Settings: settings,
	}, turn.Model, turn.Effort, prompt)
}

func launchesWithAPIKey(env []string) bool {
	for _, entry := range env {
		key, value, ok := strings.Cut(entry, "=")
		if ok && value != "" && (key == "OPENAI_API_KEY" || key == "CODEX_API_KEY") {
			return true
		}
	}
	return false
}
