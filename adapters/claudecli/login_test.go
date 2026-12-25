package claudecli

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// SM-45/47: the printed URL is taken only from an allowed provider host,
// ANSI sequences are stripped and never interpreted.
func TestParseChallengeFiltersHostsAndAnsi(t *testing.T) {
	t.Parallel()
	allowed := []string{"claude.ai", "anthropic.com"}
	ch, ok := ParseChallenge("\x1b[1mOpen\x1b[0m https://claude.ai/oauth/authorize?code=true&state=abc&redirect_uri=https%3A%2F%2Fplatform.claude.com%2Foauth%2Fcode%2Fcallback to sign in.", allowed)
	if !ok || ch.VerificationURL != "https://claude.ai/oauth/authorize?code=true&state=abc&redirect_uri=https%3A%2F%2Fplatform.claude.com%2Foauth%2Fcode%2Fcallback" || !ch.NeedsInput {
		t.Fatalf("challenge %+v ok=%v", ch, ok)
	}
	for _, line := range []string{"visit https://evil.invalid/login now", "http://claude.ai/insecure", "no url here"} {
		if _, ok := ParseChallenge(line, allowed); ok {
			t.Fatalf("%q must not become a login link", line)
		}
	}
}

// SM-A11: successful login exit alone does not verify a candidate. Only
// the pinned CLI's JSON status in that same directory can confirm it.
func TestLoginVerifiesCandidateFromJSONStatus(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		output   string
		runErr   error
		verified bool
	}{
		{name: "logged in", output: `{"loggedIn":true,"authMethod":"claude.ai","apiProvider":"firstParty"}`, verified: true},
		{name: "logged out", output: `{"loggedIn":false,"authMethod":"none"}`},
		{name: "misleading message", output: `{"loggedIn":false,"message":"authenticated; logged in"}`},
		{name: "unauthenticated text", output: `unauthenticated`},
		{name: "logged out text", output: `not logged in`},
		{name: "malformed JSON", output: `{"loggedIn":true`},
		{name: "string instead of boolean", output: `{"loggedIn":"true"}`},
		{name: "missing loggedIn", output: `{"authMethod":"claude.ai","message":"authenticated"}`},
		{name: "null loggedIn", output: `{"loggedIn":null}`},
		{name: "null document", output: `null`},
		{name: "trailing text", output: `{"loggedIn":true} authenticated`},
		{name: "status command failure", output: `{"loggedIn":true}`, runErr: errors.New("status failed")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runner := &loginStatusRunner{output: []byte(tc.output), err: tc.runErr}
			login := NewLogin(LoginConfig{Bin: "claude", Runner: runner, Sessions: runner})
			candidate := t.TempDir()
			result, err := login.Login(context.Background(), candidate, func(ports.LoginChallenge) {}, nil)
			if err != nil || result.Verified != tc.verified {
				t.Fatalf("Login() = %+v, %v; want Verified=%v", result, err, tc.verified)
			}
			if !slices.Equal(runner.status.Argv, []string{"/bin/claude", "auth", "status"}) {
				t.Fatalf("unexpected status command: %v", runner.status.Argv)
			}
			for _, process := range []ports.Process{runner.login, runner.status} {
				if !slices.Contains(process.Env, "CLAUDE_CONFIG_DIR="+candidate) || !slices.Contains(process.Env, "HOME="+candidate) {
					t.Fatalf("command does not use candidate context: %v", process.Env)
				}
			}
		})
	}
}

type loginStatusRunner struct {
	session ports.Session
	output  []byte
	err     error
	login   ports.Process
	status  ports.Process
}

func (r *loginStatusRunner) Resolve(string) (ports.Binary, error) {
	return ports.Binary{Path: "/bin/claude"}, nil
}

func (r *loginStatusRunner) Run(_ context.Context, process ports.Process) ([]byte, error) {
	r.status = process
	return r.output, r.err
}

func (r *loginStatusRunner) Start(_ context.Context, process ports.Process) (ports.Session, error) {
	r.login = process
	if r.session != nil {
		return r.session, nil
	}
	return completedLoginSession{}, nil
}

type completedLoginSession struct{}

func (completedLoginSession) Lines() <-chan string {
	lines := make(chan string)
	close(lines)
	return lines
}

func (completedLoginSession) Write(string) error { return nil }
func (completedLoginSession) Wait() error        { return nil }
func (completedLoginSession) Kill()              {}

func TestLoginConsumesBoundProviderResponse(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, callback string
		valid          bool
	}{
		{"bound", "https://platform.claude.com/oauth/code/callback?code=secret&state=bound", true},
		{"wrong state", "https://platform.claude.com/oauth/code/callback?code=secret&state=other", false},
		{"wrong host", "https://evil.example/oauth/code/callback?code=secret&state=bound", false},
		{"wrong path", "https://platform.claude.com/other?code=secret&state=bound", false},
		{"wrong port", "https://platform.claude.com:443/oauth/code/callback?code=secret&state=bound", false},
		{"plain code", "secret", true},
		{"code and state", "secret#bound", true},
		{"wrong supplied state", "secret#other", false},
		{"missing supplied state", "secret#", false},
		{"missing code", "#bound", false},
		{"multiple state separators", "secret#bound#other", false},
		{"empty", "", false},
		{"line injection", "secret\r\nnext", false},
		{"control", "secret\x00", false},
		{"whitespace", "secret value", false},
		{"oversize", strings.Repeat("a", 4097), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			session := &callbackSession{lines: make(chan string, 1)}
			session.lines <- "https://claude.com/oauth/authorize?state=bound&redirect_uri=https%3A%2F%2Fplatform.claude.com%2Foauth%2Fcode%2Fcallback"
			runner := &loginStatusRunner{output: []byte(`{"loggedIn":true}`), session: session}
			login := NewLogin(LoginConfig{Runner: runner, Sessions: runner})
			input := make(chan string, 1)
			result, err := login.Login(context.Background(), t.TempDir(), func(ports.LoginChallenge) { input <- tc.callback }, input)
			if tc.valid {
				if err != nil || !result.Verified || session.written != "secret#bound" {
					t.Fatalf("result=%+v err=%v response=%q", result, err, session.written)
				}
			} else {
				if err == nil || result.Verified || session.written != "" || strings.Contains(err.Error(), "secret") {
					t.Fatalf("invalid input accepted/leaked: %+v %v", result, err)
				}
			}
			if !session.killed {
				t.Fatal("login process left running")
			}
		})
	}
}

func TestLoginCancellationCleansUpClaudeSession(t *testing.T) {
	t.Parallel()
	session := &callbackSession{lines: make(chan string)}
	runner := &loginStatusRunner{session: session}
	login := NewLogin(LoginConfig{Runner: runner, Sessions: runner})
	input := make(chan string)
	close(input)
	if result, err := login.Login(context.Background(), t.TempDir(), func(ports.LoginChallenge) {}, input); err == nil || result.Verified || !session.killed {
		t.Fatalf("cancel: %+v %v", result, err)
	}
}

type callbackSession struct {
	lines   chan string
	written string
	killed  bool
}

func (s *callbackSession) Lines() <-chan string     { return s.lines }
func (s *callbackSession) Write(value string) error { s.written = value; close(s.lines); return nil }
func (s *callbackSession) Wait() error              { return nil }
func (s *callbackSession) Kill()                    { s.killed = true }

func TestManualResponseRequiresExistingChallenge(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"secret", "secret#bound", "https://platform.claude.com/oauth/code/callback?code=secret&state=bound"} {
		if response, err := claudeManualResponse(nil, "", raw); err == nil || response != "" || strings.Contains(err.Error(), "secret") {
			t.Fatalf("response without challenge accepted: %q %v", response, err)
		}
	}
}

func TestDuplicateResponseDoesNotReplayOrAbortClaudeLogin(t *testing.T) {
	t.Parallel()
	session := &pendingCallbackSession{lines: make(chan string, 1)}
	session.lines <- "https://claude.com/oauth/authorize?state=bound&redirect_uri=https%3A%2F%2Fplatform.claude.com%2Foauth%2Fcode%2Fcallback"
	runner := &loginStatusRunner{output: []byte(`{"loggedIn":true}`), session: session}
	login := NewLogin(LoginConfig{Runner: runner, Sessions: runner, Timeout: time.Second})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	input := make(chan string)
	submitted := make(chan struct{})
	result, err := login.Login(ctx, t.TempDir(), func(ports.LoginChallenge) {
		go func() {
			defer close(submitted)
			for range 2 {
				select {
				case input <- "secret#bound":
				case <-ctx.Done():
					return
				}
			}
			// CLI completion is withheld until the duplicate input was consumed.
			close(session.lines)
		}()
	}, input)
	cancel()
	<-submitted
	if err != nil || !result.Verified {
		t.Fatalf("duplicate aborted pending login: %+v %v", result, err)
	}
	if session.writes != 1 || session.written != "secret#bound" {
		t.Fatalf("response replayed: writes=%d", session.writes)
	}
	if !session.killed {
		t.Fatal("process not cleaned up")
	}
}

type pendingCallbackSession struct {
	lines   chan string
	writes  int
	written string
	killed  bool
}

func (s *pendingCallbackSession) Lines() <-chan string     { return s.lines }
func (s *pendingCallbackSession) Write(value string) error { s.writes++; s.written = value; return nil }
func (s *pendingCallbackSession) Wait() error              { return nil }
func (s *pendingCallbackSession) Kill()                    { s.killed = true }

type unknownCleanupSession struct{ completedLoginSession }

func (unknownCleanupSession) Finalize() error { return ports.ErrCredentialRecovery }

func TestLoginDoesNotVerifyWhenDeferredCleanupIsUnknown(t *testing.T) {
	t.Parallel()
	runner := &loginStatusRunner{session: unknownCleanupSession{}, output: []byte(`{"loggedIn":true}`)}
	login := NewLogin(LoginConfig{Bin: "claude", Runner: runner, Sessions: runner})
	result, err := login.Login(context.Background(), t.TempDir(), func(ports.LoginChallenge) {}, nil)
	if result.Verified || !errors.Is(err, ports.ErrCredentialRecovery) {
		t.Fatalf("unproven cleanup became verified: %+v %v", result, err)
	}
}

func TestLoginPreservesUnknownStatusCommandCleanup(t *testing.T) {
	t.Parallel()
	runner := &loginStatusRunner{session: completedLoginSession{}, err: errors.Join(errors.New("status failed"), ports.ErrCredentialRecovery)}
	login := NewLogin(LoginConfig{Bin: "claude", Runner: runner, Sessions: runner})
	result, err := login.Login(context.Background(), t.TempDir(), func(ports.LoginChallenge) {}, nil)
	if result.Verified || !errors.Is(err, ports.ErrCredentialRecovery) {
		t.Fatalf("status process cleanup hidden: %+v %v", result, err)
	}
}

// A pasted response may carry outer whitespace and line breaks; inner spaces
// and control characters remain invalid.
func TestManualResponseTrimsOuterWhitespace(t *testing.T) {
	t.Parallel()
	expected, err := claudeCallback("https://claude.com/oauth/authorize?state=bound&redirect_uri=https%3A%2F%2Fplatform.claude.com%2Foauth%2Fcode%2Fcallback")
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{" secret\n", "\r\nsecret#bound\r\n", "\tsecret#bound \t", " https://platform.claude.com/oauth/code/callback?code=secret&state=bound\n"} {
		if response, err := claudeManualResponse(expected, "bound", raw); err != nil || response != "secret#bound" {
			t.Fatalf("%q: response %q, err %v", raw, response, err)
		}
	}
	for _, raw := range []string{"sec ret", "secret\nnext", " \n ", "secret #bound", "https://platform.claude.com/oauth/code/callback?code=sec ret&state=bound"} {
		if response, err := claudeManualResponse(expected, "bound", raw); err == nil || response != "" {
			t.Fatalf("%q accepted: %q %v", raw, response, err)
		}
	}
}

// A rejected response is classed for operators and names no input.
func TestManualResponseRejectionIsClassedWithoutInput(t *testing.T) {
	t.Parallel()
	expected, err := claudeCallback("https://claude.com/oauth/authorize?state=bound&redirect_uri=https%3A%2F%2Fplatform.claude.com%2Foauth%2Fcode%2Fcallback")
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{"sec ret#bound", "secret\nnext"} {
		_, err := claudeManualResponse(expected, "bound", raw)
		var failure interface {
			LoginFailure() (string, int, string)
		}
		if !errors.As(err, &failure) {
			t.Fatalf("%q: unclassified error %v", raw, err)
		}
		if class, _, _ := failure.LoginFailure(); class != "invalid_login_response" || strings.Contains(err.Error(), "sec") {
			t.Fatalf("%q: class %q, error %v", raw, class, err)
		}
	}
}

// exitStatusError mimics the process host's exit error: a numeric status and
// the end of stderr for operator logs only.
type exitStatusError struct{ tail string }

func (exitStatusError) Error() string        { return "process failed: process exited with code 1" }
func (exitStatusError) Safe() string         { return "process_exit_1" }
func (e exitStatusError) StderrTail() string { return e.tail }

// failingWaitSession exits with err once the response has been written.
type failingWaitSession struct {
	*callbackSession
	err error
}

func (s failingWaitSession) Wait() error { return s.err }

// A failed CLI exit keeps its status and a fixed hint; nothing of stderr, the
// pasted response or the URLs survives.
func TestLoginExitKeepsOnlyAHint(t *testing.T) {
	t.Parallel()
	tail := "Error: exchange failed https://claude.ai/oauth/token?code=secret&state=bound token=ABCDEFGHIJKLMNOPQRSTUV0123456789 secret#bound invalid_grant\x1b[31m done"
	session := failingWaitSession{callbackSession: &callbackSession{lines: make(chan string, 1)}, err: exitStatusError{tail: tail}}
	session.lines <- "https://claude.com/oauth/authorize?state=bound&redirect_uri=https%3A%2F%2Fplatform.claude.com%2Foauth%2Fcode%2Fcallback"
	runner := &loginStatusRunner{output: []byte(`{"loggedIn":true}`), session: session}
	login := NewLogin(LoginConfig{Runner: runner, Sessions: runner})
	input := make(chan string, 1)
	_, err := login.Login(context.Background(), t.TempDir(), func(ports.LoginChallenge) { input <- "secret#bound" }, input)
	var failure interface {
		LoginFailure() (string, int, string)
	}
	if !errors.As(err, &failure) {
		t.Fatalf("unclassified error %v", err)
	}
	class, code, hint := failure.LoginFailure()
	if class != "cli_exit" || code != 1 || hint != "invalid_grant" || strings.Contains(err.Error(), "secret") {
		t.Fatalf("class %q code %d hint %q error %v", class, code, hint, err)
	}
}
