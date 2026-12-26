package processhost

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

// Config bounds one process tree. Command is trusted deployment configuration,
// never an agent prompt. Stdout and stderr have independent byte limits.
type Config struct {
	// Started runs after a successful spawn and before any stdout observer.
	Started func()
	// StdoutLine observes complete lines as they arrive. Returning false ends observation.
	StdoutLine func([]byte) bool
	Command    []string
	Grace      time.Duration
	MaxOutput  int
	// MaxLine bounds one line of an interactive session's output; zero keeps the default of 256 KiB. A longer line ends the
	// session, and its Wait reports it.
	MaxLine  int
	MaxRSSKB int
	// Env, when non-nil, is the complete environment of the command; nil
	// inherits the caller's environment. The host worker passes an explicit
	// list so service keys never reach a provider CLI.
	Env []string
	// Dir is the working directory; empty keeps the caller's.
	Dir string
	// Signal forwards TERM and KILL for Run and untracked sessions. The hook
	// can deliver the signal for a payload running under the isolated CLI user.
	Signal func(syscall.Signal)
	// Registry, when set, records the process group of the run until its cleanup is verified, so that the next start of
	// the host worker ends a group that a crash left running (see [Registry]). Nil records nothing.
	Registry *Registry
	// LauncherTurn binds a personal model process to its journal turn across a restart.
	LauncherTurn string
	// TrackTree lets an interactive session verify cleanup of its descendants outside its original process group.
	TrackTree bool
	// ImageAllowance and ImageBytes charge the image echoes of stdout apart from MaxOutput (stderr is never charged so): ImageBytes
	// reports, for one complete line of stdout, how many of its bytes are image data (0 for any other line, which then counts against
	// MaxOutput), and the sum of those bytes is bounded by ImageAllowance. A nil ImageBytes or a zero allowance keeps one limit for all
	// of stdout. The classifier is the caller's: the process host knows no stream format.
	ImageAllowance int
	ImageBytes     func(line []byte) int
}

// ExitError reports a started process's unsuccessful exit without its
// command, environment, stdout or stderr in Error and Safe. Unwrap preserves
// the underlying exit classification; it does not imply that provider work
// was never sent. Run still returns the process's stdout beside it, so a
// CLI's own failure report can be read; StderrTail is for operator logs only.
type ExitError struct {
	// Code is the operating system exit status, or -1 for a signal exit.
	Code  int
	cause *exec.ExitError
	tail  string
}

// ExitStatus returns the operating system exit status.
func (e *ExitError) ExitStatus() int { return e.Code }

// StderrTail is the end of the process's stderr, for operator logs only
// (never receipts): a launcher refusal or a CLI's own error line.
func (e *ExitError) StderrTail() string { return e.tail }

// Error describes the exit using only its numeric status.
func (e *ExitError) Error() string { return fmt.Sprintf("process exited with code %d", e.Code) }

// Safe returns the bounded diagnostic class allowed in execution receipts.
func (e *ExitError) Safe() string { return fmt.Sprintf("process_exit_%d", e.Code) }

// Unwrap preserves errors.As access to the original process exit status.
func (e *ExitError) Unwrap() error { return e.cause }

// StartError reports a process the operating system did not start: nothing of it ran.
type StartError struct{ cause error }

// Error describes the failed start.
func (e *StartError) Error() string { return "start process: " + e.cause.Error() }

// NotStarted lets the host worker tell a failed start without importing the adapter.
func (e *StartError) NotStarted() bool { return true }

// Unwrap preserves the cause of the operating system.
func (e *StartError) Unwrap() error { return e.cause }

// Run starts one process group and waits for its leader and pipes. Cancellation
// sends TERM, then KILL after Grace; descendants are killed even on normal exit.
// Excess output cancels the group and is never returned as a partial result.
// This adapter supports the project's Unix deployment targets (macOS and Linux).
func Run(ctx context.Context, cfg Config, input []byte) ([]byte, error) {
	if len(cfg.Command) == 0 || cfg.Grace <= 0 || cfg.MaxOutput <= 0 {
		return nil, errors.New("invalid process limits")
	}
	marker, markErr := markRun(&cfg)
	if markErr != nil {
		return nil, markErr
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, cfg.Command[0], cfg.Command[1:]...) //nolint:gosec // command comes only from trusted deployment configuration
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Stdin = bytes.NewReader(input)
	cmd.Env, cmd.Dir = cfg.Env, cfg.Dir
	stdout := &boundedOutput{limit: cfg.MaxOutput, cancel: cancel}
	if cfg.ImageBytes != nil && cfg.ImageAllowance > 0 {
		stdout.imageLimit, stdout.image = cfg.ImageAllowance, cfg.ImageBytes
	}
	stderr := &boundedOutput{limit: cfg.MaxOutput, cancel: cancel}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	tree := &processTree{hook: cfg.Signal}
	treeReady := make(chan struct{})
	if cfg.StdoutLine != nil {
		stdout.observe = func(line []byte) bool {
			<-treeReady
			return cfg.StdoutLine(line)
		}
	}
	cmd.Cancel = func() error {
		<-treeReady
		tree.signal(syscall.SIGTERM)
		return signalGroup(cmd, syscall.SIGTERM)
	}
	cmd.WaitDelay = cfg.Grace
	if err := cmd.Start(); err != nil {
		return nil, &StartError{cause: err}
	}
	tree.group = cmd.Process.Pid
	if cfg.Started != nil {
		cfg.Started()
	}
	close(treeReady)
	if cfg.Registry != nil {
		// A group that cannot be recorded is not run: it is ended now, so that no unrecorded group outlives a crash.
		if err := cfg.Registry.record(cmd.Process.Pid, marker, cfg.LauncherTurn); err != nil {
			_ = signalGroup(cmd, syscall.SIGKILL)
			_ = cmd.Wait()
			return nil, fmt.Errorf("record process group: %w", err)
		}
	}
	memoryCtx, stopMemory := context.WithCancel(ctx)
	memoryDone := make(chan error, 1)
	go func() { memoryDone <- watchMemory(memoryCtx, tree, cfg.MaxRSSKB, cancel) }()
	// Keep the group identity until Wait completes. Even a CLI that exits early
	// must not leave grandchildren holding files or a native session open.
	done := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		select {
		case <-ctx.Done():
			timer := time.NewTimer(cfg.Grace)
			defer timer.Stop()
			select {
			case <-timer.C:
				tree.signal(syscall.SIGKILL)
				_ = signalGroup(cmd, syscall.SIGKILL)
			case <-done:
			}
		case <-done:
		}
	}()
	err := cmd.Wait()
	tree.signal(syscall.SIGKILL)
	_ = signalGroup(cmd, syscall.SIGKILL)
	close(done)
	<-stopped
	stopMemory()
	memoryErr := <-memoryDone
	cleanupErr := tree.finish(cfg.Grace)
	if cleanupErr == nil && cfg.Registry != nil {
		// The group is verified empty, so its record goes. A record that survives an unverified cleanup names the group
		// for the next start; a failed delete changes nothing, because a stale record is never signalled.
		_ = cfg.Registry.forget(cmd.Process.Pid)
	}
	if cleanupErr != nil || memoryErr != nil {
		return nil, errors.Join(memoryErr, cleanupErr)
	}
	if stdout.exceeded() || stderr.exceeded() {
		return nil, errors.New("process exceeded output byte limit")
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	stdout.observeLines(true)
	if err != nil {
		if exit, ok := errors.AsType[*exec.ExitError](err); ok {
			return stdout.bytes(), &ExitError{Code: exit.ExitCode(), cause: exit, tail: tail(stderr.bytes(), 600)}
		}
		return nil, fmt.Errorf("process failed: %w", err)
	}
	return stdout.bytes(), nil
}

func signalGroup(cmd *exec.Cmd, signal syscall.Signal) error {
	if cmd.Process == nil {
		return nil
	}
	err := syscall.Kill(-cmd.Process.Pid, signal)
	if errors.Is(err, syscall.ESRCH) {
		return nil
	}
	return err
}

type boundedOutput struct {
	mu       sync.Mutex
	data     bytes.Buffer
	limit    int
	overflow bool
	cancel   context.CancelFunc
	// imageLimit and image, when set, split what is written by line: the image bytes of a line (image) count against imageLimit, the rest of
	// it against limit. charged is how much of data is accounted, text and images the two sums.
	imageLimit int
	image      func([]byte) int
	charged    int
	text       int
	images     int
	observe    func([]byte) bool
	observed   int
}

func (b *boundedOutput) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.overflow {
		return len(p), nil
	}
	if b.image == nil {
		if len(p) > b.limit-b.data.Len() {
			b.overflow = true
			b.cancel()
			return len(p), nil
		}
		n, err := b.data.Write(p)
		b.observeLines(false)
		return n, err
	}
	// Whatever is held is text and image together, each within its own bound.
	if len(p) > b.limit+b.imageLimit-b.data.Len() {
		b.overflow = true
		b.cancel()
		return len(p), nil
	}
	b.data.Write(p) // a bytes.Buffer does not fail
	b.account(false)
	b.observeLines(false)
	return len(p), nil
}

func (b *boundedOutput) observeLines(final bool) {
	for b.observe != nil && !b.overflow {
		rest := b.data.Bytes()[b.observed:]
		end := bytes.IndexByte(rest, '\n') + 1
		if end == 0 {
			if !final || len(rest) == 0 {
				return
			}
			end = len(rest)
		}
		b.observed += end
		if !b.observe(rest[:end]) {
			b.observe = nil
		}
	}
}

// account charges the complete lines written since the last call, and the unfinished last line too when final is set. A line still being
// written is not classified yet; it can only be text up to what the image allowance does not cover.
func (b *boundedOutput) account(final bool) {
	for !b.overflow {
		rest := b.data.Bytes()[b.charged:]
		end := bytes.IndexByte(rest, '\n') + 1
		if end == 0 {
			if !final || len(rest) == 0 {
				if b.text+len(rest) > b.limit+b.imageLimit {
					b.overflow = true
					b.cancel()
				}
				return
			}
			end = len(rest)
		}
		line := rest[:end]
		image := min(max(b.image(line), 0), len(line))
		b.text += len(line) - image
		b.images += image
		b.charged += end
		if b.text > b.limit || b.images > b.imageLimit {
			b.overflow = true
			b.cancel()
		}
	}
}

func (b *boundedOutput) exceeded() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.image != nil {
		b.account(true)
	}
	return b.overflow
}

// tail is the last n bytes of out as text, cut at a line start when possible.
func tail(out []byte, n int) string {
	if len(out) > n {
		out = out[len(out)-n:]
		if i := bytes.IndexByte(out, '\n'); i >= 0 && i < len(out)-1 {
			out = out[i+1:]
		}
	}
	return string(bytes.TrimSpace(out))
}

func (b *boundedOutput) bytes() []byte { b.mu.Lock(); defer b.mu.Unlock(); return b.data.Bytes() }

var _ io.Writer = (*boundedOutput)(nil)

// NewCommand prepares a bounded non-inference operator command on Unix. The caller
// owns Start/Wait and cancels the supplied context before waiting after an interactive
// exchange. Cancellation kills the entire process group, including CLI wrappers;
// callers must not substitute untrusted executable names or arguments.
func NewCommand(ctx context.Context, executable string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, executable, args...) //nolint:gosec // caller supplies deployment-owned commands, never user input
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return signalGroup(cmd, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	return cmd
}
