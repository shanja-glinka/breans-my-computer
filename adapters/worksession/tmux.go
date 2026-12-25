package worksession

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// namePrefix marks the tmux sessions this adapter owns.
const namePrefix = "bw-"

// AwaitingInputTitle is the pane title a program sets to confirm that it
// waits for input (the fake session does); nothing else marks a session
// "Waiting for input" (08 §8).
const AwaitingInputTitle = "breans:awaiting-input"

// Errors of the adapter besides ports.ErrWorkSessionExists and
// ports.ErrWorkSessionMissing.
var (
	ErrInvalid  = errors.New("invalid work session request")
	errNoServer = errors.New("no tmux server")

	errExitedAtStart = errors.New("work session program exited at start")
)

var _ ports.WorkSessionRuntime = (*Tmux)(nil)

var keyPattern = regexp.MustCompile(`^[a-z0-9]{16,64}$`)

// serverConfig is loaded once by the private server. default-shell is a
// program that exits at once, so even a forgotten single-argument command
// can never open a shell implicitly: the shell after the agent (owner, 5 Oct
// 2026) is started only by the session's own wrapper (shell.go, or the root
// launcher's session mode on a shared host), never by tmux. window-size is deliberately not set here: tmux
// 3.3a (Debian 12) crashes the server when it starts with a global
// "window-size manual"; Start makes each window manual instead, so only the
// writer resizes. An option the running tmux does not know is not skipped
// by tmux: the first client to attach is shown the error in a view mode
// with every key unbound, so options newer than the oldest supported tmux
// (2.8, Debian 10) are added only for versions that have them.
//
// Copying (09 §17): a program's own copy — Codex's "ctrl+c copy" — is an
// OSC 52 write. set-clipboard on lets tmux accept it and pass it on to the
// attached clients (Ms, see [version.config]), so it reaches the browser as
// ordinary output. Reading is closed: tmux 2.8–3.6 answer an OSC 52 query
// with the newest paste buffer of the server. Every session has a server of
// its own (see [Tmux]), so no buffer of another session is ever there; within
// the session every accepted copy is replaced at once by a one-space buffer
// (buffer-limit 1 keeps a single automatic buffer, the hook's set-buffer
// evicts the copy and never fails), and tmux 3.7 also gets get-clipboard off.
const serverConfig = `set -g prefix None
set -g prefix2 None
unbind-key -a
unbind-key -a -T root
unbind-key -a -T copy-mode
unbind-key -a -T copy-mode-vi
set -g status off
set -g mouse off
set -s set-clipboard on
set -s buffer-limit 1
set-hook -g pane-set-clipboard 'set-buffer " "'
set -g history-limit 5000
set -g escape-time 10
set -g exit-empty on
set -g destroy-unattached off
set -g default-shell %s
setw -g remain-on-exit on
setw -g allow-rename off
`

// sequenceConfig is the option of tmux 3.3 that keeps escape-sequence
// passthrough closed (older versions have no such feature).
const sequenceConfig = "set -g allow-passthrough off\n"

// clipboardOverride gives every outer terminal the Ms capability, so tmux
// before 3.2 forwards an OSC 52 copy to the attached clients; its own default
// does so only for TERM=xterm*.
const clipboardOverride = `set -as terminal-overrides ',*:Ms=\E]52;%p1%s;%p2%s\007'` + "\n"

// clipboardFeature is the same for tmux 3.2, which names it a terminal feature.
const clipboardFeature = "set -as terminal-features ',*:clipboard'\n"

// clipboardQueryOff makes tmux 3.7 ignore a program's OSC 52 query instead
// of answering with the newest paste buffer.
const clipboardQueryOff = "set -s get-clipboard off\n"

// version is a tmux release as major.minor.
type version struct{ major, minor int }

// versionPattern finds the release in "tmux 3.3a", "tmux 2.8" or "tmux next-3.4".
var versionPattern = regexp.MustCompile(`(\d+)\.(\d+)`)

// parseVersion reads the output of "tmux -V". A development build without a
// number ("tmux master") is taken as the newest, which has every feature.
func parseVersion(out string) version {
	m := versionPattern.FindStringSubmatch(out)
	if m == nil {
		return version{major: 99}
	}
	major, _ := strconv.Atoi(m[1])
	minor, _ := strconv.Atoi(m[2])
	return version{major, minor}
}

func (v version) atLeast(major, minor int) bool {
	return v.major > major || v.major == major && v.minor >= minor
}

// perWindowSize reports whether the per-window "window-size" option and
// resize-window exist (tmux 2.9). Before them a window follows the smallest
// attached client, so a smaller viewer can shrink the writer's window.
func (v version) perWindowSize() bool { return v.atLeast(2, 9) }

// sessionEnv reports whether new-session accepts -e NAME=VALUE (tmux 3.2).
func (v version) sessionEnv() bool { return v.atLeast(3, 2) }

// passthrough reports whether the allow-passthrough option exists (tmux 3.3).
func (v version) passthrough() bool { return v.atLeast(3, 3) }

// terminalFeatures reports whether the terminal-features option exists (tmux 3.2).
func (v version) terminalFeatures() bool { return v.atLeast(3, 2) }

// getClipboard reports whether the get-clipboard option exists (tmux 3.7).
func (v version) getClipboard() bool { return v.atLeast(3, 7) }

// config renders the server configuration for this tmux version.
func (v version) config(noShell string) []byte {
	conf := fmt.Sprintf(serverConfig, noShell)
	if v.passthrough() {
		conf += sequenceConfig
	}
	if v.terminalFeatures() {
		conf += clipboardFeature
	} else {
		conf += clipboardOverride
	}
	if v.getClipboard() {
		conf += clipboardQueryOff
	}
	return []byte(conf)
}

// Config locates the private tmux servers of one host.
type Config struct {
	// Bin is the tmux executable.
	Bin string
	// StateDir holds the sockets and the server configuration (0700).
	StateDir string
	// Env is the complete environment of tmux clients and so of the server
	// they start; it must not carry service keys.
	Env []string
	// NoShell is the default-shell of the server; /usr/bin/false when empty.
	NoShell string
	// Isolation runs each session's CLI as the agent user in its own unit
	// (shared hosts); Stop then kills the unit's cgroup.
	Isolation ports.WorkSessionIsolation
	// UserScope places each session in its own systemd user scope (Linux
	// personal machine without isolation) so Stop kills the whole cgroup.
	UserScope bool
	// ScopeLauncher is the systemd-run that starts the scopes (IMPL-059 B15c); empty means the system path.
	ScopeLauncher string
	// Logger reports a server List could not read; slog.Default when nil.
	// It never receives terminal content.
	Logger *slog.Logger
}

// Tmux drives the private tmux servers of one host, one server per work
// session: its socket is s-<key> in a private 0700 directory of the service
// user, so paste buffers and the answers to an OSC 52 query are never shared
// between sessions, and stopping a session ends its server. A session that a
// previous version started on the host's one shared server (socket "s")
// keeps living there until it ends. It is safe for concurrent use.
type Tmux struct {
	bin, sockets, legacy, conf, briefs string
	env                                []string
	isolation                          ports.WorkSessionIsolation
	userScope                          bool
	scopeBin                           string
	version                            version
	logger                             *slog.Logger

	// mu guards seen: the last state List read from each session's own
	// server, reported again while that server cannot be read; and pasting,
	// one paste per session at a time (the start task and chat messages share
	// the session's paste buffer).
	mu      sync.Mutex
	seen    map[string]orch.LiveWorkSession
	pasting map[string]*sync.Mutex
}

// New prepares the state directory and server configuration.
func New(cfg Config) (*Tmux, error) {
	if cfg.Bin == "" || cfg.StateDir == "" {
		return nil, ErrInvalid
	}
	for _, kv := range cfg.Env {
		if strings.HasPrefix(kv, "BREANS_TOOL_TOKEN=") {
			return nil, ErrInvalid
		}
	}
	bin, err := exec.LookPath(cfg.Bin)
	if err != nil {
		return nil, fmt.Errorf("tmux executable: %w", err)
	}
	dir, err := filepath.Abs(cfg.StateDir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	noShell := cfg.NoShell
	if noShell == "" {
		noShell = "/usr/bin/false"
	}
	briefs := filepath.Join(dir, "briefs")
	if err := os.MkdirAll(briefs, 0o700); err != nil {
		return nil, err
	}
	probe, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(probe, bin, "-V").Output() //nolint:gosec // the configured tmux binary, fixed argv
	if err != nil {
		return nil, fmt.Errorf("tmux -V: %w", err)
	}
	ver := parseVersion(string(out))
	conf := filepath.Join(dir, "tmux.conf")
	if err := os.WriteFile(conf, ver.config(noShell), 0o600); err != nil {
		return nil, err
	}
	env := make([]string, 0, len(cfg.Env)+1)
	for _, kv := range cfg.Env {
		// A nested TMUX variable would make tmux refuse to attach.
		if !strings.HasPrefix(kv, "TMUX=") && !strings.HasPrefix(kv, "TMUX_PANE=") {
			env = append(env, kv)
		}
	}
	sockets, err := socketDir(dir, socketPrefix+strings.Repeat("k", maxKey))
	if err != nil {
		return nil, err
	}
	legacy, err := socketDir(dir, legacySocket)
	if err != nil {
		return nil, err
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Tmux{bin: bin, sockets: sockets, legacy: filepath.Join(legacy, legacySocket), conf: conf, briefs: briefs, env: env, isolation: cfg.Isolation, userScope: cfg.UserScope, scopeBin: scopeBinOf(cfg.ScopeLauncher), version: ver, logger: logger, seen: map[string]orch.LiveWorkSession{}, pasting: map[string]*sync.Mutex{}}, nil
}

// maxSocketPath keeps the socket inside sun_path (104 bytes on macOS).
const maxSocketPath = 100

// socketPrefix names the socket of one session's server: s-<key>.
const socketPrefix = "s-"

// legacySocket is the one shared server of earlier versions.
const legacySocket = "s"

// maxKey is the longest session key (keyPattern).
const maxKey = 64

// socketDir is dir when the longest socket name fits sun_path there, or
// for a deep state dir a private 0700 directory under /tmp named by the
// state dir's digest, refused unless owned by us.
func socketDir(dir, longest string) (string, error) {
	if len(filepath.Join(dir, longest)) <= maxSocketPath {
		return dir, nil
	}
	sum := sha256.Sum256([]byte(dir))
	short := filepath.Join(string(filepath.Separator)+"tmp", fmt.Sprintf("breans-tmux-%d-%x", os.Getuid(), sum[:6]))
	if err := os.Mkdir(short, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	info, err := os.Lstat(short)
	if err != nil {
		return "", err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || info.Mode().Perm() != 0o700 || !ok || int(st.Uid) != os.Getuid() {
		return "", fmt.Errorf("tmux socket directory %s is not private", short)
	}
	return short, nil
}

// ownSocket is the socket of the session's own server.
func (t *Tmux) ownSocket(key string) string { return filepath.Join(t.sockets, socketPrefix+key) }

// socketOf is the server of a session: its own, or the shared server of an
// earlier version while that one still exists and the own one does not.
func (t *Tmux) socketOf(key string) string {
	own := t.ownSocket(key)
	if _, err := os.Lstat(own); err == nil {
		return own
	}
	if _, err := os.Lstat(t.legacy); err == nil {
		return t.legacy
	}
	return own
}

func name(key string) (string, error) {
	if !keyPattern.MatchString(key) {
		return "", ErrInvalid
	}
	return namePrefix + key, nil
}

func (t *Tmux) command(ctx context.Context, socket string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, t.bin, append([]string{"-S", socket, "-f", t.conf}, args...)...) //nolint:gosec // fixed tmux binary, argv only
	cmd.Env = t.env
	cmd.Dir = "/"
	return cmd
}

// StartArgv is the argv of a tmux command that creates a server. With scopeBin, the server starts in its own systemd user
// scope (IMPL-059 B15c): a server forked from the worker's unit would end with that unit, and the sessions must survive an
// exit or a restart of the worker. Only the command that creates the server is scoped; the clients run as before.
func StartArgv(bin, conf, socket, scopeBin string, args []string) []string {
	argv := append([]string{bin, "-S", socket, "-f", conf}, args...)
	if scopeBin != "" {
		return append([]string{scopeBin, "--user", "--scope", "--quiet", "--"}, argv...)
	}
	return argv
}

// ServerScopeLauncher is the systemd command that runs a server in its own user scope, at the system path.
const ServerScopeLauncher = "/usr/bin/systemd-run"

// scopeBinOf returns the configured scope launcher, or the system path when none is configured.
func scopeBinOf(configured string) string {
	if configured != "" {
		return configured
	}
	return ServerScopeLauncher
}

// startCommand builds the command that creates a session's server, in its own scope when the adapter runs scoped sessions
// on Linux (IMPL-059 B15c).
func (t *Tmux) startCommand(ctx context.Context, socket string, args ...string) *exec.Cmd {
	scope := ""
	if t.userScope && runtime.GOOS == "linux" {
		scope = t.scopeBin
	}
	argv := StartArgv(t.bin, t.conf, socket, scope, args)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec // the configured tmux binary or the fixed systemd-run path, argv only
	cmd.Env = t.env
	cmd.Dir = "/"
	return cmd
}

func (t *Tmux) run(ctx context.Context, socket string, args ...string) ([]byte, error) {
	return t.runCmd(t.command(ctx, socket, args...), args)
}

// runCmd runs one tmux command and classifies its failure by the message of tmux.
func (t *Tmux) runCmd(cmd *exec.Cmd, args []string) ([]byte, error) {
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if err != nil {
		msg := stderr.String()
		switch {
		case strings.Contains(msg, "no server running"), strings.Contains(msg, "error connecting"):
			return nil, errNoServer
		case strings.Contains(msg, "can't find session"), strings.Contains(msg, "session not found"), strings.Contains(msg, "can't find pane"), strings.Contains(msg, "can't find window"):
			return nil, ports.ErrWorkSessionMissing
		case strings.Contains(msg, "duplicate session"):
			return nil, ports.ErrWorkSessionExists
		}
		// stderr of tmux describes tmux, never the terminal content.
		return nil, fmt.Errorf("tmux %s: %w: %s", args[0], err, strings.TrimSpace(msg))
	}
	return stdout.Bytes(), nil
}

// Briefs is the private 0700 directory of instruction and input files.
func (t *Tmux) Briefs() string { return t.briefs }

// Start creates the detached session. Argv must have at least two elements:
// tmux runs a single-element command through the shell, which this adapter
// never allows. An existing key is [ports.ErrWorkSessionExists]; the old
// session is kept. Input (the task) is pasted into the pane from a 0600
// file and submitted, so it never appears in a process list.
func (t *Tmux) Start(ctx context.Context, s ports.WorkSessionSpec) error {
	// On synchronous refusal remove only this adapter's exact private payload.
	started := false
	if s.ToolTokenFile != "" {
		personalHelper := len(s.Argv) >= 6 && s.Argv[1] == AgentShellCommand && s.Argv[2] == "--tool-token-file" && s.Argv[3] == s.ToolTokenFile && s.Argv[4] == "--"
		if s.ToolTokenFile != filepath.Join(t.briefs, s.Key+toolTokenSuffix) || t.isolation == nil && !personalHelper {
			return ErrInvalid
		}
		defer func() {
			if !started {
				_ = os.Remove(s.ToolTokenFile)
			}
		}()
	}
	n, err := name(s.Key)
	if err != nil || len(s.Argv) < 2 || !filepath.IsAbs(s.Argv[0]) || !filepath.IsAbs(s.Dir) || s.Cols < 1 || s.Rows < 1 {
		return ErrInvalid
	}
	if s.LoginShell && (t.isolation != nil || s.LoginBind != "" || s.Argv[1] != AgentShellCommand) {
		return ErrInvalid
	}
	// Only a confirmed absence lets the start go on: any other failure, the
	// caller's cancellation included, returns before a new session can exist.
	switch _, err := t.run(ctx, t.socketOf(s.Key), "has-session", "-t", "="+n); {
	case err == nil:
		started = true // an existing pane may still be consuming its current-key payload
		return ports.ErrWorkSessionExists
	case errors.Is(err, errNoServer), errors.Is(err, ports.ErrWorkSessionMissing):
	default:
		return err
	}
	// A new session always starts its own server.
	own := t.ownSocket(s.Key)
	argv, env := s.Argv, s.Env
	if s.LoginShell {
		argv, err = computerArgv(s.Key, s.Dir, argv, s.Env)
		if err != nil {
			return err
		}
	}
	// Settings of a worker profile, and their MCP file, are installed by the agent isolation only: without it they are
	// refused, and an MCP file never comes without the settings beside it (IMPL-059 B8d2c).
	if (len(s.ProfileSettings) > 0 || len(s.ProfileMCP) > 0) && t.isolation == nil || len(s.ProfileMCP) > 0 && len(s.ProfileSettings) == 0 {
		return ErrInvalid
	}
	switch {
	case t.isolation != nil:
		if err := t.isolation.Prepare(s.Dir); err != nil {
			return err
		}
		if len(s.ProfileSettings) > 0 {
			// The settings file is the root launcher's, in the session root: installed after the folder is
			// shared and before Wrap, so the unit that runs the CLI starts only with it in place (IMPL-059 B8d2a).
			if err := t.isolation.InstallProfileSettings(ctx, s.Dir, s.Principal, s.ProfileSettings, s.ProfileMCP); err != nil {
				return err
			}
		}
		if argv, env, err = t.isolation.Wrap(s.Key, ports.Process{Argv: s.Argv, Env: s.Env, Dir: s.Dir, ToolTokenFile: s.ToolTokenFile, Principal: s.Principal, LoginBind: s.LoginBind}, s.Kept); err != nil {
			return err
		}
	case t.userScope:
		argv = scopeArgvWith(t.scopeBin, s.Key, argv)
	}
	for _, kv := range env {
		if !strings.Contains(kv, "=") || strings.HasPrefix(kv, "BREANS_TOOL_TOKEN=") {
			return ErrInvalid
		}
	}
	args := []string{"new-session", "-d", "-s", n, "-x", strconv.Itoa(s.Cols), "-y", strconv.Itoa(s.Rows), "-c", s.Dir}
	if t.version.sessionEnv() {
		for _, kv := range env {
			args = append(args, "-e", kv)
		}
	} else if len(env) > 0 {
		// tmux before 3.2 has no new-session -e. env(1) sets the variables for
		// the program instead; its argv shows them to this host's users, which
		// is why Config.Env never carries keys. argv[0] is an absolute path;
		// one with "=" would read as an assignment.
		if strings.Contains(argv[0], "=") {
			return ErrInvalid
		}
		argv = append(append([]string{"/usr/bin/env"}, env...), argv...)
	}
	args = append(args, "--")
	args = append(args, argv...)
	if _, err := t.runCmd(t.startCommand(ctx, own, args...), args); err != nil {
		if !errors.Is(err, ports.ErrWorkSessionExists) {
			// A deadline or cancellation can kill the client after the server has
			// created the pane; that pane must not outlive the refused start. A
			// duplicate belongs to another start and is left alone.
			err = errors.Join(err, t.abortStart(ctx, s.Key))
		}
		return err
	}
	started = true // the pane's helper now owns consumption of the private payload
	if err := t.finishStart(ctx, own, n, s); err != nil {
		// The caller removes its payloads of a refused start, so the pane must
		// not keep reading them.
		return errors.Join(err, t.abortStart(ctx, s.Key))
	}
	return nil
}

// finishStart applies what a new session needs after its creation: the manual
// window size and the pending input of the first prompt.
func (t *Tmux) finishStart(ctx context.Context, own, n string, s ports.WorkSessionSpec) error {
	if t.version.perWindowSize() {
		if _, err := t.run(ctx, own, "set-option", "-w", "-t", "="+n+":", "window-size", "manual"); err != nil {
			return err
		}
	}
	if err := t.ResizeWindow(ctx, s.Key, s.Cols, s.Rows); err != nil {
		return err
	}
	if len(s.Input) == 0 {
		return nil
	}
	// The input waits for the CLI's own prompt (Deliver): typed blindly it
	// could answer a first-run question such as a folder trust dialog.
	return os.WriteFile(filepath.Join(t.briefs, s.Key+pendingSuffix), s.Input, 0o600)
}

// abortTimeout bounds the end of a session whose start was refused.
const abortTimeout = 5 * time.Second

// abortStart ends the session that a refused start has just created, with the
// steps of Stop. It runs whatever tmux said of the failed creation: a probe that cannot tell
// is not proof that no pane or unit exists, and a missing session still gets its unit stopped
// and proven. It is detached from the caller's cancellation, so a cancelled
// start still ends its pane. A failure is logged and returned: it carries the isolation's
// unproven stop ([ports.ErrCredentialRecovery]), which the host must record as a hold even
// though the start is refused.
func (t *Tmux) abortStart(ctx context.Context, key string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), abortTimeout)
	defer cancel()
	err := t.Stop(ctx, key)
	if err != nil {
		t.logger.WarnContext(ctx, "refused work session not ended", slog.String("session", key), slog.Any("error", err))
	}
	return err
}

const pendingSuffix = ".pending"

// Pending implements [ports.WorkSessionRuntime].
func (t *Tmux) Pending(context.Context) (map[string]time.Time, error) {
	matches, err := filepath.Glob(filepath.Join(t.briefs, "*"+pendingSuffix))
	if err != nil {
		return nil, err
	}
	out := map[string]time.Time{}
	for _, m := range matches {
		key := strings.TrimSuffix(filepath.Base(m), pendingSuffix)
		if info, err := os.Stat(m); err == nil && keyPattern.MatchString(key) {
			out[key] = info.ModTime()
		}
	}
	return out, nil
}

// DropPending implements [ports.WorkSessionRuntime].
func (t *Tmux) DropPending(key string) {
	if keyPattern.MatchString(key) {
		_ = os.Remove(filepath.Join(t.briefs, key+pendingSuffix))
	}
}

// Deliver implements [ports.WorkSessionRuntime].
func (t *Tmux) Deliver(ctx context.Context, key string) error {
	n, err := name(key)
	if err != nil {
		return err
	}
	file := filepath.Join(t.briefs, key+pendingSuffix)
	input, err := os.ReadFile(file) //nolint:gosec // a file of this adapter's private 0700 directory
	if err != nil {
		return err
	}
	if err := os.Remove(file); err != nil {
		return err
	}
	return t.paste(ctx, key, n, input)
}

// Type implements [ports.WorkSessionRuntime]: a chat message is pasted and
// submitted like the start task, never into the shell after the agent.
func (t *Tmux) Type(ctx context.Context, key string, input []byte) error {
	n, err := name(key)
	if err != nil || len(input) == 0 {
		return ErrInvalid
	}
	return t.paste(ctx, key, n, input)
}

// Keys sends tmux key names (C-c, C-z, Enter) to the pane of key. It is for the probe of the read-only terminal, which needs the keys
// a person types; the browser path writes bytes through [Attachment].
func (t *Tmux) Keys(ctx context.Context, key string, keys ...string) error {
	n, err := name(key)
	if err != nil || len(keys) == 0 {
		return ErrInvalid
	}
	_, err = t.run(ctx, t.socketOf(key), append([]string{"send-keys", "-t", "=" + n + ":"}, keys...)...)
	return err
}

var (
	// readyPrompts are the input prompts of the supported CLIs: Codex's
	// "› " line above its "? for shortcuts" footer and Claude's "❯ " line
	// framed by rules (both may draw a no-break space after the mark). A
	// selection list ("❯ No, exit") is not framed.
	codexPrompt  = regexp.MustCompile(`(?m)^\s*›[ \x{00A0}]`)
	claudePrompt = regexp.MustCompile(`(?m)^─{8,}[^\n]*\n❯[ \x{00A0}].*\n─{8,}`)
)

// questionHint matches an interactive question the user has to answer,
// including the supported Codex update picker's choices, not its passive banner.
var questionHint = regexp.MustCompile(`trust this folder|Do you trust|Enter to confirm|\(y/n\)|\[Y/n\]|\[y/N\]|Press Enter to continue|Update now \(runs|Skip until next version`)

// Readiness implements [ports.WorkSessionRuntime]. A program that sets the
// awaiting-input title (the fake agent) is ready by its own confirmation.
func (t *Tmux) Readiness(ctx context.Context, key string) (ports.InputReadiness, error) {
	n, err := name(key)
	if err != nil {
		return ports.InputStarting, err
	}
	socket := t.socketOf(key)
	title, err := t.run(ctx, socket, "display-message", "-p", "-t", "="+n+":", "#{pane_title}")
	if err != nil {
		return ports.InputStarting, err
	}
	if strings.TrimSpace(string(title)) == AwaitingInputTitle {
		return ports.InputReady, nil
	}
	if _, shell := ParseShellTitle(string(title)); shell {
		// The CLI exited: its last screen may still show a prompt, but the
		// pane now belongs to the shell, which must never receive the task.
		return ports.InputClosed, nil
	}
	screen, err := t.run(ctx, socket, "capture-pane", "-p", "-t", "="+n+":")
	if err != nil {
		return ports.InputStarting, err
	}
	return ScreenReadiness(string(screen)), nil
}

// ScreenReadiness classifies a captured screen of a CLI: a question the user
// has to answer, the CLI's input prompt, or still starting.
func ScreenReadiness(text string) ports.InputReadiness {
	ready := codexPrompt.MatchString(text) && strings.Contains(text, "for shortcuts") || claudePrompt.MatchString(text)
	// Codex leaves its informational update banner above a usable prompt.
	// An update notice without that prompt, or with picker choices, still blocks input.
	if questionHint.MatchString(text) || strings.Contains(text, "Update available") && !ready {
		return ports.InputQuestion
	}
	if ready && strings.Contains(text, busyHint) {
		return ports.InputBusy
	}
	if ready {
		return ports.InputReady
	}
	return ports.InputStarting
}

// busyHint is what Codex and Claude draw while they work on a turn (their
// prompt stays visible meanwhile).
const busyHint = "esc to interrupt"

// paste loads input from a private file into a session buffer, pastes it
// (bracketed when the program asked for it) and submits it with Enter. The
// buffer never outlives the call: tmux up to 3.6 answers an OSC 52 query
// with the newest paste buffer (up to 3.3 a named one too; 3.7 adds
// get-clipboard, set off here).
func (t *Tmux) paste(ctx context.Context, key, n string, input []byte) error {
	t.mu.Lock()
	lock := t.pasting[key]
	if lock == nil {
		lock = &sync.Mutex{}
		t.pasting[key] = lock
	}
	t.mu.Unlock()
	lock.Lock()
	defer lock.Unlock()
	file := filepath.Join(t.briefs, key+".input")
	// key passed name(): 16–64 [a-z0-9], so file stays in the private briefs dir.
	if err := os.WriteFile(file, input, 0o600); err != nil { //nolint:gosec // validated key inside this adapter's 0700 directory
		return err
	}
	socket := t.socketOf(key)
	_, err := t.run(ctx, socket, "load-buffer", "-b", n, file)
	_ = os.Remove(file)
	if err != nil {
		return err
	}
	pasted := false
	defer func() {
		if !pasted {
			// Every way out but the paste itself, which deleted it (-d); a server that is gone took it along.
			_, _ = t.run(context.WithoutCancel(ctx), socket, "delete-buffer", "-b", n)
		}
	}()
	// tmux 3.3a (Debian 12) crashes the whole server when pasting into a
	// pane whose program already exited, e.g. a launcher refusal. Such a
	// session is not a start: it is removed.
	state, err := t.run(ctx, socket, "display-message", "-p", "-t", "="+n+":", "#{pane_dead}|#{pane_title}")
	dead, title, _ := strings.Cut(strings.TrimSpace(string(state)), "|")
	if err != nil || dead == "1" {
		// The session is removed by the one stop-and-prove path: a pane check that failed says nothing
		// of the unit, whose completion must be proven (J4).
		return errors.Join(errExitedAtStart, t.abortStart(ctx, key))
	}
	if _, shell := ParseShellTitle(title); shell {
		// The CLI exited since its prompt was seen: the shell has the pane.
		return ports.ErrInputClosed
	}
	if _, err := t.run(ctx, socket, "paste-buffer", "-p", "-d", "-b", n, "-t", "="+n+":"); err != nil {
		return err
	}
	pasted = true
	_, err = t.run(ctx, socket, "send-keys", "-t", "="+n+":", "Enter")
	return err
}

// staleSocketAge protects the socket of a server that is just starting
// (Start of the same key): only an older socket without a server is removed.
const staleSocketAge = 10 * time.Second

// List reports the sessions of this adapter, found by the sockets of their
// servers — after a restart of the host worker too. A socket without a
// running server has none; when it is this adapter's own, older than
// [staleSocketAge] (a server gone with a reboot or a crash), it is removed.
// A server that cannot be read is logged and its session reported as
// alive with the last state read from it (or a running agent when none was
// read since this adapter started): the host worker reports only what List
// returns, and the orchestrator ends a session it does not hear about. Only
// an ended ctx, or an unreadable server of an earlier version (whose sessions
// cannot be named, so their absence is not known), fails the whole list.
func (t *Tmux) List(ctx context.Context) ([]orch.LiveWorkSession, error) {
	sockets, err := filepath.Glob(filepath.Join(t.sockets, socketPrefix+"*"))
	if err != nil {
		return nil, err
	}
	if _, err := os.Lstat(t.legacy); err == nil {
		sockets = append(sockets, t.legacy)
	}
	var live []orch.LiveWorkSession
	for _, socket := range sockets {
		own := socket != t.legacy
		if own && !keyPattern.MatchString(strings.TrimPrefix(filepath.Base(socket), socketPrefix)) {
			continue
		}
		key := strings.TrimPrefix(filepath.Base(socket), socketPrefix)
		found, err := t.listServer(ctx, socket)
		switch {
		case ctx.Err() != nil:
			return nil, ctx.Err()
		case errors.Is(err, errNoServer):
			if own {
				t.forgetSeen(key)
				t.removeStale(socket)
			}
			continue
		case err != nil:
			// tmux's own error text, never terminal content.
			t.logger.WarnContext(ctx, "work session server unreadable; reported as last seen", slog.String("socket", filepath.Base(socket)), slog.Any("error", err))
			if own {
				live = append(live, t.lastSeen(key))
				continue
			}
			// The shared server of an earlier version holds sessions this list cannot name: their
			// state is unknown, not absent. The list fails, so that nobody takes them for gone.
			return nil, fmt.Errorf("legacy work session server unreadable: %w", err)
		}
		if own {
			t.remember(key, found)
		}
		for _, session := range found {
			// A session's own server holds that session only.
			if !own || socket == t.ownSocket(session.Key) {
				live = append(live, session)
			}
		}
	}
	return live, nil
}

// lastSeen is the last state read from a session's own server, or a
// running agent when none was read since this adapter started.
func (t *Tmux) lastSeen(key string) orch.LiveWorkSession {
	t.mu.Lock()
	defer t.mu.Unlock()
	if l, ok := t.seen[key]; ok {
		return l
	}
	return orch.LiveWorkSession{Key: key, Alive: true, Phase: orch.WorkPhaseAgent}
}

// remember keeps what a session's own server reported; a server without
// its session forgets it.
func (t *Tmux) remember(key string, found []orch.LiveWorkSession) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.seen, key)
	for _, l := range found {
		if l.Key == key {
			t.seen[key] = l
		}
	}
}

// forgetSeen drops the remembered state of a session that has no server.
func (t *Tmux) forgetSeen(key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.seen, key)
}

// removeStale removes a socket of this adapter's directory that no server
// answers: a socket, not a link, of this user, older than [staleSocketAge].
func (t *Tmux) removeStale(socket string) {
	info, err := os.Lstat(socket)
	if err != nil || info.Mode().Type() != os.ModeSocket || time.Since(info.ModTime()) < staleSocketAge {
		return
	}
	if st, ok := info.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != os.Getuid() {
		return
	}
	_ = os.Remove(socket)
}

// listServer reports the sessions of one server; [errNoServer] when none runs.
func (t *Tmux) listServer(ctx context.Context, socket string) ([]orch.LiveWorkSession, error) {
	// A printable separator: tmux escapes control characters such as tab
	// in formats when the client locale is not UTF-8. The title comes last.
	out, err := t.run(ctx, socket, "list-panes", "-a", "-F", "#{session_name}|#{pane_dead}|#{pane_title}")
	if err != nil {
		return nil, err
	}
	var live []orch.LiveWorkSession
	for line := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
		fields := strings.SplitN(line, "|", 3)
		if len(fields) < 2 {
			continue
		}
		key, ok := strings.CutPrefix(fields[0], namePrefix)
		if !ok || !keyPattern.MatchString(key) {
			continue
		}
		dead := fields[1] == "1"
		title := ""
		if len(fields) == 3 {
			title = fields[2]
		}
		session := orch.LiveWorkSession{Key: key, Alive: !dead, AwaitingInput: !dead && title == AwaitingInputTitle, Phase: orch.WorkPhaseAgent}
		if code, shell := ParseShellTitle(title); shell && !dead {
			session.Phase, session.AgentExitCode = orch.WorkPhaseShell, &code
		}
		live = append(live, session)
	}
	return live, nil
}

// Interrupt sends Ctrl+C to the session's pane: the program decides what
// an interrupt means; nothing is rolled back (08 §5).
func (t *Tmux) Interrupt(ctx context.Context, key string) error {
	n, err := name(key)
	if err != nil {
		return err
	}
	_, err = t.run(ctx, t.socketOf(key), "send-keys", "-t", "="+n+":", "C-c")
	if errors.Is(err, errNoServer) {
		return ports.ErrWorkSessionMissing
	}
	return err
}

// scopeUnit names the systemd user scope of a session.
func scopeUnit(key string) string { return "breans-ws-" + key + ".scope" }

// ScopeArgv wraps argv in its own systemd user scope, so the session's whole
// process tree is one cgroup that Stop can kill.
func ScopeArgv(key string, argv []string) []string {
	return scopeArgvWith(ServerScopeLauncher, key, argv)
}

// scopeArgvWith is ScopeArgv with the scope launcher given.
func scopeArgvWith(launcher, key string, argv []string) []string {
	return append([]string{launcher, "--user", "--scope", "--quiet", "--unit", strings.TrimSuffix(scopeUnit(key), ".scope"), "--"}, argv...)
}

// Stop kills the session and its whole process tree (MT-T07): the
// isolation unit or user scope cgroup when there is one, and in every case
// each descendant of the pane collected before the kill — including ones
// that left the pane's process group with setsid — TERM, then KILL after
// the grace. The session's own server ends with it; a shared server of an
// earlier version keeps its other sessions. A missing session is already
// stopped; a survivor is an error.
func (t *Tmux) Stop(ctx context.Context, key string) error {
	n, err := name(key)
	if err != nil {
		return err
	}
	t.forget(key)
	t.forgetSeen(key)
	socket := t.socketOf(key)
	// An unknown state of the pane (a tmux command that fails for another reason than a missing
	// session) is not a finished cleanup. The unit stop and its completion proof are attempted
	// whatever tmux reports, and a missing proof comes back as an unproven stop, which the host
	// turns into a recovery hold; the tmux error is returned beside it.
	var tmuxErr error
	var tree []int
	out, err := t.run(ctx, socket, "display-message", "-p", "-t", "="+n+":", "#{pane_pid}")
	switch {
	case errors.Is(err, errNoServer) || errors.Is(err, ports.ErrWorkSessionMissing):
		return errors.Join(t.endServer(ctx, key), t.stopUnit(ctx, key))
	case err != nil:
		tmuxErr = err
	default:
		pid, _ := strconv.Atoi(strings.TrimSpace(string(out)))
		tree = descendants(ctx, pid)
		if _, err := t.run(ctx, socket, "kill-session", "-t", "="+n); err != nil && !errors.Is(err, ports.ErrWorkSessionMissing) && !errors.Is(err, errNoServer) {
			tmuxErr = err
		}
	}
	serverErr := t.endServer(ctx, key)
	unitErr := t.stopUnit(ctx, key)
	return errors.Join(tmuxErr, serverErr, unitErr, killTree(ctx, tree))
}

// endServer ends the session's own server, if one still runs (exit-empty
// ends it with its last session anyway), and removes its socket, which tmux
// leaves behind; the shared server of an earlier version is never killed here.
//
// A kill-server that fails for another reason than a server that is already gone is returned:
// the server may still hold the pane (I3).
func (t *Tmux) endServer(ctx context.Context, key string) error {
	own := t.ownSocket(key)
	if _, err := os.Lstat(own); err != nil {
		return nil
	}
	_, err := t.run(ctx, own, "kill-server")
	if errors.Is(err, errNoServer) || errors.Is(err, ports.ErrWorkSessionMissing) {
		err = nil
	}
	_ = os.Remove(own)
	return err
}

// stopUnit ends the cgroup of the session's isolation unit or user scope;
// an isolation unit whose stop is not proven is an error.
func (t *Tmux) stopUnit(ctx context.Context, key string) error {
	switch {
	case t.isolation != nil:
		return t.isolation.Stop(key)
	case t.userScope:
		cmd := exec.CommandContext(ctx, "/usr/bin/systemctl", "--user", "kill", "--signal=SIGKILL", scopeUnit(key)) //nolint:gosec // fixed unit name of a validated key
		cmd.Env, cmd.Dir = t.env, "/"
		_ = cmd.Run()
	}
	return nil
}

// descendants lists root and every process below it by parent links, read
// from ps (Linux and macOS) before anything is killed.
func descendants(ctx context.Context, root int) []int {
	if root <= 1 {
		return nil
	}
	out, err := exec.CommandContext(ctx, "ps", "-A", "-o", "pid=,ppid=").Output()
	if err != nil {
		return []int{root}
	}
	children := map[int][]int{}
	for line := range strings.SplitSeq(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		pid, err1 := strconv.Atoi(fields[0])
		ppid, err2 := strconv.Atoi(fields[1])
		if err1 == nil && err2 == nil {
			children[ppid] = append(children[ppid], pid)
		}
	}
	tree := []int{root}
	for i := 0; i < len(tree) && i < 4096; i++ {
		tree = append(tree, children[tree[i]]...)
	}
	return tree
}

func alive(pid int) bool { return syscall.Kill(pid, 0) == nil }

// errSurvivor reports a process of a stopped session that would not die.
var errSurvivor = errors.New("a work session process survived the stop")

// killTree sends TERM to every process (and its group), waits up to two
// seconds or until ctx ends, then KILLs the rest and checks none is alive.
func killTree(ctx context.Context, tree []int) error {
	signal := func(sig syscall.Signal) {
		for _, pid := range tree {
			_ = syscall.Kill(-pid, sig)
			_ = syscall.Kill(pid, sig)
		}
	}
	living := func() bool { return slices.ContainsFunc(tree, alive) }
	if len(tree) == 0 || !living() {
		return nil
	}
	signal(syscall.SIGTERM)
	grace := time.NewTimer(2 * time.Second)
	defer grace.Stop()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
wait:
	for living() {
		select {
		case <-tick.C:
		case <-ctx.Done():
			break wait
		case <-grace.C:
			break wait
		}
	}
	signal(syscall.SIGKILL)
	deadline := time.Now().Add(time.Second)
	for living() {
		if time.Now().After(deadline) {
			return errSurvivor
		}
		time.Sleep(20 * time.Millisecond)
	}
	return ctx.Err()
}

// forget removes the private instruction files of a session.
func (t *Tmux) forget(key string) {
	t.mu.Lock()
	delete(t.pasting, key)
	t.mu.Unlock()
	matches, _ := filepath.Glob(filepath.Join(t.briefs, key+".*"))
	for _, m := range matches {
		_ = os.Remove(m)
	}
}

// maxCapture bounds the replay of one attach.
const maxCapture = 256 << 10

// Capture returns the current screen and bounded history with colors, as
// terminal bytes with CRLF line ends, for the replay of a new attach.
func (t *Tmux) Capture(ctx context.Context, key string) ([]byte, error) {
	n, err := name(key)
	if err != nil {
		return nil, err
	}
	out, err := t.run(ctx, t.socketOf(key), "capture-pane", "-p", "-e", "-J", "-S", "-1000", "-t", "="+n+":")
	if errors.Is(err, errNoServer) {
		return nil, ports.ErrWorkSessionMissing
	}
	if err != nil {
		return nil, err
	}
	out = bytes.TrimRight(out, "\n")
	if len(out) > maxCapture {
		out = out[len(out)-maxCapture:]
		if i := bytes.IndexByte(out, '\n'); i >= 0 {
			out = out[i+1:]
		}
	}
	return bytes.ReplaceAll(out, []byte("\n"), []byte("\r\n")), nil
}

// ResizeWindow sets the session window size; only the writer calls it. With
// tmux before 2.9 there is no resize-window: the window then follows the
// smallest attached client, which the writer's own client resize
// ([Attachment.Resize]) already drives, so this is a no-op.
func (t *Tmux) ResizeWindow(ctx context.Context, key string, cols, rows int) error {
	n, err := name(key)
	if err != nil || cols < 1 || rows < 1 {
		return ErrInvalid
	}
	if !t.version.perWindowSize() {
		return nil
	}
	_, err = t.run(ctx, t.socketOf(key), "resize-window", "-t", "="+n+":", "-x", strconv.Itoa(cols), "-y", strconv.Itoa(rows))
	return err
}

// ErrReadOnly refuses a write through a viewing attachment.
var ErrReadOnly = errors.New("read-only attachment")

// clientReadyTimeout bounds the wait of Attach for the client's first paint.
const clientReadyTimeout = 2 * time.Second

// firstRead is the first output of a tmux client.
type firstRead struct {
	data []byte
	err  error
}

// Attachment is one tmux client on a PTY. Read is for one goroutine at a time.
type Attachment struct {
	pty      *os.File
	cmd      *exec.Cmd
	done     chan struct{}
	readOnly bool
	// first is the pending first read while the client is still starting, head
	// what Attach already received from it, and headErr the error that ended it.
	first   chan firstRead
	head    []byte
	headErr error
}

// Attach starts a tmux client of the session on a new PTY. A viewing
// attachment refuses every write itself; tmux's own read-only client flag
// is not used because it also blocks the server-side Ctrl+C of Interrupt.
// Closing the attachment detaches only this client; the session keeps
// running (08 §5). Attach returns once the client has painted its first
// screen (at most [clientReadyTimeout]): tmux 2.8 discards keys that reach
// the PTY before the client has put it in raw mode, so a writer's first line
// would otherwise be lost. That output is returned by the first Read. A
// cancelled ctx ends the wait, closes the client and returns the ctx error.
func (t *Tmux) Attach(ctx context.Context, key string, readOnly bool, cols, rows int) (ports.TerminalAttachment, error) {
	n, err := name(key)
	if err != nil || cols < 1 || rows < 1 {
		return nil, ErrInvalid
	}
	socket := t.socketOf(key)
	if _, err := t.run(ctx, socket, "has-session", "-t", "="+n); err != nil {
		if errors.Is(err, errNoServer) {
			return nil, ports.ErrWorkSessionMissing
		}
		return nil, err
	}
	args := []string{"-S", socket, "-f", t.conf, "attach-session", "-t", "=" + n}
	cmd := exec.Command(t.bin, args...) //nolint:gosec,noctx // fixed tmux binary; the attachment owns the client lifetime
	cmd.Env = append(append([]string{}, t.env...), "TERM=xterm-256color")
	cmd.Dir = "/"
	f, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: uint16(cols), Rows: uint16(rows)}) //nolint:gosec // bounded by the caller
	if err != nil {
		return nil, err
	}
	first := make(chan firstRead, 1)
	a := &Attachment{pty: f, cmd: cmd, done: make(chan struct{}), readOnly: readOnly, first: first}
	go func() { _ = cmd.Wait(); close(a.done) }()
	go func() {
		buf := make([]byte, 32<<10)
		n, err := f.Read(buf)
		first <- firstRead{buf[:n], err}
	}()
	wait := time.NewTimer(clientReadyTimeout)
	defer wait.Stop()
	select {
	case r := <-first:
		a.first, a.head, a.headErr = nil, r.data, r.err
	case <-wait.C:
		// A slow client: Read hands over its first output when it arrives.
	case <-ctx.Done():
		// The caller gave up: no client is left running behind it.
		_ = a.Close()
		return nil, ctx.Err()
	}
	return a, nil
}

// Read returns rendered terminal bytes of the client.
func (a *Attachment) Read(p []byte) (int, error) {
	if a.first != nil {
		r := <-a.first
		a.first, a.head, a.headErr = nil, r.data, r.err
	}
	if len(a.head) > 0 {
		n := copy(p, a.head)
		a.head = a.head[n:]
		return n, nil
	}
	if a.headErr != nil {
		err := a.headErr
		a.headErr = nil
		return 0, err
	}
	return a.pty.Read(p)
}

// Write sends keys to the session through the client.
func (a *Attachment) Write(p []byte) (int, error) {
	if a.readOnly {
		return 0, ErrReadOnly
	}
	return a.pty.Write(p)
}

// Resize changes the client's terminal size.
func (a *Attachment) Resize(cols, rows int) error {
	if cols < 1 || rows < 1 {
		return ErrInvalid
	}
	return pty.Setsize(a.pty, &pty.Winsize{Cols: uint16(cols), Rows: uint16(rows)}) //nolint:gosec // validated above
}

// Close detaches the client and waits for it to exit.
func (a *Attachment) Close() error {
	if a.cmd.Process != nil {
		_ = a.cmd.Process.Signal(syscall.SIGTERM)
	}
	select {
	case <-a.done:
	case <-time.After(2 * time.Second):
		if a.cmd.Process != nil {
			_ = a.cmd.Process.Kill()
		}
		<-a.done
	}
	return a.pty.Close()
}
