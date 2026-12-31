package processhost

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// processTree remembers observed descendants across reparenting. A PID's start
// time must match before it is signalled, preventing stale PID reuse from killing
// unrelated processes. It complements process-group termination for SDK children
// that create a separate group; it is not a sandbox against deliberate daemonization.
type processTree struct {
	mu    sync.Mutex
	group int
	known map[int]string
	// hook, when set, also receives each signal (Config.Signal).
	hook func(syscall.Signal)

	sessionMarker string
	sessionStart  [2]int64
	sessionKnown  map[int]sessionIdentity
	sessionEnd    chan struct{}
	sessionEmpty  bool
}

type sessionProcess struct {
	pid, parent int
	owned       bool
	identity    sessionIdentity
}

type sessionIdentity struct {
	start [2]int64
	inode uint64 //nolint:unused // Linux fills the procfs inode for identity comparisons. Darwin uses the start time alone.
}

func (s sessionIdentity) before(start [2]int64) bool {
	return s.start[0] < start[0] || s.start[0] == start[0] && s.start[1] < start[1]
}

func newSessionTree(pid int, marker string) *processTree {
	t := &processTree{
		sessionMarker: groupEnv + "=" + marker,
		sessionKnown:  make(map[int]sessionIdentity),
		sessionEnd:    make(chan struct{}, 1),
	}
	// The leader cannot be reaped before Start calls Wait.
	if p, _ := sessionProcessByPID(pid); p.pid == pid {
		t.sessionKnown[pid] = p.identity
		t.sessionStart = p.identity.start
	}
	return t
}

// observeSession records live descendants and marked processes, including earlier descendants that changed groups or parents.
func (t *processTree) observeSession(ctx context.Context) ([]sessionProcess, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.sessionEmpty {
		return nil, nil
	}
	processes, err := sessionProcesses(ctx)
	if err != nil {
		return nil, err
	}
	members := make(map[int]sessionIdentity)
	for _, p := range processes {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		known, seen := t.sessionKnown[p.pid]
		if seen && known == p.identity || p.owned && !p.identity.before(t.sessionStart) && t.markedSessionProcess(p) {
			members[p.pid] = p.identity
		}
	}
	for changed := true; changed; {
		changed = false
		for _, p := range processes {
			parent, found := members[p.parent]
			if _, member := members[p.pid]; member || !found || p.identity.before(parent.start) {
				continue
			}
			members[p.pid] = p.identity
			changed = true
		}
	}
	t.sessionKnown = members
	return slices.DeleteFunc(processes, func(p sessionProcess) bool { return members[p.pid] != p.identity }), nil
}

func (t *processTree) markedSessionProcess(p sessionProcess) bool {
	env, err := readProcessEnv(p.pid)
	if err != nil || !slices.Contains(env, t.sessionMarker) {
		return false
	}
	current, err := sessionProcessByPID(p.pid)
	return err == nil && current.owned && current.identity == p.identity
}

func (t *processTree) endSession(ctx context.Context, grace time.Duration) error {
	select {
	case t.sessionEnd <- struct{}{}:
		defer func() { <-t.sessionEnd }()
	case <-ctx.Done():
		return ctx.Err()
	}
	t.mu.Lock()
	proved := t.sessionEmpty
	t.mu.Unlock()
	if proved {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, grace+stallLimit)
	defer cancel()
	killAt := time.Now().Add(grace)
	signal := syscall.SIGTERM
	signalled := make(map[int]sessionIdentity)
	empty := false
	var signalErr error
	for {
		alive, err := t.observeSession(ctx)
		if err != nil {
			return fmt.Errorf("verify session process cleanup: %w", errors.Join(err, signalErr))
		}
		if empty && len(alive) == 0 {
			t.mu.Lock()
			t.sessionEmpty = len(t.sessionKnown) == 0
			proved := t.sessionEmpty
			t.mu.Unlock()
			if proved {
				return nil
			}
		}
		empty = len(alive) == 0
		if signal == syscall.SIGTERM && !time.Now().Before(killAt) {
			signal = syscall.SIGKILL
			clear(signalled)
		}
		for _, p := range alive {
			if err := ctx.Err(); err != nil {
				return err
			}
			if !p.owned || signalled[p.pid] == p.identity {
				continue
			}
			if err := signalSessionProcess(p, signal); err != nil {
				signalErr = err
			} else {
				signalled[p.pid] = p.identity
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("cannot verify an empty session tree: %w", errors.Join(ctx.Err(), signalErr))
		case <-time.After(20 * time.Millisecond):
		}
	}
}

const (
	// stallLimit is how long a question about processes may take when its answer decides over a finished result: a small virtual server can
	// stand still for ten seconds and more, and an answer that comes late is as good as one that comes at once.
	stallLimit = 20 * time.Second
	// glance is the limit of a question that must hold nothing back: a signal to a running turn, the next measure of its memory.
	glance = 3 * time.Second
)

// snapshot lists the processes of the machine.
func snapshot(ctx context.Context) ([]processSample, error) { return snapshotWithin(ctx, stallLimit) }

func snapshotWithin(ctx context.Context, limit time.Duration) ([]processSample, error) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/ps", "-axo", "pid=,ppid=,pgid=,rss=,stat=,lstart=,comm=")
	output := &boundedOutput{limit: 8 << 20, cancel: cancel}
	cmd.Stdout = output
	if err := cmd.Run(); err != nil {
		return nil, err
	}
	if output.exceeded() {
		return nil, errors.New("process accounting exceeded output limit")
	}
	processes := parseProcesses(output.bytes())
	return slices.DeleteFunc(processes, func(p processSample) bool {
		return p.pid == cmd.Process.Pid || (p.parent == os.Getpid() && filepath.Base(p.command) == "ps")
	}), nil
}

func parseProcesses(raw []byte) []processSample {
	var processes []processSample
	for line := range strings.SplitSeq(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 || strings.HasPrefix(fields[4], "Z") {
			continue
		}
		pid, e1 := strconv.Atoi(fields[0])
		parent, e2 := strconv.Atoi(fields[1])
		group, e3 := strconv.Atoi(fields[2])
		rss, e4 := strconv.ParseInt(fields[3], 10, 64)
		if e1 != nil || e2 != nil || e3 != nil || e4 != nil {
			continue
		}
		start, command := strings.Join(fields[5:], " "), ""
		if len(fields) >= 11 {
			start, command = strings.Join(fields[5:10], " "), strings.Join(fields[10:], " ")
		}
		processes = append(processes, processSample{pid: pid, parent: parent, group: group, rss: rss, start: start, command: command})
	}
	return processes
}

func (t *processTree) observe(processes []processSample) []processSample {
	t.mu.Lock()
	defer t.mu.Unlock()
	members := map[int]bool{t.group: true}
	for _, p := range processes {
		if p.group == t.group || (p.start != "" && t.known[p.pid] == p.start) {
			members[p.pid] = true
		}
	}
	for changed := true; changed; {
		changed = false
		for _, p := range processes {
			if !members[p.pid] && members[p.parent] {
				members[p.pid] = true
				changed = true
			}
		}
	}
	if t.known == nil {
		t.known = make(map[int]string)
	}
	var result []processSample
	for _, p := range processes {
		if members[p.pid] {
			t.known[p.pid] = p.start
			result = append(result, p)
		}
	}
	return result
}

func (t *processTree) signal(signal syscall.Signal) {
	if t.hook != nil {
		t.hook(signal)
	}
	processes, err := snapshotWithin(context.Background(), glance)
	if err != nil {
		return
	}
	for _, p := range t.observe(processes) {
		if p.group != t.group {
			_ = syscall.Kill(p.pid, signal)
		}
	}
}

func (t *processTree) finish(grace time.Duration) error {
	var deadline, hooked time.Time
	for {
		processes, err := snapshot(context.Background())
		if err != nil {
			return errors.New("cannot verify SDK process cleanup")
		}
		alive := t.observe(processes)
		if len(alive) == 0 {
			return nil
		}
		// The time counts from the first signal: a list that came late says nothing about how the processes end.
		if deadline.IsZero() {
			deadline = time.Now().Add(grace + time.Second)
		} else if time.Now().After(deadline) {
			return errors.New("SDK descendants did not exit after KILL")
		}
		for _, p := range alive {
			_ = syscall.Kill(p.pid, syscall.SIGKILL)
		}
		if t.hook != nil && time.Since(hooked) > 250*time.Millisecond {
			t.hook(syscall.SIGKILL)
			hooked = time.Now()
		}
		time.Sleep(10 * time.Millisecond)
	}
}
