package agentlauncher

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/processenv"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// Launcher runs provider CLIs as a separate unprivileged Unix user
// (Linux only). The host worker calls `sudo -n <launcher> run …`; the sudo
// rule of projects/ops/viena allows only that root-owned launcher, without
// SETENV. The launcher validates its arguments (allow-listed environment,
// root-owned pinned CLI, workdir inside the session tree) and starts the CLI
// as a transient systemd unit threads-turn-<turn> with User=threads-agent,
// KillMode=control-group, a memory limit and a read-only file system except
// the session and principal homes. Signals go through `<launcher> signal`,
// which kills the unit's cgroup: no process of the turn escapes by setsid,
// env -i or a non-dumpable state. The CLI user cannot read the service
// environment, runtime keys or the host worker's files; it shares only its
// session tree through the threads-agent group. Sessions of one principal
// share one login and one UID.
type Launcher struct {
	sudo, launcher string
	// sessions is HOST_STATE_ROOT/sessions: the only tree whose entries are
	// opened to the agent group.
	sessions string
	// secretEnv names the provider key variables the launcher accepts only
	// through --secret-stdin (IMPL-050 D-B); they never become --env.
	secretEnv []string
	// proofStoreFull is set once the root launcher has reported its absence mark store full. It
	// never clears in this process: the store is cleared by a reboot, and until then a turn with
	// an existing mark or a consumed record must not be taken for proven either (B7 item 7).
	proofStoreFull atomic.Bool
}

// Config names the deployment's sudo, root launcher, session tree and the
// own-key variables the launcher accepts through its private secret channel.
type Config struct {
	Sudo, Launcher, Sessions string
	SecretEnv                []string
}

// New builds the launcher client. The caller checks the platform and that
// Sudo and Launcher exist; New performs no I/O.
func New(cfg Config) *Launcher {
	return &Launcher{sudo: cfg.Sudo, launcher: cfg.Launcher, sessions: cfg.Sessions, secretEnv: slices.Clone(cfg.SecretEnv)}
}

// Session wraps an interactive session started with [Launcher.Command] for
// turn so that Wait and Kill consume the root completion proof exactly once.
func (l *Launcher) Session(s ports.Session, turn string) ports.Session {
	isolated := &isolatedSession{Session: s, launcher: l, turn: turn}
	// Embedding Session alone hides the OS pipe's deadline methods from Codex.
	if writer, ok := s.(ports.SessionDeadlineWriter); ok {
		return struct {
			*isolatedSession
			ports.SessionDeadlineWriter
		}{isolated, writer}
	}
	return isolated
}

// allowedEnv reports whether a CLI may receive name through the launcher
// (the launcher's own allow-list); PATH is fixed by the launcher.
func allowedEnv(name string) bool {
	switch name {
	case "HOME", "CODEX_HOME", "CLAUDE_CONFIG_DIR", "LANG", "CLAUDE_CODE_SUBPROCESS_ENV_SCRUB":
		return true
	}
	return false
}

// underSessions reports whether path is a clean absolute path strictly inside the session tree.
func (l *Launcher) underSessions(path string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path && strings.HasPrefix(path, l.sessions+"/")
}

// NewTurnID is the random unit name suffix of one isolated process tree.
func NewTurnID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Command is the sudo invocation of p as unit turn. Allow-listed entries of
// the explicit environment become --env arguments; PATH is dropped (the
// launcher sets it) and any other entry is refused. sudo itself gets only a
// fixed PATH. An empty Dir becomes "/".
func (l *Launcher) Command(p ports.Process, turn string, maxRSSKB int) (argv, env []string, err error) {
	if p.ToolTokenFile != "" {
		return nil, nil, errors.New("agent isolation: private tool payload requires a session wrapper")
	}
	dir := p.Dir
	if dir == "" {
		dir = "/"
	}
	argv = []string{l.sudo, "-n", l.launcher, "run", "--turn", turn, "--dir", dir, "--rss-kb", strconv.Itoa(maxRSSKB)}
	if p.Principal != "" {
		// The launcher takes only this principal's login folder for the run (D-92 item 9).
		argv = append(argv, "--principal", p.Principal)
	}
	if p.LoginBind != "" {
		// The run takes its principal's login as one bound file; its HOME and CLI folder are
		// the session's, never the principal folder (IMPL-059 B2b).
		if (p.LoginBind != "codex" && p.LoginBind != "claude") || p.Principal == "" {
			return nil, nil, errors.New("agent isolation: invalid login bind")
		}
		argv = append(argv, "--login-bind", p.LoginBind)
		for _, dir := range p.Journals {
			if !l.underSessions(dir) {
				return nil, nil, errors.New("agent isolation: kept directory outside the session tree")
			}
			argv = append(argv, "--journal", dir)
		}
	}
	for _, kv := range processenv.Normalize(p.Env) {
		name, value, ok := strings.Cut(kv, "=")
		switch {
		case ok && name == "PATH":
		case ok && p.LoginBind != "" && (name == "HOME" || name == "CODEX_HOME" || name == "CLAUDE_CONFIG_DIR") && !l.underSessions(value):
			return nil, nil, fmt.Errorf("agent isolation: %s of a login bind is outside the session tree", name)
		case ok && allowedEnv(name):
			if name == "CLAUDE_CODE_SUBPROCESS_ENV_SCRUB" && kv != "CLAUDE_CODE_SUBPROCESS_ENV_SCRUB=1" {
				return nil, nil, errors.New("agent isolation: invalid scrub policy")
			}
			argv = append(argv, "--env", kv)
		default:
			return nil, nil, fmt.Errorf("agent isolation: environment entry %q is not allowed", name)
		}
	}
	if p.NativeTools {
		argv = append(argv, "--native-tools", "1")
	}
	argv = append(append(argv, "--"), p.Argv...)
	return argv, []string{"PATH=/usr/bin:/bin"}, nil
}

// Share opens the session tree of workdir to the agent group before a
// turn: HOME and everything under it g+rwx/g+rw (the CLI writes there),
// every other directory g+rx and file g+r, so the agent cannot replace an
// entry the worker later writes. Only entries owned by the host worker are
// changed; a workdir outside HOST_STATE_ROOT/sessions/<key>/ is refused.
func (l *Launcher) Share(workdir string) error {
	if workdir == "" {
		return nil
	}
	session := filepath.Dir(filepath.Clean(workdir))
	if filepath.Dir(session) != l.sessions {
		return fmt.Errorf("agent isolation: workdir %s is outside %s", workdir, l.sessions)
	}
	// Root-scoped: a symlink planted in the tree cannot redirect a chmod outside it.
	root, err := os.OpenRoot(session)
	if err != nil {
		return err
	}
	defer root.Close() //nolint:errcheck // read-only handle
	uid := os.Getuid()
	return fs.WalkDir(root.FS(), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if path == "." {
				return err
			}
			// An agent-created entry the worker cannot read is already
			// shared through the agent's umask.
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok || int(st.Uid) != uid {
			return nil
		}
		// The journal of a --login-bind run (rollouts, thread database) is written by the CLI inside
		// its unit as well (IMPL-059 B2b). The attempt CLI folders below attempts/ are not opened
		// for writing here: the root launcher makes each one root:agent 2770 and hands the seeded
		// files to the agent when it assembles the run.
		writable := path == "home" || strings.HasPrefix(path, "home/") || path == "journal" || strings.HasPrefix(path, "journal/")
		add := fs.FileMode(0o040)
		switch {
		case d.IsDir() && writable:
			add = 0o070
		case d.IsDir():
			add = 0o050
		case writable:
			add = 0o060
		}
		mode := info.Mode() & (fs.ModePerm | fs.ModeSetgid)
		if mode&add == add {
			return nil
		}
		return root.Chmod(path, mode|add)
	})
}

// Signal delivers TERM or KILL to the unit of turn through the launcher
// (processhost.Config.Signal). Failures are ignored: the process host
// reports what survives.
func (l *Launcher) Signal(sig syscall.Signal, turn string) {
	name := "TERM"
	if sig == syscall.SIGKILL {
		name = "KILL"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, l.sudo, "-n", l.launcher, "signal", "--turn", turn, name) //nolint:gosec // deployment-configured sudo and launcher
	cmd.Env, cmd.Dir = []string{"PATH=/usr/bin:/bin"}, "/"
	_ = cmd.Run()
}

// Complete accepts only the root-private exact-turn completion record. A killed
// wrapper, a missing acknowledgement or an unknown cgroup is never a finished turn.
func (l *Launcher) Complete(turn string) error {
	_, err := l.CompleteRun(turn)
	return err
}

// CompleteRun is [Launcher.Complete] that also reports whether this one call was answered with
// the launcher's "no record" status (127) and nothing else. The answer is a fact about the call:
// the launcher also answers 127 for a record that an earlier call consumed, so a caller may take
// it for "the unit never started" only when this was the first and only completion it asked for
// (a call that failed after it consumed the record leaves the next one at 127). The answer is
// never reported while the absence mark store is known to be full. noRecord implies an error:
// no proof of a stopped unit was given.
func (l *Launcher) CompleteRun(turn string) (noRecord bool, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, l.sudo, "-n", l.launcher, "complete", "--turn", turn) //nolint:gosec // deployment-configured sudo and launcher
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	runErr := cmd.Run()
	if runErr == nil {
		return false, nil
	}
	exit, ok := errors.AsType[*exec.ExitError](runErr)
	return ok && exit.ExitCode() == noCompletionRecord && !l.proofStoreFull.Load(), &ports.RecoveryError{Turn: turn}
}

// noCompletionRecord is the launcher's exit status for a turn without a
// record: it was never dispatched or its proof is already consumed, so no unit is
// pending. The launcher writes a tombstone for the turn before it answers, and its dispatch
// refuses a tombstoned turn: only so is the answer a proof, because a delayed wrapper can no
// longer start the turn afterwards (I3).
const noCompletionRecord = 127

// Recover asks the launcher for the completion proof of turn once more, for the retry of a
// recovery hold (D-92 item 9). A turn without a record is proven: its proof is already
// consumed, or it never dispatched.
func (l *Launcher) Recover(turn string) error { return l.completeOrAbsent(turn) }

// Prove is the host's own proof of the end of one turn after a restart (IMPL-059 B7): it
// kills the unit of turn through the launcher and then asks for the completion proof. A
// stopped unit, a consumed record and a turn without any record all prove it; the last is a
// proof only with a launcher that writes absence marks (breans-login-store-v3), which the
// startup stage has verified before this is called. The launcher answers a full mark store
// with a refusal, reported as [ports.ErrProofStoreFull] next to the unproven turn. The first
// such answer is remembered for the life of the process: every later proof is refused the same
// way, without asking the launcher, because while the store is full a "no record" answer can no
// longer be told from a turn that could still be dispatched (the unit is still killed).
func (l *Launcher) Prove(turn string) error {
	l.Signal(syscall.SIGKILL, turn)
	if l.proofStoreFull.Load() {
		return errors.Join(&ports.RecoveryError{Turn: turn}, ports.ErrProofStoreFull)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, l.sudo, "-n", l.launcher, "complete", "--turn", turn) //nolint:gosec // deployment-configured sudo and launcher
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	var stderr bytes.Buffer
	cmd.Stderr = &limitedWriter{w: &stderr, left: 512}
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == noCompletionRecord {
		return nil
	}
	if err == nil {
		return nil
	}
	if strings.Contains(stderr.String(), "tombstone store is full") {
		l.proofStoreFull.Store(true)
		return errors.Join(&ports.RecoveryError{Turn: turn}, ports.ErrProofStoreFull)
	}
	return &ports.RecoveryError{Turn: turn}
}

// limitedWriter keeps the first left bytes written to it and drops the rest.
type limitedWriter struct {
	w    *bytes.Buffer
	left int
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	n := len(p)
	if l.left > 0 {
		keep := min(len(p), l.left)
		l.w.Write(p[:keep])
		l.left -= keep
	}
	return n, nil
}

// completeOrAbsent is [Launcher.Complete] that accepts a turn without a
// record, which is how a session stopped before its launcher dispatched
// looks.
func (l *Launcher) completeOrAbsent(turn string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, l.sudo, "-n", l.launcher, "complete", "--turn", turn) //nolint:gosec // deployment-configured sudo and launcher
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == noCompletionRecord {
		return nil
	}
	if err != nil {
		return &ports.RecoveryError{Turn: turn}
	}
	return nil
}

type isolatedSession struct {
	ports.Session
	launcher *Launcher
	turn     string
	once     sync.Once
	err      error
}

func (s *isolatedSession) Finalize() error {
	s.once.Do(func() { s.err = s.launcher.Complete(s.turn) })
	return s.err
}

func (s *isolatedSession) Kill() {
	s.Session.Kill()
	_ = s.Finalize() // The login consumer reads the same cached proof/error.
}

func (s *isolatedSession) Wait() error {
	return errors.Join(s.Session.Wait(), s.Finalize())
}

// TurnCommand is [Launcher.Command] for a provider turn. A user's own
// key leaves the environment and becomes the first stdin line read by the
// launcher, which binds it into this unit only; argv carries just the
// variable names. Without a key it equals command with unchanged stdin.
func (l *Launcher) TurnCommand(p ports.Process, turn string, maxRSSKB int) (argv, env []string, stdin []byte, err error) {
	var token string
	for _, kv := range processenv.Normalize(p.Env) {
		if name, value, _ := strings.Cut(kv, "="); name == "BREANS_TOOL_TOKEN" {
			token = value
		}
	}
	if token != "" {
		return l.privateTurnCommand(p, turn, maxRSSKB, token)
	}
	var secret string
	var names, rest []string
	for _, kv := range processenv.Normalize(p.Env) {
		name, value, _ := strings.Cut(kv, "=")
		if !slices.Contains(l.secretEnv, name) {
			rest = append(rest, kv)
			continue
		}
		if (secret != "" && value != secret) || !printableKey(value) {
			return nil, nil, nil, errors.New("agent isolation: invalid own provider key")
		}
		secret, names = value, append(names, name)
	}
	if secret == "" {
		argv, env, err = l.Command(p, turn, maxRSSKB)
		return argv, env, p.Stdin, err
	}
	p.Env = rest
	argv, env, err = l.Command(p, turn, maxRSSKB)
	if err != nil {
		return nil, nil, nil, err
	}
	at := slices.Index(argv, "--rss-kb")
	if at < 0 || at+2 > len(argv) {
		return nil, nil, nil, errors.New("agent isolation: launcher command shape changed")
	}
	argv = slices.Insert(argv, at+2, "--secret-stdin", strings.Join(names, ","))
	stdin = make([]byte, 0, len(secret)+1+len(p.Stdin))
	stdin = append(append(append(stdin, secret...), '\n'), p.Stdin...)
	return argv, env, stdin, nil
}

// printableKey matches the launcher's single-line secret rule.
func printableKey(v string) bool {
	if len(v) < 20 || len(v) > 512 {
		return false
	}
	for _, c := range []byte(v) {
		if c <= ' ' || c > '~' {
			return false
		}
	}
	return true
}

// ProductToolContract verifies the deployed root helper before admitting any
// protected native profile. A stale helper fails before a provider request.
func (l *Launcher) ProductToolContract() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, l.sudo, "-n", l.launcher, "product-tool-contract") //nolint:gosec // trusted helper and fixed query
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	cmd.Dir = "/"
	out, err := cmd.Output()
	if err != nil || string(out) != "breans-product-tools-v3\n" {
		return errors.New("agent isolation: product tool launcher contract unavailable; run threads-provision agent")
	}
	return nil
}

func (l *Launcher) privateTurnCommand(p ports.Process, turn string, rss int, token string) (argv, env []string, stdin []byte, err error) {
	decoded, err := hex.DecodeString(token)
	if err != nil || len(decoded) != 32 {
		return nil, nil, nil, errors.New("agent isolation: invalid tool credential")
	}
	values := map[string]string{}
	names := []string{}
	rest := []string{}
	for _, kv := range processenv.Normalize(p.Env) {
		name, value, _ := strings.Cut(kv, "=")
		if name == "BREANS_TOOL_TOKEN" || slices.Contains(l.secretEnv, name) {
			if name != "BREANS_TOOL_TOKEN" && !printableKey(value) {
				return nil, nil, nil, errors.New("agent isolation: invalid own provider key")
			}
			values[name] = value
			names = append(names, name)
		} else {
			rest = append(rest, kv)
		}
	}
	p.Env = rest
	argv, env, err = l.Command(p, turn, rss)
	if err != nil {
		return nil, nil, nil, err
	}
	at := slices.Index(argv, "--rss-kb")
	if at < 0 {
		return nil, nil, nil, errors.New("agent isolation: command shape changed")
	}
	argv = slices.Insert(argv, at+2, "--private-env-stdin", strings.Join(names, ","))
	raw, err := json.Marshal(values)
	if err != nil {
		return nil, nil, nil, err
	}
	stdin = append(append(raw, '\n'), p.Stdin...)
	return argv, env, stdin, nil
}

// UsageProbe is the root-installed quota probe (`threads-provision usage`). It
// runs only as a run turn in one principal's login folder, and the root launcher supplies
// its pinned CLI; the caller names no executable.
const UsageProbe = "/usr/local/lib/threads-agent/usage-probe"

// NativeProductToolsReady refuses shared proc-exposing dispatch while a legacy
// same-UID process has global /proc. It queries only UID/namespace metadata
// through the trusted root helper; proc-hiding or personal launches are separate.
func (l *Launcher) NativeProductToolsReady(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, l.sudo, "-n", l.launcher, "native-product-tools-ready") //nolint:gosec // trusted helper and fixed query
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	cmd.Dir = "/"
	out, err := cmd.Output()
	if err != nil || string(out) != "breans-native-ready-v1\n" {
		return ports.ErrNativeIsolationUnavailable
	}
	return nil
}
