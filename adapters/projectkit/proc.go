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
	// job is set by the guard: env is then the whole environment, and the command proves that it started behind the guard.
	job *jobRun
	// files are handed to a guarded command from portsFile on.
	files []*os.File
}

const (
	termGrace   = 3 * time.Second
	familyEvery = 100 * time.Millisecond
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

	// Of a guarded command: its job, everyone it started, and the pipe that tells it began.
	job    *jobRun
	family *family
	began  *os.File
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
	var began, told *os.File
	if c.job != nil {
		var err error
		if began, told, err = os.Pipe(); err != nil {
			return nil, errors.New("программа не запустилась")
		}
		defer func() { _ = told.Close() }()
		cmd.Env, cmd.ExtraFiles = c.env, append([]*os.File{told}, c.files...)
	}
	cmd.Stdout, cmd.Stderr = log, log // a file, so no reader outlives the program
	guard, held, err := startGuard()
	if err != nil {
		_ = began.Close()
		return nil, errors.New("программа не запустилась")
	}
	p := &process{cmd: cmd, guard: guard, held: held, ended: make(chan struct{}), job: c.job, began: began}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: guard.Process.Pid}
	if err := cmd.Start(); err != nil {
		p.release()
		return nil, errors.New("программа не запустилась")
	}
	go func() {
		_ = k.AwaitExit(cmd.Process.Pid)
		close(p.ended)
	}()
	if p.job != nil {
		p.family = newFamily(p.job.mark, cmd.Process.Pid)
		go p.watch()
	}
	return p, nil
}

// watch learns the processes of the command while their parents live.
func (p *process) watch() {
	tick := time.NewTicker(familyEvery)
	defer tick.Stop()
	for {
		select {
		case <-p.ended:
			return
		case <-tick.C:
			_, _ = p.family.look()
		}
	}
}

// guarded reports whether a command that has ended was started behind the guard.
func (p *process) guarded() bool {
	if p.job == nil {
		return true
	}
	word := make([]byte, 1)
	_ = p.began.SetReadDeadline(time.Now().Add(time.Second))
	n, _ := p.began.Read(word)
	return n == 1
}

// stop ends the group and collects the program; it returns the exit code, -1 for a program that was stopped. The group is
// signalled only before its guard is collected, while its number is its own. What left the group is ended after it.
func (p *process) stop() int {
	if p.family != nil {
		_, _ = p.family.look()
	}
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
	if p.family != nil && !p.family.end(sweepLimit) {
		p.job.left.Store(true)
	}
	return p.cmd.ProcessState.ExitCode()
}

// release kills what is left of the group and collects its guard.
func (p *process) release() {
	p.signal(syscall.SIGKILL)
	_ = p.guard.Wait()
	_ = p.held.Close()
	_ = p.began.Close()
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
			if guarded := p.guarded(); !guarded {
				p.stop()
				return -1, errUnguarded
			}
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

// git runs git in the copy, outside the guard: only the one git of this computer that starts nothing the repository names does it.
func (k *Kit) git(ctx context.Context, dir string, args ...string) (string, error) {
	program, ok := k.program("git")
	if !ok || k.Git == nil {
		return "", errors.New("git не найден")
	}
	return k.Git(ctx, program, dir, args...)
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
