package claudecli

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/logincallback"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// LoginConfig configures the official `claude auth login` flow (S08) in a
// candidate CLAUDE_CONFIG_DIR. The CLI prints a provider URL and, on a host
// without a browser, waits for a manual response. The operator pastes the
// provider authorization code, code#state, or complete redirect URL. The
// adapter binds the response to the challenge and forwards it to the CLI.
type LoginConfig struct {
	// Principal is the principal whose login folder the candidate login runs in.
	Principal string
	Bin       string
	Sessions  ports.SessionRunner
	Runner    ports.ProcessRunner
	Env       []string
	Grace     time.Duration
	// AllowedHosts bound the URL shown to the operator (SM-A11 step 4).
	AllowedHosts []string
	Timeout      time.Duration
}

// Login is the Claude login adapter.
type Login struct{ cfg LoginConfig }

var _ ports.LoginFlow = (*Login)(nil)

// NewLogin builds the adapter.
func NewLogin(cfg LoginConfig) *Login {
	if cfg.Grace <= 0 {
		cfg.Grace = 2 * time.Second
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 10 * time.Minute
	}
	if len(cfg.AllowedHosts) == 0 {
		cfg.AllowedHosts = []string{"claude.com", "claude.ai", "anthropic.com", "console.anthropic.com"}
	}
	return &Login{cfg}
}

var (
	urlRe  = regexp.MustCompile(`https://[^\s"'<>]+`)
	ansiRe = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[\x40-\x7e]`) //nolint:gocritic // CSI parameter and final byte ranges of ECMA-48
)

// ParseChallenge finds the login URL of one printed line; an URL outside
// the allowed hosts or without the pinned redirect and state is ignored.
// NeedsInput requests the provider response. Printed ANSI output is stripped,
// never interpreted.
func ParseChallenge(line string, allowed []string) (ports.LoginChallenge, bool) {
	clean := ansiRe.ReplaceAllString(line, "")
	match := urlRe.FindString(clean)
	if match == "" {
		return ports.LoginChallenge{}, false
	}
	u, err := url.Parse(strings.TrimRight(match, ".,)"))
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || u.Fragment != "" {
		return ports.LoginChallenge{}, false
	}
	host := strings.ToLower(u.Hostname())
	ok := false
	for _, a := range allowed {
		if host == strings.ToLower(a) || strings.HasSuffix(host, "."+strings.ToLower(a)) {
			ok = true
		}
	}
	if !ok {
		return ports.LoginChallenge{}, false
	}
	if _, err := claudeCallback(u.String()); err != nil {
		return ports.LoginChallenge{}, false
	}
	return ports.LoginChallenge{VerificationURL: u.String(), ExpiresAt: time.Now().Add(10 * time.Minute), NeedsInput: true}, true
}

func claudeCallback(authorization string) (*logincallback.Expected, error) {
	return logincallback.New(authorization, []string{"https://platform.claude.com/oauth/code/callback", "https://console.anthropic.com/oauth/code/callback"})
}

// Login implements [ports.LoginFlow]. The flow is verified only by
// `claude auth status` in the same candidate directory after the CLI exits
// (SM-A11 step 6); exit 0 of the login command alone is not enough.
func (l *Login) Login(ctx context.Context, home string, challenge func(ports.LoginChallenge), input <-chan string) (result ports.LoginResult, loginErr error) {
	if clisupport.IsClaudeWorkExecutable(l.cfg.Bin) {
		return ports.LoginResult{}, &LoginError{class: "not_started", cause: errors.Join(ports.ErrNotStarted, errors.New("claude-work must be signed in through its own profile"))}
	}
	bin, err := l.cfg.Runner.Resolve(l.cfg.Bin)
	if err != nil {
		return ports.LoginResult{}, &LoginError{class: "not_started", cause: errors.Join(ports.ErrNotStarted, err)}
	}
	ctx, cancel := context.WithTimeout(ctx, l.cfg.Timeout)
	defer cancel()
	env := append(append([]string{}, l.cfg.Env...), "CLAUDE_CONFIG_DIR="+home, "HOME="+home)
	session, err := l.cfg.Sessions.Start(ctx, ports.Process{Executable: bin, Principal: l.cfg.Principal, Argv: []string{bin.Path, "auth", "login"}, Env: env, MaxOutput: 64 << 10, Grace: l.cfg.Grace})
	if err != nil {
		return ports.LoginResult{}, &LoginError{class: "not_started", cause: errors.Join(ports.ErrNotStarted, err)}
	}
	defer func() {
		session.Kill()
		if finalizer, ok := session.(ports.SessionFinalizer); ok {
			if err := finalizer.Finalize(); err != nil {
				result = ports.LoginResult{}
				// The finalizer error names the launcher unit whose stop is not proven.
				loginErr = errors.Join(loginErr, err, ports.ErrCredentialRecovery)
			}
		}
	}()
	shown := false
	var expected *logincallback.Expected
	expectedState := ""
	submitted := false
	lines := session.Lines()
	for lines != nil {
		select {
		case <-ctx.Done():
			return ports.LoginResult{}, ctx.Err()
		case raw, ok := <-input:
			if !ok {
				return ports.LoginResult{}, errors.New("login cancelled")
			}
			if submitted {
				// The CLI may still be exchanging the first response. A repeated
				// submission must neither replay the code nor cancel that exchange.
				continue
			}
			response, err := claudeManualResponse(expected, expectedState, raw)
			if err != nil {
				return ports.LoginResult{}, err
			}
			if err := session.Write(response); err != nil {
				return ports.LoginResult{}, &LoginError{class: "login_response_delivery_failed"}
			}
			submitted = true
		case line, ok := <-lines:
			if !ok {
				lines = nil
				continue
			}
			if ch, found := ParseChallenge(line, l.cfg.AllowedHosts); found && !shown {
				shown = true
				expected, _ = claudeCallback(ch.VerificationURL)
				authorization, _ := url.Parse(ch.VerificationURL)
				expectedState = authorization.Query().Get("state")
				challenge(ch)
			}
		}
	}
	if err := session.Wait(); err != nil {
		return ports.LoginResult{}, cliWaitFailure(err)
	}
	out, err := l.cfg.Runner.Run(ctx, ports.Process{Executable: bin, Principal: l.cfg.Principal, Argv: []string{bin.Path, "auth", "status"}, Env: env, MaxOutput: 64 << 10, Grace: l.cfg.Grace})
	if errors.Is(err, ports.ErrCredentialRecovery) {
		return ports.LoginResult{}, err
	}
	if err != nil {
		return ports.LoginResult{Verified: false}, nil //nolint:nilerr // the credential may be present while status is unavailable: present, not verified
	}
	// Claude 2.1.285 emits JSON by default. Only its explicit loggedIn
	// boolean confirms the candidate; human-readable text is not evidence.
	var status struct {
		LoggedIn bool `json:"loggedIn"`
	}
	if err := json.Unmarshal(out, &status); err != nil {
		return ports.LoginResult{Verified: false}, nil
	}
	return ports.LoginResult{Verified: status.LoggedIn}, nil
}

// LoginError is a provider login failure with a fixed class. Its message and
// LoginFailure never carry the pasted response, the challenge URL or CLI
// output: stderr is reduced to one hint from a closed set ([loginHint]).
type LoginError struct {
	class    string
	exitCode int
	hint     string
	cause    error
}

// Error names only the failure class.
func (e *LoginError) Error() string { return "claude login failed: " + e.class }

// Unwrap keeps the underlying cause for errors.Is and errors.As.
func (e *LoginError) Unwrap() error { return e.cause }

// LoginFailure reports the class, the CLI exit status (0 unless the class is
// cli_exit) and the stderr hint, for operator logs only.
func (e *LoginError) LoginFailure() (class string, exitCode int, hint string) {
	return e.class, e.exitCode, e.hint
}

// cliWaitFailure classifies a failed `claude auth login` exit. Only the exit
// status and a hint from a closed set are kept; stderr itself is dropped.
func cliWaitFailure(err error) error {
	var exit interface {
		StderrTail() string
		Safe() string
	}
	if !errors.As(err, &exit) {
		return &LoginError{class: "cli_wait_failed", cause: err}
	}
	code, _ := strconv.Atoi(strings.TrimPrefix(exit.Safe(), "process_exit_"))
	return &LoginError{class: "cli_exit", exitCode: code, hint: loginHint(exit.StderrTail()), cause: err}
}

// loginHint reduces stderr to one hint from a closed set, "other" when
// stderr names none of its markers and "" when it is empty. The first match
// wins. The hint is a fixed word, so no CLI text, code, token, cookie or
// address reaches the log however the CLI formats it (OBSERVABILITY: closed
// projection).
func loginHint(stderr string) string {
	clean := strings.ToLower(ansiRe.ReplaceAllString(stderr, ""))
	if strings.TrimSpace(clean) == "" {
		return ""
	}
	hints := []struct {
		hint    string
		markers []string
	}{
		{"state_mismatch", []string{"state mismatch", "invalid state", "state does not match"}},
		{"invalid_grant", []string{"invalid_grant", "invalid code", "invalid authorization code", "code expired", "expired"}},
		{"rate_limited", []string{"rate limit", "too many requests", "429"}},
		{"unauthorized", []string{"unauthorized", "forbidden", "401", "403"}},
		{"network", []string{"econnrefused", "econnreset", "enotfound", "etimedout", "timed out", "timeout", "network", "socket", "dns"}},
		{"provider_error", []string{"500", "502", "503", "504", "internal server error", "service unavailable"}},
	}
	for _, h := range hints {
		for _, m := range h.markers {
			if strings.Contains(clean, m) {
				return h.hint
			}
		}
	}
	return "other"
}

// The pinned CLI requires code#state on stdin, even when the provider page
// shows only the code. The CLI owns the exchange and its PKCE verifier;
// this adapter checks any supplied state and never exchanges tokens itself.
func claudeManualResponse(expected *logincallback.Expected, expectedState, raw string) (string, error) {
	// Outer whitespace and line breaks come from pasting; inner spaces or
	// control characters are never part of a code, a state or a URL.
	raw = strings.TrimSpace(raw)
	invalid := &LoginError{class: "invalid_login_response"}
	if expected == nil || expectedState == "" || raw == "" || len(raw) > 4096 || strings.IndexFunc(raw, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) >= 0 {
		return "", invalid
	}
	if strings.Contains(raw, "://") {
		_, code, state, err := expected.Parse(raw)
		if err != nil {
			return "", invalid
		}
		return code + "#" + state, nil
	}
	code, state, hasState := strings.Cut(raw, "#")
	if code == "" || (hasState && state != expectedState) {
		return "", invalid
	}
	return code + "#" + expectedState, nil
}
