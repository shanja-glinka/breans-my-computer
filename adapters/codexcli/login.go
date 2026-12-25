package codexcli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/logincallback"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// LoginConfig configures browser login through the official App
// Server protocol (S07): initialize, `account/login/start` with the
// chatgpt flow, the loginId/authUrl answer and the
// `account/login/completed` notification. Nothing here talks to OpenAI
// directly; the pinned CLI owns the OAuth exchange and its token file.
type LoginConfig struct {
	// Principal is the principal whose login folder the candidate login runs in.
	Principal string
	Bin       string
	Sessions  ports.SessionRunner
	Runner    ports.ProcessRunner
	// Env is the base environment (PATH, locale). Unless OwnHome is set, CODEX_HOME and HOME are
	// added per call.
	Env   []string
	Grace time.Duration
	// OwnHome runs the login in the owner's own CLI home on a personal computer (IMPL-059 B10b):
	// CODEX_HOME and HOME are not set, so the CLI keeps the owner's login where it keeps it. When
	// it is false the home given to Login is required, so a shared principal can never log in
	// into another home.
	OwnHome bool
	// AllowedHosts are the provider hosts a verification URL may name; a URL
	// outside them never becomes a login link (SM-A11 step 4).
	AllowedHosts []string
	// Timeout bounds the whole browser login flow.
	Timeout time.Duration
}

// Login is the Codex login adapter. It serializes logins sharing its local callback listener.
type Login struct {
	cfg  LoginConfig
	gate chan struct{}
}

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
		cfg.AllowedHosts = []string{"auth.openai.com", "chatgpt.com", "platform.openai.com"}
	}
	return &Login{cfg: cfg, gate: make(chan struct{}, 1)}
}

// ErrProtocol reports an App Server answer this adapter does not
// understand: the flow fails closed instead of guessing.
var ErrProtocol = errors.New("codex app-server protocol unsupported")

// ProtocolError is the login failure of an App Server answer this adapter does not understand.
// It wraps [ErrProtocol] and names itself by method, so the app layer can tell it apart
// without importing this package.
type ProtocolError struct{ err error }

// Error returns the message of the wrapped failure.
func (e *ProtocolError) Error() string { return e.err.Error() }

// Unwrap returns the wrapped failure, so that errors.Is finds [ErrProtocol].
func (e *ProtocolError) Unwrap() error { return e.err }

// ProtocolUnsupported reports that the failure is an unsupported App Server protocol.
func (e *ProtocolError) ProtocolUnsupported() bool { return true }

type rpcMessage struct {
	ID     *int64          `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// startResult is the documented answer of account/login/start for the
// browser flow; field names follow S07 and are verified against the
// pinned version by the synthetic test.
type startResult struct {
	LoginID   string `json:"loginId"`
	AuthURL   string `json:"authUrl"`
	ExpiresAt *int64 `json:"expiresAt"`
}

type completedParams struct {
	LoginID string `json:"loginId"`
	Success bool   `json:"success"`
	Error   string `json:"error"`
}

// ParseStart decodes the browser challenge and checks its URL against
// the allowed provider hosts (SM-A11 step 4).
func ParseStart(raw json.RawMessage, allowed []string) (ports.LoginChallenge, string, error) {
	var out startResult
	if err := json.Unmarshal(raw, &out); err != nil || out.LoginID == "" || out.AuthURL == "" {
		return ports.LoginChallenge{}, "", ErrProtocol
	}
	u, err := url.Parse(out.AuthURL)
	if err != nil || u.Scheme != "https" || !allowedHost(u.Hostname(), allowed) || u.User != nil || u.Port() != "" || u.Fragment != "" {
		return ports.LoginChallenge{}, "", fmt.Errorf("%w: verification url outside allowed hosts", ErrProtocol)
	}
	if _, err := codexCallback(out.AuthURL); err != nil {
		return ports.LoginChallenge{}, "", ErrProtocol
	}
	challenge := ports.LoginChallenge{VerificationURL: out.AuthURL, NeedsInput: true, ExpiresAt: time.Now().Add(15 * time.Minute)}
	if out.ExpiresAt != nil && *out.ExpiresAt > 0 {
		challenge.ExpiresAt = time.Unix(*out.ExpiresAt, 0).UTC()
	}
	return challenge, out.LoginID, nil
}

func allowedHost(host string, allowed []string) bool {
	for _, a := range allowed {
		if strings.EqualFold(host, a) || strings.HasSuffix(strings.ToLower(host), "."+strings.ToLower(a)) {
			return true
		}
	}
	return false
}

// Login implements [ports.LoginFlow] with `codex app-server`. Unless OwnHome is
// set, it runs in the candidate CODEX_HOME given as home, which must not be
// empty; a personal computer runs in the owner's own CLI home. The operator
// completes browser login and pastes the full redirect URL, or the browser
// completes it alone; the CLI writes the credential when the provider
// confirms. Exit 0 alone is not proof: the result is verified only when
// the completed notification reported success.
func (l *Login) Login(ctx context.Context, home string, challenge func(ports.LoginChallenge), input <-chan string) (result ports.LoginResult, loginErr error) {
	ctx, cancel := context.WithTimeout(ctx, l.cfg.Timeout)
	defer cancel()
	select {
	case l.gate <- struct{}{}:
		defer func() { <-l.gate }()
	case <-ctx.Done():
		return ports.LoginResult{}, ctx.Err()
	}
	if !l.cfg.OwnHome && home == "" {
		return ports.LoginResult{}, errors.New("codex login home required")
	}
	bin, err := l.cfg.Runner.Resolve(l.cfg.Bin)
	if err != nil {
		return ports.LoginResult{}, errors.Join(ports.ErrNotStarted, err)
	}
	env := append([]string{}, l.cfg.Env...)
	if !l.cfg.OwnHome {
		env = append(env, "CODEX_HOME="+home, "HOME="+home)
	}
	session, err := l.cfg.Sessions.Start(ctx, ports.Process{Principal: l.cfg.Principal, Argv: []string{bin.Path, "app-server"}, Env: env, MaxOutput: 64 << 10, Grace: l.cfg.Grace})
	if err != nil {
		return ports.LoginResult{}, errors.Join(ports.ErrNotStarted, err)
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
		if errors.Is(loginErr, ErrProtocol) {
			loginErr = &ProtocolError{err: loginErr}
		}
	}()
	send := func(id int64, method string, params any) error {
		body := map[string]any{"method": method}
		if id > 0 {
			body["id"] = id
		}
		if params != nil {
			body["params"] = params
		}
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		return session.Write(string(raw))
	}
	if err := send(1, "initialize", map[string]any{"clientInfo": map[string]string{"name": "threads-hostworker", "version": "1.0"}}); err != nil {
		return ports.LoginResult{}, err
	}
	loginID := ""
	var expected *logincallback.Expected
	submitted := false
	for {
		select {
		case <-ctx.Done():
			if loginID != "" {
				_ = send(9, "account/login/cancel", map[string]string{"loginId": loginID})
			}
			return ports.LoginResult{}, ctx.Err()
		case raw, ok := <-input:
			if !ok {
				if loginID != "" {
					_ = send(9, "account/login/cancel", map[string]string{"loginId": loginID})
				}
				return ports.LoginResult{}, errors.New("login cancelled")
			}
			if submitted {
				// A second browser submission must not replay a consumed OAuth code
				// or cancel the pending CLI completion.
				continue
			}
			if err := forwardCallback(ctx, expected, raw); err != nil {
				return ports.LoginResult{}, err
			}
			submitted = true
		case line, ok := <-session.Lines():
			if !ok {
				return ports.LoginResult{}, fmt.Errorf("%w: app-server exited before completion", ErrProtocol)
			}
			var msg rpcMessage
			if json.Unmarshal([]byte(line), &msg) != nil {
				continue
			}
			if msg.Error != nil {
				return ports.LoginResult{}, fmt.Errorf("%w: request failed", ErrProtocol)
			}
			switch {
			case msg.ID != nil && *msg.ID == 1:
				if err := send(0, "initialized", nil); err != nil {
					return ports.LoginResult{}, err
				}
				if err := send(2, "account/login/start", map[string]any{"type": "chatgpt"}); err != nil {
					return ports.LoginResult{}, err
				}
			case msg.ID != nil && *msg.ID == 2:
				ch, id, err := ParseStart(msg.Result, l.cfg.AllowedHosts)
				if err != nil {
					return ports.LoginResult{}, err
				}
				loginID = id
				expected, _ = codexCallback(ch.VerificationURL)
				challenge(ch)
			case msg.Method == "account/login/completed":
				var done completedParams
				if json.Unmarshal(msg.Params, &done) != nil || (loginID == "" || done.LoginID != loginID) {
					continue
				}
				if !done.Success {
					return ports.LoginResult{}, errors.New("login failed")
				}
				return ports.LoginResult{Verified: true}, nil
			}
		}
	}
}

func codexCallback(authorization string) (*logincallback.Expected, error) {
	return logincallback.New(authorization, []string{"http://127.0.0.1:1455/auth/callback", "http://127.0.0.1:1457/auth/callback"})
}

func forwardCallback(ctx context.Context, expected *logincallback.Expected, raw string) error {
	target, _, _, err := expected.Parse(raw)
	if err != nil {
		return err
	}
	transport := &http.Transport{Proxy: nil, DisableKeepAlives: true}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), http.NoBody)
	if err != nil {
		return errors.New("login callback forwarding failed")
	}
	response, err := client.Do(request)
	if err != nil {
		return errors.New("login callback forwarding failed")
	}
	defer func() { _ = response.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
	// Pinned 0.159.2 saves the callback result on 302, but completes only
	// after its local /success handler exits. Follow that one exact endpoint;
	// hosted redirects and all other destinations remain untouched.
	if response.StatusCode < 200 || response.StatusCode >= 400 {
		return errors.New("login callback rejected")
	}
	if response.StatusCode >= 300 {
		success, err := url.Parse(response.Header.Get("Location"))
		if err != nil || success.Scheme != target.Scheme || success.Host != target.Host || success.User != nil || success.Fragment != "" || success.Opaque != "" || success.EscapedPath() != "/success" {
			return nil
		}
		// /success reads no authentication data. Its query holds the ID token
		// for the browser page, so do not copy it into the completion request.
		completion := &url.URL{Scheme: target.Scheme, Host: target.Host, Path: "/success"}
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, completion.String(), http.NoBody)
		if err != nil {
			return errors.New("login completion request failed")
		}
		completed, err := client.Do(request)
		if err != nil {
			return errors.New("login completion request failed")
		}
		defer func() { _ = completed.Body.Close() }()
		_, _ = io.Copy(io.Discard, io.LimitReader(completed.Body, 4096))
		if completed.StatusCode < 200 || completed.StatusCode >= 300 {
			return errors.New("login completion request rejected")
		}
	}
	return nil
}
