package processhost

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Session is one interactive process group started by [Start]: stdout is
// delivered line by line up to a byte bound, stdin accepts lines, and the
// group is killed on cancellation, on the bound or on Kill. It is the
// narrow interactive port of SM-A11 step 3, never a terminal.
type Session struct {
	cmd    *exec.Cmd
	cancel context.CancelFunc
	stdin  io.WriteCloser
	lines  chan string
	hook   func(syscall.Signal)
	tree   *processTree
	grace  time.Duration
	record *Registry
	forget sync.Once

	mu       sync.Mutex
	exceeded bool
	// lineErr is why reading stopped before the end of the output (a line above the bound).
	lineErr error
	waited  bool
	waitErr error
	done    chan struct{}
}

// Start begins cfg as an interactive session. MaxOutput bounds the bytes
// read from stdout and stderr together; Grace is the TERM→KILL delay.
func Start(ctx context.Context, cfg Config) (*Session, error) {
	return StartWithFiles(ctx, cfg, nil)
}

// StartWithFiles starts an interactive session with trusted descriptors inherited at fd 3 and above.
// The caller owns its copies of the descriptors.
func StartWithFiles(ctx context.Context, cfg Config, files []*os.File) (*Session, error) {
	if len(cfg.Command) == 0 || cfg.Grace <= 0 || cfg.MaxOutput <= 0 {
		return nil, errors.New("invalid process limits")
	}
	ctx, cancel := context.WithCancel(ctx)
	runCtx := ctx
	if cfg.TrackTree {
		// Tree cleanup owns every signal for tracked sessions, including after cancellation or exit.
		runCtx = context.WithoutCancel(ctx)
	}
	cmd := exec.CommandContext(runCtx, cfg.Command[0], cfg.Command[1:]...) //nolint:gosec // command comes only from trusted deployment configuration
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.ExtraFiles = files
	marker, markErr := markRun(&cfg)
	if markErr != nil {
		cancel()
		return nil, markErr
	}
	cmd.Env, cmd.Dir = cfg.Env, cfg.Dir
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	// Wait must reap the child even if the Lines consumer is slow. An
	// exec.Cmd.StdoutPipe would be closed by Wait while the reader still
	// has final frames to drain. Give the reader ownership of its pipe.
	stdout, output, err := os.Pipe()
	if err != nil {
		_ = stdin.Close()
		cancel()
		return nil, err
	}
	cmd.Stdout, cmd.Stderr = output, output
	s := &Session{cmd: cmd, cancel: cancel, stdin: stdin, lines: make(chan string, 64), hook: cfg.Signal, done: make(chan struct{})}
	if !cfg.TrackTree {
		cmd.Cancel = func() error {
			if s.hook != nil {
				s.hook(syscall.SIGTERM)
			}
			return signalGroup(cmd, syscall.SIGTERM)
		}
	}
	cmd.WaitDelay = cfg.Grace
	err = cmd.Start()
	_ = output.Close()
	if err != nil {
		_ = stdout.Close()
		cancel()
		return nil, &StartError{cause: err}
	}
	if cfg.TrackTree {
		s.tree = newSessionTree(cmd.Process.Pid, marker)
		s.grace = cfg.Grace
	}
	if cfg.Registry != nil {
		if err := cfg.Registry.record(cmd.Process.Pid, marker, cfg.LauncherTurn); err != nil {
			// Not run unrecorded (see Run): the group is ended before the session is returned.
			if s.tree != nil {
				if err := s.EndTree(context.Background(), 0); err != nil {
					// The leader still has its original process identity until Wait reaps it.
					_ = cmd.Process.Kill()
				}
			} else {
				_ = signalGroup(cmd, syscall.SIGKILL)
			}
			_ = cmd.Wait()
			_ = stdout.Close()
			cancel()
			return nil, fmt.Errorf("record process group: %w", err)
		}
		s.record = cfg.Registry
	}
	go func() {
		defer func() { _ = stdout.Close() }()
		s.read(ctx, sessionOutput{pipe: stdout, grace: cfg.Grace}, cfg.MaxOutput, cfg.MaxLine)
	}()
	go func() {
		err := cmd.Wait()
		if s.tree == nil {
			if s.hook != nil {
				s.hook(syscall.SIGKILL)
			}
			_ = signalGroup(cmd, syscall.SIGKILL)
			if cfg.Registry != nil {
				_ = cfg.Registry.forget(cmd.Process.Pid)
			}
		}
		// Wake an outstanding read to switch to bounded reads. The pipe
		// may already have drained and closed.
		_ = stdout.SetReadDeadline(time.Now())
		s.mu.Lock()
		s.waitErr, s.waited = err, true
		s.mu.Unlock()
		close(s.done)
	}()
	if s.tree != nil {
		go s.watchTree(ctx)
	}
	return s, nil
}

// sessionOutput bounds a blocked read after child exit (a descendant might
// still hold the writer). Waiting for a consumer to accept prior lines must
// not spend this budget or discard a final frame already buffered in the pipe.
type sessionOutput struct {
	pipe  *os.File
	grace time.Duration
}

func (r sessionOutput) Read(b []byte) (int, error) {
	n, err := r.pipe.Read(b)
	if n != 0 || !errors.Is(err, os.ErrDeadlineExceeded) {
		return n, err
	}
	if err := r.pipe.SetReadDeadline(time.Now().Add(r.grace)); err != nil {
		return 0, err
	}
	return r.pipe.Read(b)
}

func (s *Session) read(ctx context.Context, r io.Reader, limit, maxLine int) {
	defer close(s.lines)
	if maxLine <= 0 {
		maxLine = defaultMaxLine
	}
	scanner := bufio.NewScanner(io.LimitReader(r, int64(limit)+1))
	scanner.Buffer(make([]byte, 64<<10), maxLine)
	total := 0
	for scanner.Scan() {
		line := scanner.Text()
		total += len(line) + 1
		if total > limit {
			s.mu.Lock()
			s.exceeded = true
			s.mu.Unlock()
			s.Kill()
			return
		}
		select {
		case s.lines <- strings.TrimRight(line, "\r"):
		case <-ctx.Done():
			return
		}
	}
	if err := scanner.Err(); err != nil {
		// A line above the bound stops the scan: the session cannot go on reading its peer, so it ends, and Wait says why.
		s.mu.Lock()
		s.lineErr = err
		s.mu.Unlock()
		s.Kill()
	}
}

// defaultMaxLine is the bound of one output line of a session when its config names none.
const defaultMaxLine = 256 << 10

// Lines implements the session port.
func (s *Session) Lines() <-chan string { return s.lines }

// Write implements the session port.
func (s *Session) Write(line string) error {
	_, err := io.WriteString(s.stdin, line+"\n")
	return err
}

// SupportsWriteDeadline checks that the actual stdin can enforce a write deadline.
func (s *Session) SupportsWriteDeadline() bool {
	f, ok := s.stdin.(*os.File)
	return ok && f.SetWriteDeadline(time.Time{}) == nil
}

// PipeWriteDeadlinesSupported checks the OS pipe mechanism used by interactive stdin.
func PipeWriteDeadlinesSupported() bool {
	r, w, err := os.Pipe()
	if err != nil {
		return false
	}
	defer func() { _ = r.Close(); _ = w.Close() }()
	return w.SetWriteDeadline(time.Now()) == nil && w.SetWriteDeadline(time.Time{}) == nil
}

// WriteLineUntil writes the complete line, including its delimiter, with an OS pipe deadline.
// The caller owns the session's writer until it returns.
func (s *Session) WriteLineUntil(line string, deadline time.Time) (int, error) {
	if !time.Now().Before(deadline) {
		return 0, context.DeadlineExceeded
	}
	f, ok := s.stdin.(*os.File)
	if !ok {
		return 0, os.ErrNoDeadline
	}
	if err := f.SetWriteDeadline(deadline); err != nil {
		return 0, err
	}
	n, err := io.WriteString(f, line+"\n")
	return n, errors.Join(err, f.SetWriteDeadline(time.Time{}))
}

// Wait implements the session port: it returns after the process exited.
func (s *Session) Wait() error {
	<-s.done
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.exceeded {
		return errors.New("process exceeded output byte limit")
	}
	if s.lineErr != nil {
		return fmt.Errorf("process output line: %w", s.lineErr)
	}
	if s.waitErr != nil {
		return fmt.Errorf("process failed: %w", s.waitErr)
	}
	return nil
}

// Kill implements the session port.
func (s *Session) Kill() {
	s.cancel()
	_ = s.stdin.Close()
	if s.tree != nil {
		_ = s.EndTree(context.Background(), s.grace)
		return
	}
	select {
	case <-s.done:
	case <-time.After(5 * time.Second):
		if s.hook != nil {
			s.hook(syscall.SIGKILL)
		}
		_ = signalGroup(s.cmd, syscall.SIGKILL)
	}
}

// EndTree ends a tracked session and returns nil only after verifying that its process tree is empty.
func (s *Session) EndTree(ctx context.Context, grace time.Duration) error {
	if s.tree == nil {
		return errors.New("process tree tracking was not enabled")
	}
	_ = s.stdin.Close()
	if err := s.tree.endSession(ctx, max(grace, 0)); err != nil {
		return err
	}
	s.cancel()
	if s.record != nil {
		s.forget.Do(func() { _ = s.record.forget(s.cmd.Process.Pid) })
	}
	return nil
}

func (s *Session) watchTree(ctx context.Context) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
		case <-s.done:
		case <-ticker.C:
			_, _ = s.tree.observeSession(ctx)
			continue
		}
		// Tree cleanup must finish even when cancellation is what woke the watcher.
		_ = s.EndTree(context.WithoutCancel(ctx), s.grace)
		return
	}
}
