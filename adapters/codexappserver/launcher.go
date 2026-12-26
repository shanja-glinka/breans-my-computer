package codexappserver

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

const (
	// defaultHandshake bounds the initialize request when Config leaves HandshakeTimeout zero.
	defaultHandshake = 10 * time.Second
	// defaultGrace is the delay between TERM and KILL when Config leaves Grace zero.
	defaultGrace = 5 * time.Second
	// defaultClientName and defaultClientVersion identify the host in initialize when the spec leaves them empty.
	defaultClientName    = "threads-host"
	defaultClientVersion = "1.0"
	// maxOutput is the stdout bound handed to the process runner. processhost bounds stdout cumulatively over the whole
	// session (processhost/session.go read) and keeps the count in an int64 one above the bound, so math.MaxInt itself would
	// overflow; MaxInt-1 is the largest value that keeps a long-lived server running.
	maxOutput = math.MaxInt - 1
	// maxLine bounds one line of the server's output (IMPL-083): a notification carries a whole item, so it may be far longer
	// than the runner's default line bound of 256 KiB.
	maxLine = 16 << 20
	// defaultWriteTimeout bounds one write to the server's stdin (review F09).
	defaultWriteTimeout = 30 * time.Second
)

// errWriteStalled reports a write to stdin that the server did not take within the write timeout; the process was killed.
var errWriteStalled = errors.New("codex app-server stopped reading its input")

// Config is the setup of a [Launcher].
type Config struct {
	// Sessions starts the server process; the host worker's process runner implements it.
	Sessions ports.SessionRunner
	// HandshakeTimeout bounds the initialize request; zero means 10 seconds.
	HandshakeTimeout time.Duration
	// Grace is the delay between TERM and KILL when the server is closed; zero means 5 seconds.
	Grace time.Duration
	// WriteTimeout bounds one write to the server's stdin; zero means 30 seconds (review F09).
	WriteTimeout time.Duration
}

// Launcher implements [ports.AgentServerLauncher] with `codex app-server` over stdio.
type Launcher struct {
	cfg Config
}

var _ ports.AgentServerLauncher = (*Launcher)(nil)

// NewLauncher returns a launcher that starts its servers through cfg.Sessions.
func NewLauncher(cfg Config) (*Launcher, error) {
	if cfg.Sessions == nil {
		return nil, errors.New("codex app-server session runner required")
	}
	if cfg.HandshakeTimeout <= 0 {
		cfg.HandshakeTimeout = defaultHandshake
	}
	if cfg.Grace <= 0 {
		cfg.Grace = defaultGrace
	}
	return &Launcher{cfg: cfg}, nil
}

// Launch starts `spec.Bin app-server` with the spec.Settings as -c arguments, in spec.Dir with spec.Env for spec.Principal,
// and performs the initialize handshake
// within the handshake timeout. spec.ToolCalls answers the dynamic tool calls of the server. The process outlives ctx: ctx bounds the handshake only, and the server ends with
// [ports.AgentServer.Close] or when the process exits by itself. A process that never started wraps [ports.ErrNotStarted].
func (l *Launcher) Launch(ctx context.Context, spec ports.AgentServerSpec) (ports.AgentServer, error) {
	if spec.Bin == "" {
		return nil, errors.Join(ports.ErrNotStarted, errors.New("codex app-server binary is empty"))
	}
	var tracked trackedRunner
	workIO, _ := ctx.(workProcessIO)
	if spec.NativeCalls != nil {
		var ok bool
		tracked, ok = l.cfg.Sessions.(trackedRunner)
		if !ok || workIO != nil {
			return nil, errors.Join(ports.ErrNotStarted, errors.New("codex hands requires a dedicated tracked process runner"))
		}
	}
	argv := []string{spec.Bin, "app-server"}
	for _, setting := range spec.Settings {
		argv = append(argv, "-c", setting)
	}
	proc := ports.Process{
		Principal:    spec.Principal,
		Executable:   spec.Executable,
		Argv:         argv,
		Env:          spec.Env,
		Dir:          spec.Dir,
		MaxOutput:    maxOutput,
		MaxLineBytes: maxLine,
		Grace:        l.cfg.Grace,
		LoginBind:    spec.LoginBind,
		Journals:     slices.Clone(spec.Journals),
		LauncherTurn: spec.LauncherTurn,
	}
	// The process runner ends a session whose start context is cancelled, so the context is detached: a request-scoped
	// context must not end the server.
	var sess ports.Session
	start := func() error {
		var err error
		if tracked != nil {
			sess, err = tracked.StartTracked(context.WithoutCancel(ctx), proc, nil)
		} else {
			sess, err = l.cfg.Sessions.Start(context.WithoutCancel(ctx), proc)
		}
		return err
	}
	var err error
	if owner, ok := ctx.(interface{ RunWorkSpawn(func() error) error }); ok {
		err = owner.RunWorkSpawn(start)
	} else {
		err = start()
	}
	if err != nil {
		if sess != nil {
			if tree, ok := sess.(sessionTree); tracked != nil && ok {
				stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
				defer cancel()
				return nil, errors.Join(err, tree.EndTree(stop, l.cfg.Grace))
			}
			sess.Kill()
			return nil, errors.Join(err, sess.Wait())
		}
		return nil, errors.Join(ports.ErrNotStarted, err)
	}
	var home string
	for _, entry := range spec.Env {
		if value, ok := strings.CutPrefix(entry, "CODEX_HOME="); ok {
			home = value
		}
	}
	var s *server
	if tracked == nil {
		s = newServer(sess, spec.ToolCalls, l.cfg.WriteTimeout, home, workIO)
	} else {
		tree, ok := sess.(sessionTree)
		if !ok {
			sess.Kill()
			return nil, errors.Join(ports.ErrNotStarted, errors.New("codex hands session cannot prove that its process tree ended"))
		}
		state := &nativeState{
			decide: spec.NativeCalls, tree: tree, grace: l.cfg.Grace,
			threads: make(map[string]nativeThread), accepted: make(map[nativeItem]bool), steered: make(map[string]map[string]bool),
		}
		s = newServerWithNative(sess, spec.ToolCalls, l.cfg.WriteTimeout, home, state)
	}
	if err := s.handshake(ctx, spec, l.cfg.HandshakeTimeout); err != nil {
		closeErr := s.Close()
		return nil, errors.Join(err, closeErr)
	}
	if tracked != nil {
		setup, cancel := context.WithTimeout(ctx, l.cfg.HandshakeTimeout)
		defer cancel()
		if err := s.checkNativeExtensions(setup, ""); err != nil {
			return nil, errors.Join(err, s.Close())
		}
		if err := configureNativeSkills(setup, s.call, spec.Dir, home, spec.SkillRoots); err != nil {
			return nil, errors.Join(err, s.Close())
		}
	}
	return s, nil
}

// handshake sends initialize and then the initialized notification, as the protocol requires before any other request.
func (s *server) handshake(ctx context.Context, spec ports.AgentServerSpec, timeout time.Duration) error {
	hctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	name, version := spec.ClientName, spec.ClientVersion
	if name == "" {
		name = defaultClientName
	}
	if version == "" {
		version = defaultClientVersion
	}
	info := map[string]string{"name": name, "version": version}
	// experimentalApi is what the dynamic tools of a thread need on codex-cli 0.174.0.
	params := map[string]any{"clientInfo": info, "capabilities": map[string]any{"experimentalApi": true}}
	if err := s.call(hctx, "initialize", params, nil); err != nil {
		return fmt.Errorf("codex app-server initialize: %w", err)
	}
	if err := s.notify("initialized", map[string]any{}); err != nil {
		return fmt.Errorf("codex app-server initialized: %w", err)
	}
	return nil
}
