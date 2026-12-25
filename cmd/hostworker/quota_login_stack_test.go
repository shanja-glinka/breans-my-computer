package main

import (
	"context"
	"encoding/base64"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/idgen"
	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/processhost"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/agentlauncher"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/loginfolder"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// The real path of a quota read (IMPL-059 B2b finding 1): hostworker.Quota over hostworker.Credentials
// over loginfolder.Store, with the probe of usageProbe running against a stand-in root launcher.

const stackCodex, stackClaude = "h-codex", "h-claude"

// fixtureRSSKB is the RSS guard of the stand-in launcher runs below. /bin/sh measures about 1.3 MB,
// so a guard near that size trips whenever the watchdog's sample happens to see the shell alive, and
// its ErrMemoryLimit then replaces the exit status (126, 127) that these tests assert on.
const fixtureRSSKB = 1 << 16

// codexAuth is a Codex auth.json whose access token names account.
func codexAuth(account string) []byte {
	enc := base64.RawURLEncoding.EncodeToString
	payload := `{"https://api.openai.com/auth":{"chatgpt_account_id":"` + account + `"}}`
	return []byte(`{"OPENAI_API_KEY":null,"tokens":{"access_token":"` + enc([]byte(`{"alg":"none"}`)) + "." + enc([]byte(payload)) + `.sig"}}`)
}

type quotaStack struct {
	store       *loginfolder.Store
	credentials *hostworker.Credentials
	quota       *hostworker.Quota
	isolation   *agentlauncher.Launcher
	credential  string // the credential file of the Codex principal
	block       string // while this file exists the launcher's run verb waits
	runs        string
	cleanups    string
}

func newQuotaStack(t *testing.T) *quotaStack {
	t.Helper()
	dir := t.TempDir()
	s := &quotaStack{block: filepath.Join(dir, "block"), runs: filepath.Join(dir, "runs"), cleanups: filepath.Join(dir, "cleanups")}
	sessions := filepath.Join(dir, "sessions")
	if err := os.Mkdir(sessions, 0o700); err != nil {
		t.Fatal(err)
	}
	sudo, launcher := filepath.Join(dir, "sudo"), filepath.Join(dir, "launcher")
	if err := os.WriteFile(sudo, []byte("#!/bin/sh\nshift\nexec \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\ncase \"$1\" in\n" +
		"run) printf '%s\\n' \"$*\" >> '" + s.runs + "'; while [ -f '" + s.block + "' ]; do sleep 0.02; done; printf 'synthetic\\n';;\n" +
		"signal|complete) exit 0;;\n" +
		"cli-folder) mkdir -p \"$5\";;\n" +
		"cleanup-root) printf '%s\\n' \"$*\" >> '" + s.cleanups + "'; rm -rf \"$5\";;\n*) exit 126;;\nesac\n"
	if err := os.WriteFile(launcher, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	s.isolation = agentlauncher.New(agentlauncher.Config{Sudo: sudo, Launcher: launcher, Sessions: sessions})
	root := filepath.Join(dir, "principals")
	store, err := loginfolder.New(context.Background(), loginfolder.Config{
		Root: root, Migrated: filepath.Join(dir, "login-migration"), Holds: filepath.Join(dir, "login-holds"),
		Files:      map[string][]string{stackCodex: {"auth.json"}, stackClaude: {".credentials.json"}},
		Credential: map[string]string{stackCodex: "auth.json"}, IDs: idgen.NewRandom(),
	})
	if err != nil {
		t.Fatal(err)
	}
	s.store, s.credential = store, filepath.Join(root, stackCodex, "credential", "auth.json")
	log := slog.New(slog.DiscardHandler)
	s.credentials = hostworker.NewCredentials(map[string]hostworker.PrincipalHome{stackCodex: {}, stackClaude: {}}, nil, store, log).
		WithRecovery(s.isolation.Recover).WithLoginBinding(s.isolation).WithVerifyPause(time.Millisecond)
	s.quota = hostworker.NewQuota(s.credentials, usageProbe(s.isolation, s.credentials, log), log)
	return s
}

// activate makes a login of account the active one of the Codex principal, as an admin's login does.
func (s *quotaStack) activate(t *testing.T, account string) {
	t.Helper()
	home, version, err := s.store.NewCandidate(context.Background(), stackCodex)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "auth.json"), codexAuth(account), 0o600); err != nil {
		t.Fatal(err)
	}
	if found, err := s.store.Activate(context.Background(), stackCodex, version); err != nil || !found {
		t.Fatalf("activate: found=%v err=%v", found, err)
	}
}

func within(t *testing.T, what string, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("%s did not finish: deadlock", what)
	}
}

// A double mismatch used to clear the login under the exclusive lock while the quota read held the
// shared one for the same principal: the read waited for itself. Now the login is verified before
// the folder is held, no probe runs for a substituted login, and the login is cleared.
func TestQuotaReadWithASubstitutedLoginClearsItWithoutDeadlock(t *testing.T) {
	s := newQuotaStack(t)
	s.activate(t, "acct-1")
	if err := os.WriteFile(s.credential, codexAuth("acct-2"), 0o660); err != nil {
		t.Fatal(err)
	}
	var reading hostworker.Reading
	done := make(chan struct{})
	go func() {
		defer close(done)
		reading = s.quota.Read(context.Background(), hostworker.CheckTarget{ID: stackCodex, Provider: "codex"}, 0)
	}()
	within(t, "the quota read", done)
	if reading.Outcome != hostworker.ReadNoLogin {
		t.Fatalf("reading %+v; a substituted login needs a sign-in", reading)
	}
	if _, statErr := os.Stat(s.runs); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("a probe ran for a substituted login: %v", statErr)
	}
	if v, err := s.store.Version(context.Background(), stackCodex); err != nil || v != "" {
		t.Fatalf("the substituted login must read «нет входа»: %q %v", v, err)
	}
	if err := s.credentials.VerifyLogin(context.Background(), stackCodex); !errors.Is(err, hostworker.ErrLoginMissing) {
		t.Fatalf("a turn after the clear must be refused as without a login: %v", err)
	}
}

// An activation queued behind a running probe must neither deadlock the probe nor be lost: the
// probe path takes no second read lock of the principal.
func TestAnActivationQueuedBehindAProbeDoesNotDeadlockIt(t *testing.T) {
	s := newQuotaStack(t)
	s.activate(t, "acct-1")
	if err := os.WriteFile(s.block, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	read := make(chan struct{})
	go func() {
		defer close(read)
		s.quota.Read(context.Background(), hostworker.CheckTarget{ID: stackCodex, Provider: "codex"}, 0)
	}()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(s.runs); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the probe never started")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// The probe runs under the shared hold of the folder: the activation waits for the exclusive lock.
	home, version, err := s.store.NewCandidate(context.Background(), stackCodex)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "auth.json"), codexAuth("acct-3"), 0o600); err != nil {
		t.Fatal(err)
	}
	activated := make(chan struct{})
	var found bool
	var activateErr error
	go func() {
		defer close(activated)
		found, activateErr = s.store.Activate(context.Background(), stackCodex, version)
	}()
	time.Sleep(200 * time.Millisecond)
	if err := os.Remove(s.block); err != nil {
		t.Fatal(err)
	}
	within(t, "the probe", read)
	within(t, "the activation", activated)
	if !found || activateErr != nil {
		t.Fatalf("activation: %v %v", found, activateErr)
	}
	if err := s.credentials.VerifyLogin(context.Background(), stackCodex); err != nil {
		t.Fatalf("the new login must pass: %v", err)
	}
}

// refusingLauncher is a root launcher whose run verb refuses with 126 (a second launch of a live
// turn, a reserved session root) and whose complete verb answers completeStatus.
func refusingLauncher(t *testing.T, completeStatus string) *agentlauncher.Launcher {
	t.Helper()
	dir := t.TempDir()
	sudo, launcher := filepath.Join(dir, "sudo"), filepath.Join(dir, "launcher")
	if err := os.WriteFile(sudo, []byte("#!/bin/sh\nshift\nexec \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\ncase \"$1\" in\nrun) echo 'launch: session root reserved' >&2; exit 126;;\nsignal) exit 0;;\ncomplete) exit " + completeStatus + ";;\n*) exit 2;;\nesac\n"
	if err := os.WriteFile(launcher, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return agentlauncher.New(agentlauncher.Config{Sudo: sudo, Launcher: launcher, Sessions: filepath.Join(dir, "sessions")})
}

// consumingLauncher is a root launcher whose run verb answers 126 and whose first complete consumes
// the record and then fails (the fsync after the unlink), so that every later complete answers 127
// ("no record: already consumed"). calls counts the complete questions asked.
func consumingLauncher(t *testing.T) (l *agentlauncher.Launcher, calls string) {
	t.Helper()
	dir := t.TempDir()
	calls = filepath.Join(dir, "complete-calls")
	sudo, launcher := filepath.Join(dir, "sudo"), filepath.Join(dir, "launcher")
	if err := os.WriteFile(sudo, []byte("#!/bin/sh\nshift\nexec \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\ncase \"$1\" in\nrun) echo 'launch: session root reserved' >&2; exit 126;;\nsignal) exit 0;;\n" +
		"complete) if [ -e '" + calls + "' ]; then echo x >> '" + calls + "'; exit 127; fi; echo x >> '" + calls + "'; exit 1;;\n*) exit 2;;\nesac\n"
	if err := os.WriteFile(launcher, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return agentlauncher.New(agentlauncher.Config{Sudo: sudo, Launcher: launcher, Sessions: filepath.Join(dir, "sessions")}), calls
}

// A completion that failed after it consumed the record is an unknown end, however the launcher
// answers a later question: the run is asked once, never classified ErrNotStarted (no_send), and
// is an unproven stop (possible send).
func TestAFailedCompletionIsNeverTakenForANotStartedRun(t *testing.T) {
	cfg := processhost.Config{Grace: time.Second, MaxOutput: 1 << 10, MaxRSSKB: fixtureRSSKB}
	p := ports.Process{Principal: stackCodex, Argv: []string{agentlauncher.UsageProbe, "--codex-home", "/h"}}
	launcher, calls := consumingLauncher(t)
	_, err := isolatedRun(context.Background(), launcher, cfg, p)
	if err == nil {
		t.Fatal("the run must fail")
	}
	if errors.Is(err, ports.ErrNotStarted) {
		t.Fatalf("a completion that failed after consuming the record was taken for not started: %v", err)
	}
	if !errors.Is(err, ports.ErrCredentialRecovery) {
		t.Fatalf("the end is unproven: %v", err)
	}
	raw, _ := os.ReadFile(calls)
	if got := strings.Count(string(raw), "x"); got != 1 {
		t.Fatalf("the launcher was asked %d times for the completion, want exactly 1", got)
	}
}

// A launcher refusal before any change (exit 126, no record of the unit, absence mark written) is a
// no_send: the run is ErrNotStarted. A 126 of a CLI that did run, or one the launcher cannot show
// to be absent, is never taken for it.
func TestALauncherRefusalBeforeAnyChangeIsNotStarted(t *testing.T) {
	cfg := processhost.Config{Grace: time.Second, MaxOutput: 1 << 10, MaxRSSKB: fixtureRSSKB}
	p := ports.Process{Principal: stackCodex, Argv: []string{agentlauncher.UsageProbe, "--codex-home", "/h"}}
	for name, tc := range map[string]struct {
		completeStatus string
		notStarted     bool
		unproven       bool
	}{
		"no record, mark written (127)":            {completeStatus: "127", notStarted: true},
		"a record that completed (the CLI ran)":    {completeStatus: "0"},
		"a completion the launcher cannot prove":   {completeStatus: "126", unproven: true},
		"another failure of the completion verb":   {completeStatus: "1", unproven: true},
		"no record, but the unit could still come": {completeStatus: "126", unproven: true},
	} {
		_, err := isolatedRun(context.Background(), refusingLauncher(t, tc.completeStatus), cfg, p)
		if err == nil {
			t.Fatalf("%s: the refused run must fail", name)
		}
		if got := errors.Is(err, ports.ErrNotStarted); got != tc.notStarted {
			t.Errorf("%s: ErrNotStarted = %v, want %v (%v)", name, got, tc.notStarted, err)
		}
		// The receipt names a refusal of the launcher by this mark and never as a crash of the CLI (hostworker.notStartedCode).
		if got := errors.As(err, new(interface{ LauncherRefused() bool })); got != tc.notStarted {
			t.Errorf("%s: LauncherRefused = %v, want %v (%v)", name, got, tc.notStarted, err)
		}
		if got := errors.Is(err, ports.ErrCredentialRecovery); got != tc.unproven {
			t.Errorf("%s: ErrCredentialRecovery = %v, want %v (%v)", name, got, tc.unproven, err)
		}
	}
}
