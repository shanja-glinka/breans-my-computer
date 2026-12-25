package hostworker_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// flow writes a credential into the candidate home after the challenge; a code typed
// by the operator completes it at once.
type flow struct {
	file string
	fail error
}

func (f flow) Login(ctx context.Context, home string, challenge func(ports.LoginChallenge), input <-chan string) (ports.LoginResult, error) {
	challenge(ports.LoginChallenge{VerificationURL: "https://auth.openai.com/device", UserCode: "ABCD-1234", NeedsInput: true})
	select {
	case <-ctx.Done():
		return ports.LoginResult{}, ctx.Err()
	case _, ok := <-input:
		if !ok {
			return ports.LoginResult{}, errors.New("cancelled")
		}
	}
	if f.fail != nil {
		return ports.LoginResult{}, f.fail
	}
	if err := os.WriteFile(filepath.Join(home, f.file), []byte(`{"token":"new"}`), 0o600); err != nil {
		return ports.LoginResult{}, err
	}
	return ports.LoginResult{Verified: true, AccountLabel: "a***@example.test"}, nil
}

// reports collects command updates from the handler goroutine.
type reports struct {
	mu    sync.Mutex
	items []ports.HostCommandUpdate
}

func (r *reports) add(u ports.HostCommandUpdate) {
	r.mu.Lock()
	r.items = append(r.items, u)
	r.mu.Unlock()
}

func (r *reports) all() []ports.HostCommandUpdate {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]ports.HostCommandUpdate(nil), r.items...)
}

func (r *reports) last() ports.HostCommandUpdate {
	all := r.all()
	return all[len(all)-1]
}

func (r *reports) waitFor(state string) bool {
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		for _, u := range r.all() {
			if u.State == state {
				return true
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

// memFolders is an in-memory login folder store for the credential scenarios. Its
// folders and candidates are real directories under a temporary root, so a flow writes
// its auth file into a candidate, and activation moves the candidate's files into the
// folder and records its version.
type memFolders struct {
	t      *testing.T
	root   string
	mu     sync.Mutex
	active map[string]string
	cands  map[string]string
	next   int
	// stickyDiscard makes Discard fail and keep the candidate, as an entry the CLI left
	// with its own permissions would.
	stickyDiscard bool
	// holds are the recovery holds by principal, as the durable store keeps them.
	holds map[string][]string
}

// newMemFolders builds the folders of the test principals; seed names the active
// version of a principal, which also gets an auth file "old" in its folder.
func newMemFolders(t *testing.T, seed map[string]string) *memFolders {
	t.Helper()
	m := &memFolders{t: t, root: t.TempDir(), active: map[string]string{}, cands: map[string]string{}}
	for p, v := range seed {
		folder := m.folder(p)
		if err := os.MkdirAll(folder, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(folder, "auth.json"), []byte(`{"token":"old"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		m.active[p] = v
	}
	return m
}

func (m *memFolders) folder(p string) string { return filepath.Join(m.root, "principals", p) }

// liveCandidates counts the candidates that were neither activated nor discarded.
func (m *memFolders) liveCandidates() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.cands)
}

func (m *memFolders) Home(_ context.Context, p string) (string, error) {
	folder := m.folder(p)
	return folder, os.MkdirAll(folder, 0o700)
}

func (m *memFolders) Version(_ context.Context, p string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.active[p], nil
}

func (m *memFolders) NewCandidate(_ context.Context, p string) (home, version string, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.next++
	version = fmt.Sprintf("login-%032x", m.next)
	home = filepath.Join(m.root, "candidates", p, version)
	if err := os.MkdirAll(home, 0o700); err != nil {
		return "", "", err
	}
	m.cands[version] = home
	return home, version, nil
}

func (m *memFolders) Activate(_ context.Context, p, version string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	home, ok := m.cands[version]
	if !ok {
		return false, nil
	}
	entries, err := os.ReadDir(home)
	if err != nil {
		return true, err
	}
	for _, e := range entries {
		if err := os.Rename(filepath.Join(home, e.Name()), filepath.Join(m.folder(p), e.Name())); err != nil {
			return true, err
		}
	}
	delete(m.cands, version)
	m.active[p] = version
	return true, nil
}

func (m *memFolders) Discard(_ context.Context, _, version string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stickyDiscard {
		return errors.New("candidate kept: an entry the CLI left")
	}
	if home, ok := m.cands[version]; ok {
		delete(m.cands, version)
		return os.RemoveAll(home)
	}
	return nil
}

func (m *memFolders) Share(context.Context, string) (func(), error) { return func() {}, nil }

func (m *memFolders) Hold(_ context.Context, p string, turns []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.holds == nil {
		m.holds = map[string][]string{}
	}
	have := m.holds[p]
	for _, t := range turns {
		if !slices.Contains(have, t) {
			have = append(have, t)
		}
	}
	if have == nil {
		have = []string{}
	}
	m.holds[p] = have
	return nil
}

func (m *memFolders) Held(_ context.Context, p string) (turns []string, held bool, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	turns, held = m.holds[p]
	return slices.Clone(turns), held, nil
}

func (m *memFolders) ClearHold(_ context.Context, p string, proven []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	remaining := slices.DeleteFunc(slices.Clone(m.holds[p]), func(t string) bool { return slices.Contains(proven, t) })
	if len(remaining) == 0 {
		delete(m.holds, p)
		return nil
	}
	m.holds[p] = remaining
	return nil
}

// fixedOwnLogin is a personal computer's owner login: a version and no folder.
type fixedOwnLogin struct{}

func (fixedOwnLogin) Version(context.Context, string) (string, error) {
	return "owner-login-v1", nil
}

// startLogin runs a login command in the background and returns when it has ended.
func startLogin(c *hostworker.Credentials, principal, session string, updates *reports) chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.Handle(context.Background(), ports.HostCommand{ID: session, PrincipalID: principal, Kind: ports.CommandLoginStart, ExpiresAt: time.Now().Add(time.Minute)}, updates.add)
	}()
	return done
}

// SM-44/46/48 and D-92 item 9: the login runs in a candidate home next to the login
// folder, the code reaches the waiting flow, the folder keeps its version until
// activation, and the previous login survives until then.
func TestCredentialsLoginAndActivation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	folders := newMemFolders(t, map[string]string{"viena-codex": "old"})
	c := hostworker.NewCredentials(map[string]hostworker.PrincipalHome{"viena-codex": {Flow: flow{file: "auth.json"}}}, nil, folders, slog.New(slog.DiscardHandler))
	before, err := c.Version(ctx, "viena-codex")
	if err != nil || before != "old" {
		t.Fatalf("active version: %q %v", before, err)
	}
	updates := &reports{}
	done := startLogin(c, "viena-codex", "s1", updates)
	if !updates.waitFor(ports.CommandAwaitingUser) {
		t.Fatalf("no challenge: %+v", updates.all())
	}
	inputs := &reports{}
	args, _ := json.Marshal(map[string]string{"sessionId": "s1", "code": "http://127.0.0.1:1455/auth/callback?code=test&state=test"})
	for _, other := range []ports.HostCommand{
		{ID: "wrong-principal", PrincipalID: "viena-claude", Kind: ports.CommandLoginInput, Args: args},
		{ID: "wrong-actor", PrincipalID: "viena-codex", RequestedBy: "other", Kind: ports.CommandLoginInput, Args: args},
	} {
		rejected := &reports{}
		c.Handle(ctx, other, rejected.add)
		if rejected.last().State != ports.CommandFailed {
			t.Fatal("foreign callback reached login")
		}
	}
	c.Handle(ctx, ports.HostCommand{ID: "i1", PrincipalID: "viena-codex", Kind: ports.CommandLoginInput, Args: args}, inputs.add)
	<-done
	if inputs.last().State != ports.CommandCompleted {
		t.Fatalf("input: %+v", inputs.all())
	}
	last := updates.last()
	var result ports.LoginResult
	if last.State != ports.CommandReadyToActivate || json.Unmarshal(last.Result, &result) != nil || !result.Verified || result.CandidateVersion == "" {
		t.Fatalf("login outcome: %+v", last)
	}
	if v, _ := c.Version(ctx, "viena-codex"); v != before {
		t.Fatal("a candidate must not change the active version before activation")
	}
	activation := &reports{}
	args, _ = json.Marshal(map[string]string{"version": result.CandidateVersion})
	c.Handle(ctx, ports.HostCommand{ID: "a1", PrincipalID: "viena-codex", Kind: ports.CommandCredentialActivate, Args: args}, activation.add)
	if activation.last().State != ports.CommandCompleted {
		t.Fatalf("activation: %+v", activation.all())
	}
	after, _ := c.Version(ctx, "viena-codex")
	if after != result.CandidateVersion || after == before {
		t.Fatalf("active version after activation %q, candidate %q, before %q", after, result.CandidateVersion, before)
	}
	home, err := c.Home(ctx, "viena-codex")
	if err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(filepath.Join(home, "auth.json")); string(raw) != `{"token":"new"}` {
		t.Fatalf("activation must replace the folder's auth file: %s", raw)
	}
	mismatch := &reports{}
	args, _ = json.Marshal(map[string]string{"version": "login-00000000000000000000000000000000"})
	c.Handle(ctx, ports.HostCommand{ID: "a2", PrincipalID: "viena-codex", Kind: ports.CommandCredentialActivate, Args: args}, mismatch.add)
	if mismatch.last().State != ports.CommandFailed || mismatch.last().Reason != "candidate_version_mismatch" {
		t.Fatalf("a missing candidate must not activate: %+v", mismatch.all())
	}
}

// A cancelled login removes its candidate; the login folder is not touched.
func TestCredentialsCancelRemovesTheCandidate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	folders := newMemFolders(t, map[string]string{"viena-codex": "old"})
	c := hostworker.NewCredentials(map[string]hostworker.PrincipalHome{"viena-codex": {Flow: flow{file: "auth.json"}}}, nil, folders, slog.New(slog.DiscardHandler))
	updates := &reports{}
	done := startLogin(c, "viena-codex", "s1", updates)
	if !updates.waitFor(ports.CommandAwaitingUser) {
		t.Fatalf("no challenge: %+v", updates.all())
	}
	args, _ := json.Marshal(map[string]string{"sessionId": "s1"})
	c.Handle(ctx, ports.HostCommand{ID: "c1", PrincipalID: "viena-codex", Kind: ports.CommandLoginCancel, Args: args}, (&reports{}).add)
	<-done
	if last := updates.last(); last.State != ports.CommandCancelled {
		t.Fatalf("outcome: %+v", last)
	}
	if n := folders.liveCandidates(); n != 0 {
		t.Fatalf("the cancelled candidate must be removed: %d left", n)
	}
	if v, _ := c.Version(ctx, "viena-codex"); v != "old" {
		t.Fatalf("cancel changed the active login: %q", v)
	}
}

// A login the CLI did not verify leaves no candidate behind.
func TestCredentialsFailedLoginLeavesNoCandidate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	folders := newMemFolders(t, nil)
	flows := map[string]hostworker.PrincipalHome{"viena-codex": {Flow: flow{file: "auth.json", fail: errors.New("synthetic provider refusal")}}}
	c := hostworker.NewCredentials(flows, nil, folders, slog.New(slog.DiscardHandler))
	updates := &reports{}
	done := startLogin(c, "viena-codex", "s1", updates)
	if !updates.waitFor(ports.CommandAwaitingUser) {
		t.Fatalf("no challenge: %+v", updates.all())
	}
	args, _ := json.Marshal(map[string]string{"sessionId": "s1", "code": "CODE"})
	c.Handle(ctx, ports.HostCommand{ID: "i1", PrincipalID: "viena-codex", Kind: ports.CommandLoginInput, Args: args}, (&reports{}).add)
	<-done
	if last := updates.last(); last.State != ports.CommandFailed || last.Reason != "provider_login_failed" {
		t.Fatalf("outcome: %+v", last)
	}
	if n := folders.liveCandidates(); n != 0 {
		t.Fatalf("a failed login must leave no candidate: %d left", n)
	}
}

// The login folder of each principal is its CLI home; a personal computer has none, and
// its logins are refused rather than stored by the platform.
func TestCredentialsHomeIsTheFolderOrNoneOnAPersonalComputer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	folders := newMemFolders(t, nil)
	shared := hostworker.NewCredentials(map[string]hostworker.PrincipalHome{"viena-codex": {Flow: flow{file: "auth.json"}}}, nil, folders, slog.New(slog.DiscardHandler))
	home, err := shared.Home(ctx, "viena-codex")
	if err != nil || home != folders.folder("viena-codex") {
		t.Fatalf("home of a shared principal: %q %v", home, err)
	}
	if _, err := shared.Home(ctx, "unknown"); err == nil {
		t.Fatal("an unknown principal has no home")
	}
	personal := hostworker.NewCredentials(map[string]hostworker.PrincipalHome{"viena-codex": {Flow: flow{file: "auth.json"}}}, fixedOwnLogin{}, nil, slog.New(slog.DiscardHandler))
	if home, err := personal.Home(ctx, "viena-codex"); err != nil || home != "" {
		t.Fatalf("a personal computer runs on its own login: %q %v", home, err)
	}
	if v, _ := personal.Version(ctx, "viena-codex"); v != "owner-login-v1" {
		t.Fatalf("version of the owner's login: %q", v)
	}
	updates := &reports{}
	done := startLogin(personal, "viena-codex", "p1", updates)
	<-done
	if last := updates.last(); last.State != ports.CommandFailed || last.Reason != "login_not_supported" {
		t.Fatalf("a personal computer refuses a login its flow does not own: %+v", last)
	}
}

// A failed login logs its class and status, never the message or the code.
func TestLoginFailureLogsClassWithoutSecrets(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var logs bytes.Buffer
	folders := newMemFolders(t, nil)
	flows := map[string]hostworker.PrincipalHome{"viena-claude": {Flow: flow{file: ".credentials.json", fail: classedLoginError{}}}}
	c := hostworker.NewCredentials(flows, nil, folders, slog.New(slog.NewTextHandler(&logs, nil)))
	updates := &reports{}
	done := startLogin(c, "viena-claude", "s1", updates)
	if !updates.waitFor(ports.CommandAwaitingUser) {
		t.Fatalf("no challenge: %+v", updates.all())
	}
	args, _ := json.Marshal(map[string]string{"sessionId": "s1", "code": "CODE-SECRET-7731#state"})
	c.Handle(ctx, ports.HostCommand{ID: "i1", PrincipalID: "viena-claude", Kind: ports.CommandLoginInput, Args: args}, (&reports{}).add)
	<-done
	if last := updates.last(); last.State != ports.CommandFailed || last.Reason != "provider_login_failed" {
		t.Fatalf("outcome: %+v", last)
	}
	logged := logs.String()
	for _, want := range []string{"login failed", "class=cli_exit", "exit_code=1", "hint=invalid_grant"} {
		if !strings.Contains(logged, want) {
			t.Fatalf("log lacks %q: %s", want, logged)
		}
	}
	if strings.Contains(logged, "CODE-SECRET-7731") {
		t.Fatalf("log leaks the pasted code: %s", logged)
	}
}

type classedLoginError struct{}

func (classedLoginError) Error() string { return "exchange failed for CODE-SECRET-7731" }

func (classedLoginError) LoginFailure() (class string, exitCode int, hint string) {
	return "cli_exit", 1, "invalid_grant"
}

// An unremovable candidate on the failure and cancel paths never blocks the principal: its
// discard is logged, and the next login of the same principal is accepted and activated.
func TestUnremovableCandidateNeverBlocksTheNextLogin(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, path := range []string{"failure", "cancel"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			folders := newMemFolders(t, map[string]string{"viena-codex": "old"})
			folders.stickyDiscard = true
			failing := flow{file: "auth.json", fail: errors.New("synthetic provider refusal")}
			if path == "cancel" {
				failing = flow{file: "auth.json"}
			}
			c := hostworker.NewCredentials(map[string]hostworker.PrincipalHome{"viena-codex": {Flow: failing}}, nil, folders, slog.New(slog.DiscardHandler))
			updates := &reports{}
			done := startLogin(c, "viena-codex", "s1", updates)
			if !updates.waitFor(ports.CommandAwaitingUser) {
				t.Fatalf("no challenge: %+v", updates.all())
			}
			if path == "cancel" {
				args, _ := json.Marshal(map[string]string{"sessionId": "s1"})
				c.Handle(ctx, ports.HostCommand{ID: "c1", PrincipalID: "viena-codex", Kind: ports.CommandLoginCancel, Args: args}, (&reports{}).add)
			} else {
				args, _ := json.Marshal(map[string]string{"sessionId": "s1", "code": "CODE"})
				c.Handle(ctx, ports.HostCommand{ID: "i1", PrincipalID: "viena-codex", Kind: ports.CommandLoginInput, Args: args}, (&reports{}).add)
			}
			<-done
			want := ports.CommandFailed
			if path == "cancel" {
				want = ports.CommandCancelled
			}
			if last := updates.last(); last.State != want || last.State == ports.CommandOutcomeUnknown {
				t.Fatalf("the failed login must keep its own outcome, not block: %+v", last)
			}
			if v, _ := c.Version(ctx, "viena-codex"); v != "old" {
				t.Fatalf("the unremovable candidate changed the login: %q", v)
			}

			healthy := hostworker.NewCredentials(map[string]hostworker.PrincipalHome{"viena-codex": {Flow: flow{file: "auth.json"}}}, nil, folders, slog.New(slog.DiscardHandler))
			next := &reports{}
			done = startLogin(healthy, "viena-codex", "s2", next)
			if !next.waitFor(ports.CommandAwaitingUser) {
				t.Fatalf("the principal refused a new login: %+v", next.all())
			}
			args, _ := json.Marshal(map[string]string{"sessionId": "s2", "code": "CODE"})
			healthy.Handle(ctx, ports.HostCommand{ID: "i2", PrincipalID: "viena-codex", Kind: ports.CommandLoginInput, Args: args}, (&reports{}).add)
			<-done
			last := next.last()
			var result ports.LoginResult
			if last.State != ports.CommandReadyToActivate || json.Unmarshal(last.Result, &result) != nil || result.CandidateVersion == "" {
				t.Fatalf("the next login did not reach activation: %+v", last)
			}
			activation := &reports{}
			args, _ = json.Marshal(map[string]string{"version": result.CandidateVersion})
			healthy.Handle(ctx, ports.HostCommand{ID: "a1", PrincipalID: "viena-codex", Kind: ports.CommandCredentialActivate, Args: args}, activation.add)
			if activation.last().State != ports.CommandCompleted {
				t.Fatalf("activation of the next login: %+v", activation.all())
			}
		})
	}
}
