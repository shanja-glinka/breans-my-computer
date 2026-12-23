package claudecli

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// goos is the system the adapter runs on; tests set it.
var goos = runtime.GOOS //nolint:gochecknoglobals // a seam of the tests, never written otherwise

// loginInFlight holds one check at a time: a read stuck on a hung folder keeps its slot, and later checks answer unchecked
// at once instead of starting more reads behind it.
var loginInFlight = make(chan struct{}, 1) //nolint:gochecknoglobals // the one slot of the sign-in check of the process, never replaced

// loginCheckTimeout bounds the file read of one sign-in check; a slower folder is unchecked, not «no sign-in».
const loginCheckTimeout = time.Second

// LoginState implements [ports.LoginChecker] without starting the CLI or calling a model (IMPL-077 G11, D-165 item 2): a
// token in the environment is a sign-in; otherwise the credentials file in CLAUDE_CONFIG_DIR (or ~/.claude). On macOS the
// CLI keeps its sign-in in the Keychain, which is never read: a missing file is unchecked there, not «no sign-in». An
// unreadable folder or a read that does not finish in time is unchecked too. A platform host checks nothing.
func (e *Executor) LoginState(ctx context.Context) string {
	if !e.cfg.OwnLogin {
		return ""
	}
	env := map[string]string{}
	for _, kv := range e.cfg.Env {
		if name, value, ok := strings.Cut(kv, "="); ok {
			env[name] = value
		}
	}
	if env["ANTHROPIC_API_KEY"] != "" || env["CLAUDE_CODE_OAUTH_TOKEN"] != "" || env["ANTHROPIC_AUTH_TOKEN"] != "" {
		return ports.LoginPresent
	}
	dir := env["CLAUDE_CONFIG_DIR"]
	if dir == "" && env["HOME"] != "" {
		dir = filepath.Join(env["HOME"], ".claude")
	}
	if dir == "" {
		return ports.LoginUnchecked
	}
	select {
	case loginInFlight <- struct{}{}:
	default:
		return ports.LoginUnchecked
	}
	ctx, cancel := context.WithTimeout(ctx, loginCheckTimeout)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		defer func() { <-loginInFlight }()
		_, err := os.Stat(filepath.Join(dir, ".credentials.json"))
		done <- err
	}()
	select {
	case err := <-done:
		switch {
		case err == nil:
			return ports.LoginPresent
		case os.IsNotExist(err) && goos != "darwin":
			return ports.LoginMissing
		default:
			return ports.LoginUnchecked
		}
	case <-ctx.Done():
		return ports.LoginUnchecked
	}
}
