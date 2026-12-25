//go:build linux

package main

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/idgen"
	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/processhost"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/agentlauncher"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/loginfolder"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// The login folder proof runs only inside the disposable Linux/systemd container of
// launcher_linux_smoke.py of the server repository, as the host worker's user (threads) on a
// host provisioned by provision.sh, with the real root launcher and the real agent user
// (threads-agent). HOSTWORKER_LOGIN_PROOF names the phase (a: candidate and login,
// b: activation and use); HOSTWORKER_LOGIN_STUB is the stand-in pinned CLI (a local
// program; no provider is called) and HOSTWORKER_LOGIN_STATE the directory that carries
// the candidate from phase a to phase b. The root side of the smoke acts as the agent
// between the phases and checks what the agent cannot do to the store.

const (
	proofPrincipal = "viena-codex"
	proofStore     = "/var/lib/threads-agent/principals"
	proofState     = "/var/lib/threads-host"
)

// proofEnv returns the phase, the stand-in CLI and the state directory, or skips.
func proofEnv(t *testing.T) (phase, stub, state string) {
	t.Helper()
	phase, stub, state = os.Getenv("HOSTWORKER_LOGIN_PROOF"), os.Getenv("HOSTWORKER_LOGIN_STUB"), os.Getenv("HOSTWORKER_LOGIN_STATE")
	if phase == "" || stub == "" || state == "" {
		t.Skip("needs the Linux/systemd container of launcher_linux_smoke.py")
	}
	return phase, stub, state
}

// proofLogins builds the production login store over the real launcher.
func proofLogins(t *testing.T) (*loginfolder.Store, *agentlauncher.Launcher) {
	t.Helper()
	launcher := agentlauncher.New(agentlauncher.Config{Sudo: "/usr/bin/sudo", Launcher: "/usr/local/lib/threads-agent/launch", Sessions: filepath.Join(proofState, "sessions")})
	store, err := loginfolder.New(context.Background(), loginfolder.Config{
		Root: proofStore, Migrated: filepath.Join(proofState, "login-migration"), Holds: filepath.Join(proofState, "login-holds"),
		Files: map[string][]string{proofPrincipal: {"auth.json"}}, Shared: true, IDs: idgen.NewRandom(), Access: launcher,
	})
	if err != nil {
		t.Fatal(err)
	}
	return store, launcher
}

// runCLI runs the stand-in CLI as the agent in the principal's home, exactly as a turn does.
func runCLI(t *testing.T, launcher *agentlauncher.Launcher, stub, home, mode string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cfg := processhost.Config{Grace: 2 * time.Second, MaxOutput: 64 << 10, MaxRSSKB: 512 << 10}
	out, err := isolatedRun(ctx, launcher, cfg, ports.Process{Principal: proofPrincipal, Argv: []string{stub, mode}, Env: []string{"HOME=" + home, "CODEX_HOME=" + home, "LANG=C.UTF-8"}})
	if err != nil {
		t.Fatalf("stand-in CLI %q in %s: %v: %s", mode, home, err, out)
	}
	return strings.TrimSpace(string(out))
}

// ownerOf returns the numeric owner and group of path, without following a link.
func ownerOf(t *testing.T, path string) (uid, gid int, mode fs.FileMode) {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatal("no stat")
	}
	return int(st.Uid), int(st.Gid), info.Mode()
}

func lookupIDs(t *testing.T) (host, agent *user.User) {
	t.Helper()
	host, err := user.Lookup("threads")
	if err != nil {
		t.Fatal(err)
	}
	agent, err = user.Lookup("threads-agent")
	if err != nil {
		t.Fatal(err)
	}
	if me := os.Getuid(); strconvAtoi(t, host.Uid) != me {
		t.Fatalf("the proof must run as threads (uid %s), not uid %d", host.Uid, me)
	}
	return host, agent
}

func strconvAtoi(t *testing.T, s string) int {
	t.Helper()
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			t.Fatalf("not a number: %q", s)
		}
		n = n*10 + int(c-'0')
	}
	return n
}

// Phase a: the host creates a candidate home, and the agent's login CLI writes it with
// its own umask. The host cannot read what the agent wrote (the failure of F2) until the
// launcher has normalised it, which the activation of phase b does.
func TestLoginFolderTwoUIDPhaseA(t *testing.T) {
	phase, stub, state := proofEnv(t)
	if phase != "a" {
		t.Skip("phase " + phase)
	}
	host, agent := lookupIDs(t)
	store, launcher := proofLogins(t)
	ctx := context.Background()
	home, version, err := store.NewCandidate(ctx, proofPrincipal)
	if err != nil {
		t.Fatalf("host cannot create a candidate: %v", err)
	}
	uid, gid, mode := ownerOf(t, home)
	if uid != strconvAtoi(t, host.Uid) || gid != strconvAtoi(t, agent.Gid) || mode&fs.ModeSetgid == 0 || mode.Perm() != 0o770 {
		t.Fatalf("candidate %s is %d:%d %v, want threads:threads-agent 2770", home, uid, gid, mode)
	}
	cands := filepath.Dir(home)
	if _, gid, mode := ownerOf(t, cands); gid != strconvAtoi(t, agent.Gid) || mode&(fs.ModeSetgid|fs.ModeSticky) != fs.ModeSetgid|fs.ModeSticky {
		t.Fatalf("candidates folder %v gid %d lost its setgid or sticky bit (F1)", mode, gid)
	}
	// A second candidate must still carry the agent's group (it did not before: the chmod cleared setgid).
	second, secondVersion, err := store.NewCandidate(ctx, proofPrincipal)
	if err != nil {
		t.Fatal(err)
	}
	if _, gid, mode := ownerOf(t, second); gid != strconvAtoi(t, agent.Gid) || mode&fs.ModeSetgid == 0 {
		t.Fatalf("the second candidate %v gid %d lost the agent group (F1)", mode, gid)
	}
	if _, err := os.Lstat(home); err == nil {
		t.Logf("the first candidate %s was removed by the second login as a stale one: %v", version, errors.Is(err, fs.ErrNotExist))
	}
	home, version = second, secondVersion
	out := runCLI(t, launcher, stub, home, "login")
	t.Logf("login CLI ran as uid %s", out)
	auth := filepath.Join(home, "auth.json")
	uid, gid, mode = ownerOf(t, auth)
	if uid != strconvAtoi(t, agent.Uid) || mode.Perm() != 0o600 {
		t.Fatalf("auth.json is %d:%d %v, want the agent's 0600", uid, gid, mode)
	}
	if _, err := os.ReadFile(auth); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("the host must not read the agent's 0600 file before the normalisation: %v", err)
	}
	t.Log("host user cannot read the agent's 0600 auth.json: permission denied, as expected before the launcher normalises it")
	raw, _ := json.Marshal(map[string]string{"home": home, "version": version})
	if err := os.WriteFile(filepath.Join(state, "candidate.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// Phase b: the host activates the candidate (the launcher normalises it first), the agent's
// CLI refreshes its login by temp file and rename inside the sticky folder, and the host
// rewrites a CLI config the agent owns.
func TestLoginFolderTwoUIDPhaseB(t *testing.T) {
	phase, stub, state := proofEnv(t)
	if phase != "b" {
		t.Skip("phase " + phase)
	}
	host, agent := lookupIDs(t)
	store, launcher := proofLogins(t)
	ctx := context.Background()
	var saved struct {
		Home    string `json:"home"`
		Version string `json:"version"`
	}
	raw, err := os.ReadFile(filepath.Join(state, "candidate.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	found, err := store.Activate(ctx, proofPrincipal, saved.Version)
	if err != nil || !found {
		t.Fatalf("activation of the agent-written candidate: found=%v err=%v", found, err)
	}
	folder := filepath.Join(proofStore, proofPrincipal)
	if v, _ := store.Version(ctx, proofPrincipal); v != saved.Version {
		t.Fatalf("version %q, want %q", v, saved.Version)
	}
	uid, gid, mode := ownerOf(t, filepath.Join(folder, "auth.json"))
	if uid != strconvAtoi(t, agent.Uid) || gid != strconvAtoi(t, agent.Gid) || mode.Perm() != 0o660 {
		t.Fatalf("activated auth.json is %d:%d %v, want the agent's 0660 so its CLI can replace it", uid, gid, mode)
	}
	uid, _, mode = ownerOf(t, filepath.Join(folder, ".breans-login.json"))
	if uid != strconvAtoi(t, host.Uid) || mode.Perm() != 0o600 {
		t.Fatalf("login record is uid %d %v, want host-only 0600", uid, mode)
	}
	if _, err := os.Lstat(saved.Home); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the activated candidate must be removed by the host: %v", err)
	}
	t.Log("activation: candidate normalised by the launcher, read and activated by the host; record is host-only")
	// A turn uses the activated login and refreshes it with the CLI's temp file and rename.
	t.Logf("use run as uid %s", runCLI(t, launcher, stub, folder, "use"))
	// The refreshed file is the CLI's own (its umask: 0600, the agent's), so the host cannot read
	// it and does not need to: the folder keeps the CLI's refresh in place and no temporary file.
	uid, _, mode = ownerOf(t, filepath.Join(folder, "auth.json"))
	if uid != strconvAtoi(t, agent.Uid) || mode.Perm() != 0o600 {
		t.Fatalf("the CLI's refreshed auth.json is uid %d %v, want the agent's 0600 file", uid, mode)
	}
	if _, err := os.Lstat(filepath.Join(folder, ".auth.json.cli-tmp")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the CLI's temporary file was left: %v", err)
	}
	// The agent still refreshes its login after the host replaced files around it.
	t.Logf("second use run as uid %s", runCLI(t, launcher, stub, folder, "use-again"))
}

// Phase c: the B2 launcher contract holds on the provisioned host, and a recovery hold is
// retried through the real launcher: a unit it has no record of is proven (exit 127), so the
// hold is lifted, while a malformed one is not.
func TestLoginFolderTwoUIDPhaseC(t *testing.T) {
	phase, _, _ := proofEnv(t)
	if phase != "c" {
		t.Skip("phase " + phase)
	}
	lookupIDs(t)
	store, launcher := proofLogins(t)
	ctx := context.Background()
	if err := launcher.LoginStoreContract(ctx); err != nil {
		t.Fatalf("the provisioned host must report the B2 contract: %v", err)
	}
	homes := map[string]hostworker.PrincipalHome{proofPrincipal: {}}
	credentials := hostworker.NewCredentials(homes, nil, store, slog.New(slog.DiscardHandler)).WithRecovery(launcher.Recover)
	unit := strings.Repeat("ab", 16)
	credentials.Unproven(ctx, proofPrincipal, &ports.RecoveryError{Turn: unit})
	if turns, held, _ := store.Held(ctx, proofPrincipal); !held || len(turns) != 1 || turns[0] != unit {
		t.Fatalf("hold = %v %v", turns, held)
	}
	if err := credentials.Gate(ctx, proofPrincipal); err != nil {
		t.Fatalf("the launcher has no record of the unit, which proves it: %v", err)
	}
	if _, held, _ := store.Held(ctx, proofPrincipal); held {
		t.Fatal("the proven hold must be lifted")
	}
	credentials.Unproven(ctx, proofPrincipal, ports.ErrCredentialRecovery)
	if err := credentials.Gate(ctx, proofPrincipal); !errors.Is(err, hostworker.ErrRecoveryHold) {
		t.Fatalf("an unprovable hold must stay: %v", err)
	}
	if err := store.ClearHold(ctx, proofPrincipal, []string{loginfolder.UnprovableUnit}); err != nil {
		t.Fatal(err)
	}
	t.Log("contract reported by the real launcher; hold proven through the real launcher; unprovable hold stays until an operator removes it")
}
