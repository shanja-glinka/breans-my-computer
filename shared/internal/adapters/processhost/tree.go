package processhost

import (
	"context"
	"errors"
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
}

func snapshot(ctx context.Context) ([]processSample, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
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
	processes, err := snapshot(context.Background())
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
	deadline := time.Now().Add(grace + time.Second)
	var hooked time.Time
	for {
		processes, err := snapshot(context.Background())
		if err != nil {
			return errors.New("cannot verify SDK process cleanup")
		}
		alive := t.observe(processes)
		if len(alive) == 0 {
			return nil
		}
		for _, p := range alive {
			_ = syscall.Kill(p.pid, syscall.SIGKILL)
		}
		if t.hook != nil && time.Since(hooked) > 250*time.Millisecond {
			t.hook(syscall.SIGKILL)
			hooked = time.Now()
		}
		if time.Now().After(deadline) {
			return errors.New("SDK descendants did not exit after KILL")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
