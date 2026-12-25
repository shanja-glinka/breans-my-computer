package codexcli

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// SM-47: only an https URL on a provider host becomes a login link; a URL
// from an unexpected host or a malformed answer fails closed.
func TestParseStartAcceptsOnlyProviderURLs(t *testing.T) {
	t.Parallel()
	allowed := []string{"auth.openai.com"}
	ch, id, err := ParseStart(json.RawMessage(`{"loginId":"l1","authUrl":"https://auth.openai.com/oauth/authorize?state=test-state&redirect_uri=http%3A%2F%2F127.0.0.1%3A1455%2Fauth%2Fcallback","userCode":"ABCD-1234"}`), allowed)
	if err != nil || id != "l1" || ch.UserCode != "" || !ch.NeedsInput || ch.VerificationURL != "https://auth.openai.com/oauth/authorize?state=test-state&redirect_uri=http%3A%2F%2F127.0.0.1%3A1455%2Fauth%2Fcallback" {
		t.Fatalf("challenge %+v id %q err %v", ch, id, err)
	}
	for _, raw := range []string{
		`{"loginId":"l1","authUrl":"https://evil.invalid/device","userCode":"x"}`,
		`{"loginId":"l1","authUrl":"http://auth.openai.com/device","userCode":"x"}`,
		`{"authUrl":"https://auth.openai.com/oauth/authorize?state=test-state&redirect_uri=http%3A%2F%2F127.0.0.1%3A1455%2Fauth%2Fcallback"}`,
		`not json`,
	} {
		if _, _, err := ParseStart(json.RawMessage(raw), allowed); !errors.Is(err, ErrProtocol) {
			t.Fatalf("%s: expected protocol refusal, got %v", raw, err)
		}
	}
}

func TestLoginBrowserCallbackAndMatchingCompletion(t *testing.T) {
	// Fixed pinned callback port intentionally prevents parallel execution.
	listener, err := net.Listen("tcp", "127.0.0.1:1457")
	if err != nil {
		t.Fatal(err)
	}
	var callbacks, successes atomic.Int32
	session := &loginSession{lines: make(chan string, 8)}
	server := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth/callback":
			callbacks.Add(1)
			if r.URL.Query().Get("code") != "secret" || r.URL.Query().Get("state") != "state" {
				t.Error("incorrect callback")
			}
			// Exact rust-v0.159.2 protocol: RedirectWithHeader stores the result
			// without notifying the app server. Only /success exits the listener.
			http.Redirect(w, r, "http://127.0.0.1:1457/success?id_token=private-token&needs_setup=false", http.StatusFound)
		case "/success":
			successes.Add(1)
			if r.URL.RawQuery != "" {
				t.Error("completion request copied token-bearing query")
			}
			session.lines <- `{"method":"account/login/completed","params":{"loginId":"other","success":true}}`
			session.lines <- `{"method":"account/login/completed","params":{"loginId":"","success":true}}`
			session.lines <- `{"method":"account/login/completed","params":{"loginId":"login","success":true}}`
			w.WriteHeader(http.StatusOK)
		default:
			t.Error("unexpected local request")
			w.WriteHeader(http.StatusNotFound)
		}
	})}
	go func() { _ = server.Serve(listener) }()
	defer func() { _ = server.Close() }()
	session.authURL = "https://auth.openai.com/oauth/authorize?state=state&redirect_uri=" + url.QueryEscape("http://127.0.0.1:1457/auth/callback")
	input := make(chan string, 1)
	runner := &loginRunner{session: session}
	login := NewLogin(LoginConfig{Runner: runner, Sessions: runner, Timeout: 3 * time.Second})
	result, err := login.Login(context.Background(), t.TempDir(), func(ch ports.LoginChallenge) {
		if !ch.NeedsInput || ch.UserCode != "" {
			t.Error("not a browser flow")
		}
		input <- "http://127.0.0.1:1457/auth/callback?code=secret&state=state"
	}, input)
	if err != nil || !result.Verified {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if callbacks.Load() != 1 || successes.Load() != 1 {
		t.Fatalf("callback=%d success=%d", callbacks.Load(), successes.Load())
	}
	if !session.killed {
		t.Fatal("process not cleaned up")
	}
}

func TestLoginRejectsMismatchedCompletionAndSanitizesErrors(t *testing.T) {
	t.Parallel()
	for _, response := range []string{
		`{"method":"account/login/completed","params":{"loginId":"","success":true}}`,
		`{"method":"account/login/completed","params":{"loginId":"other","success":true}}`,
		`{"method":"account/login/completed","params":{"loginId":"login","success":false,"error":"secret-code"}}`,
		`{"id":2,"error":{"message":"secret-code"}}`,
	} {
		t.Run(response, func(t *testing.T) {
			t.Parallel()
			session := &loginSession{lines: make(chan string, 8), authURL: "https://auth.openai.com/oauth/authorize?state=state&redirect_uri=http%3A%2F%2F127.0.0.1%3A1455%2Fauth%2Fcallback", afterStart: response}
			runner := &loginRunner{session: session}
			login := NewLogin(LoginConfig{Runner: runner, Sessions: runner, Timeout: 20 * time.Millisecond})
			result, err := login.Login(context.Background(), t.TempDir(), func(ports.LoginChallenge) {}, nil)
			if err == nil || result.Verified || strings.Contains(err.Error(), "secret-code") {
				t.Fatalf("unsanitized or successful result: %+v %v", result, err)
			}
			if !session.killed {
				t.Fatal("process not cleaned up")
			}
		})
	}
}

func TestLoginCancellationWhileWaitingForGate(t *testing.T) {
	t.Parallel()
	login := NewLogin(LoginConfig{})
	login.gate <- struct{}{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := login.Login(ctx, "", func(ports.LoginChallenge) {}, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
}

type loginRunner struct{ session *loginSession }

func (r *loginRunner) Resolve(string) (ports.Binary, error) {
	return ports.Binary{Path: "/bin/codex"}, nil
}
func (r *loginRunner) Run(context.Context, ports.Process) ([]byte, error) { return nil, nil }
func (r *loginRunner) Start(context.Context, ports.Process) (ports.Session, error) {
	return r.session, nil
}

type loginSession struct {
	lines      chan string
	authURL    string
	afterStart string
	killed     bool
	finalErr   error
}

func (s *loginSession) Lines() <-chan string { return s.lines }
func (s *loginSession) Wait() error          { return nil }
func (s *loginSession) Kill()                { s.killed = true }
func (s *loginSession) Finalize() error      { return s.finalErr }
func (s *loginSession) Write(raw string) error {
	var message struct {
		ID     int    `json:"id"`
		Method string `json:"method"`
		Params struct {
			Type string `json:"type"`
		} `json:"params"`
	}
	if err := json.Unmarshal([]byte(raw), &message); err != nil {
		return err
	}
	if message.Method == "initialize" {
		s.lines <- `{"id":1,"result":{}}`
	}
	if message.Method == "account/login/start" {
		if message.Params.Type != "chatgpt" {
			return errors.New("wrong flow")
		}
		result, _ := json.Marshal(map[string]any{"id": 2, "result": map[string]string{"loginId": "login", "authUrl": s.authURL}})
		s.lines <- string(result)
		if s.afterStart != "" {
			s.lines <- s.afterStart
		}
	}
	return nil
}

func TestCallbackRejectsWrongPortAndSanitizesTransportFailure(t *testing.T) {
	t.Parallel()
	expected, err := codexCallback("https://auth.openai.com/oauth/authorize?state=bound&redirect_uri=http%3A%2F%2F127.0.0.1%3A1455%2Fauth%2Fcallback")
	if err != nil {
		t.Fatal(err)
	}
	if err := forwardCallback(context.Background(), expected, "http://127.0.0.1:22/auth/callback?code=secret&state=bound"); err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("wrong port: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := forwardCallback(ctx, expected, "http://127.0.0.1:1455/auth/callback?code=secret&state=bound"); err == nil || strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "http") {
		t.Fatalf("transport error: %v", err)
	}
}

func TestCallbackNeverFollowsUntrustedOrChainedRedirects(t *testing.T) {
	// Bind the pinned port ourselves; never contact an unrelated listener.
	listener, err := net.Listen("tcp", "127.0.0.1:1457")
	if err != nil {
		t.Fatal(err)
	}
	var forbiddenHits atomic.Int32
	forbidden := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { forbiddenHits.Add(1) }))
	defer forbidden.Close()
	var location atomic.Value
	var successHits atomic.Int32
	server := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/auth/callback" {
			http.Redirect(w, r, location.Load().(string), http.StatusFound)
			return
		}
		if r.URL.Path == "/success" {
			successHits.Add(1)
			http.Redirect(w, r, forbidden.URL, http.StatusFound)
			return
		}
		forbiddenHits.Add(1)
		w.WriteHeader(http.StatusOK)
	})}
	go func() { _ = server.Serve(listener) }()
	defer func() { _ = server.Close() }()
	expected, err := codexCallback("https://auth.openai.com/oauth/authorize?state=state&redirect_uri=http%3A%2F%2F127.0.0.1%3A1457%2Fauth%2Fcallback")
	if err != nil {
		t.Fatal(err)
	}
	for _, redirect := range []string{forbidden.URL, "http://127.0.0.1:1455/success", "http://127.0.0.1:1457/cancel", "http://user@127.0.0.1:1457/success", "http://127.0.0.1:1457/success#fragment", "http://127.0.0.1:1457/%73uccess"} {
		location.Store(redirect)
		if err := forwardCallback(context.Background(), expected, "http://127.0.0.1:1457/auth/callback?code=secret&state=state"); err != nil {
			t.Fatal(err)
		}
	}
	if successHits.Load() != 0 || forbiddenHits.Load() != 0 {
		t.Fatal("followed untrusted redirect")
	}
	location.Store("http://127.0.0.1:1457/success")
	if err := forwardCallback(context.Background(), expected, "http://127.0.0.1:1457/auth/callback?code=secret&state=state"); err == nil {
		t.Fatal("success redirect chain accepted")
	}
	if successHits.Load() != 1 || forbiddenHits.Load() != 0 {
		t.Fatal("followed second redirect")
	}
}

func TestDuplicateCallbackDoesNotReplayOrAbortPendingLogin(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:1457")
	if err != nil {
		t.Fatal(err)
	}
	var callbacks atomic.Int32
	server := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { callbacks.Add(1); w.WriteHeader(http.StatusOK) })}
	go func() { _ = server.Serve(listener) }()
	defer func() { _ = server.Close() }()
	session := &loginSession{lines: make(chan string, 8), authURL: "https://auth.openai.com/oauth/authorize?state=state&redirect_uri=http%3A%2F%2F127.0.0.1%3A1457%2Fauth%2Fcallback"}
	runner := &loginRunner{session: session}
	login := NewLogin(LoginConfig{Runner: runner, Sessions: runner, Timeout: time.Second})
	input := make(chan string)
	submitted := make(chan struct{})
	result, err := login.Login(context.Background(), t.TempDir(), func(ports.LoginChallenge) {
		go func() {
			defer close(submitted)
			input <- "http://127.0.0.1:1457/auth/callback?code=secret&state=state"
			input <- "http://127.0.0.1:1457/auth/callback?code=secret&state=state"
			// Completion is deliberately withheld until duplicate input is consumed.
			session.lines <- `{"method":"account/login/completed","params":{"loginId":"login","success":true}}`
		}()
	}, input)
	if err != nil || !result.Verified {
		t.Fatalf("duplicate aborted login: %+v %v", result, err)
	}
	<-submitted
	if callbacks.Load() != 1 {
		t.Fatalf("callback replayed %d times", callbacks.Load())
	}
}

func TestLoginDoesNotVerifyWhenDeferredCleanupIsUnknown(t *testing.T) {
	t.Parallel()
	for _, response := range []string{
		`{"method":"account/login/completed","params":{"loginId":"login","success":true}}`,
		"",
	} {
		session := &loginSession{lines: make(chan string, 8), authURL: "https://auth.openai.com/oauth/authorize?state=state&redirect_uri=http%3A%2F%2F127.0.0.1%3A1455%2Fauth%2Fcallback", afterStart: response, finalErr: ports.ErrCredentialRecovery}
		runner := &loginRunner{session: session}
		login := NewLogin(LoginConfig{Runner: runner, Sessions: runner, Timeout: 20 * time.Millisecond})
		result, err := login.Login(context.Background(), t.TempDir(), func(ports.LoginChallenge) {}, nil)
		if result.Verified || !errors.Is(err, ports.ErrCredentialRecovery) || !session.killed {
			t.Fatalf("unproven cleanup became verified: %+v %v killed=%v", result, err, session.killed)
		}
	}
}
