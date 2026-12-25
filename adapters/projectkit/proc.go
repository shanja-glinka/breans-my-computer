package projectkit

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// command is one program of a job: its words, its folder and what its environment has besides the common one.
type command struct {
	argv []string
	dir  string
	env  []string
	// shown is what the log says instead of the words, for a command with paths of the computer in it.
	shown string
}

const (
	termGrace   = 3 * time.Second
	maxLogBytes = 256 << 20
)

var errLogFull = errors.New("журнал больше 256 МиБ, запуск остановлен")

func logFull(log *os.File) bool { return size(log) > maxLogBytes }

// process is a started command: it is in a group of its own, so everything it started ends with it.
type process struct {
	cmd   *exec.Cmd
	guard *exec.Cmd     // the leader of the group
	held  *os.File      // its end tells the guard that this process is gone
	ended chan struct{} // the program has ended and is not collected yet
}

// startGuard starts the leader of the group of a command. It waits for the end of the pipe only this process holds and kills the group:
// a job that was killed runs no defer, and its server must not outlive it.
func startGuard() (*exec.Cmd, *os.File, error) {
	read, write, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = read.Close() }()
	guard := exec.Command("/bin/sh", "-c", "trap '' HUP INT TERM; read x; kill -KILL 0") //nolint:noctx // stop ends it
	guard.Dir, guard.Env, guard.Stdin = "/", []string{}, read
	guard.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := guard.Start(); err != nil {
		_ = write.Close()
		return nil, nil, err
	}
	return guard, write, nil
}

func (k *Kit) start(c command, log *os.File) (*process, error) {
	if c.shown == "" {
		c.shown = printable(c.argv)
	}
	_, _ = fmt.Fprintf(log, "\n$ %s\n", c.shown)
	cmd := exec.Command(c.argv[0], c.argv[1:]...) //nolint:gosec,noctx // a program of the closed list of this package with a script the project declares; stop honours the context
	cmd.Dir, cmd.Env = c.dir, append(append([]string{}, k.Env...), c.env...)
	cmd.Stdout, cmd.Stderr = log, log // a file, so no reader outlives the program
	guard, held, err := startGuard()
	if err != nil {
		return nil, errors.New("программа не запустилась")
	}
	p := &process{cmd: cmd, guard: guard, held: held, ended: make(chan struct{})}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: guard.Process.Pid}
	if err := cmd.Start(); err != nil {
		p.release()
		return nil, errors.New("программа не запустилась")
	}
	go func() {
		_ = k.AwaitExit(cmd.Process.Pid)
		close(p.ended)
	}()
	return p, nil
}

// stop ends the group and collects the program; it returns the exit code, -1 for a program that was stopped. The group is
// signalled only before its guard is collected, while its number is its own.
func (p *process) stop() int {
	select {
	case <-p.ended:
	default:
		p.signal(syscall.SIGTERM)
		select {
		case <-p.ended:
		case <-time.After(termGrace):
		}
	}
	p.signal(syscall.SIGKILL)
	_ = p.cmd.Wait()
	p.release()
	return p.cmd.ProcessState.ExitCode()
}

// release kills what is left of the group and collects its guard.
func (p *process) release() {
	p.signal(syscall.SIGKILL)
	_ = p.guard.Wait()
	_ = p.held.Close()
}

func (p *process) signal(sig syscall.Signal) { _ = syscall.Kill(-p.guard.Process.Pid, sig) }

// exec runs a command to its end, or to the end of ctx, and leaves nothing of it running.
func (k *Kit) exec(ctx context.Context, c command, log *os.File) (int, error) {
	if err := ctx.Err(); err != nil {
		return -1, err
	}
	p, err := k.start(c, log)
	if err != nil {
		return -1, err
	}
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-p.ended:
			return p.stop(), nil
		case <-ctx.Done():
			p.stop()
			return -1, nil
		case <-tick.C:
			if logFull(log) {
				p.stop()
				return -1, errLogFull
			}
		}
	}
}

// output runs a short program and returns what it printed.
func (k *Kit) output(ctx context.Context, dir string, argv ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec // git with arguments of this package
	cmd.Dir, cmd.Env, cmd.WaitDelay = dir, append(append([]string{}, k.Env...), "GIT_TERMINAL_PROMPT=0"), time.Second
	var out bytes.Buffer
	cmd.Stdout = &out
	err := cmd.Run()
	return out.String(), err
}

// git runs git in the copy: without the hooks and the monitor of the repository, and without a lock on its index.
func (k *Kit) git(ctx context.Context, dir string, args ...string) (string, error) {
	program, ok := k.program("git")
	if !ok {
		return "", errors.New("git не найден")
	}
	return k.output(ctx, dir, append([]string{
		program, "--no-optional-locks", "-c", "core.fsmonitor=false", "-c", "core.untrackedCache=false", "-c", "core.hooksPath=/dev/null",
	}, args...)...)
}

// since returns the end of the log written after the offset, at most limit bytes.
func since(log string, offset, limit int64) string {
	f, err := os.Open(log) //nolint:gosec // the log of the job
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	if st, err := f.Stat(); err == nil && st.Size()-offset > limit {
		offset = st.Size() - limit
	}
	raw, _ := io.ReadAll(io.NewSectionReader(f, offset, limit))
	return string(raw)
}

func size(log *os.File) int64 {
	if st, err := log.Stat(); err == nil {
		return st.Size()
	}
	return 0
}
