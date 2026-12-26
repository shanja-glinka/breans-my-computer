package projectkit

import (
	"bytes"
	"os"
	"slices"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// darwinZombie is the state of a process that has ended and waits to be collected (SZOMB of sys/proc.h).
const darwinZombie = 5

// family is the processes of one command. The group of the command is not enough: a process may leave it. A member is known by the mark
// in its environment, which every child inherits, or by its parent, which it had when it was seen: the system hides the environment
// of its own programs, /bin/sh among them. What stays unseen is a program of the system that left the group and lost its parent
// between two looks; the guard still holds it.
type family struct {
	mark string

	mu      sync.Mutex
	members map[int]unix.Timeval // the start of a process beside its number, which the system gives again
	strange map[int]unix.Timeval // the processes whose environment was read and has no mark
}

func newFamily(mark string, root int) *family {
	f := &family{mark: mark, members: map[int]unix.Timeval{}, strange: map[int]unix.Timeval{}}
	if p, err := unix.SysctlKinfoProc("kern.proc.pid", root); err == nil {
		f.members[root] = p.Proc.P_starttime
	}
	return f
}

// look adds the members that are there now and returns the numbers of the living ones. ok is false when the system did not answer.
func (f *family) look() (living []int, ok bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	all, err := unix.SysctlKinfoProcSlice("kern.proc.uid", os.Getuid())
	if err != nil {
		return nil, false
	}
	alive := map[int]unix.Timeval{}
	for _, p := range all {
		if p.Proc.P_stat != darwinZombie {
			alive[int(p.Proc.P_pid)] = p.Proc.P_starttime
		}
	}
	for _, known := range []map[int]unix.Timeval{f.members, f.strange} {
		for pid, start := range known {
			if now, there := alive[pid]; !there || now != start {
				delete(known, pid)
			}
		}
	}
	for grown := true; grown; {
		grown = false
		for _, p := range all {
			pid, parent := int(p.Proc.P_pid), int(p.Eproc.Ppid)
			start, there := alive[pid]
			if _, member := f.members[pid]; !there || member || pid == os.Getpid() {
				continue
			}
			_, child := f.members[parent]
			if child || f.marked(pid, start) {
				f.members[pid], grown = start, true
			}
		}
	}
	for pid := range f.members {
		living = append(living, pid)
	}
	return living, true
}

// marked reads the environment of a process, once for each.
func (f *family) marked(pid int, start unix.Timeval) bool {
	if _, read := f.strange[pid]; read {
		return false
	}
	raw, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil {
		return false // it is ending, or not ours to read; the next look asks again
	}
	if slices.ContainsFunc(bytes.Split(raw, []byte{0}), func(word []byte) bool { return string(word) == markName+"="+f.mark }) {
		return true
	}
	// A process that has just been born still shows the words of its parent.
	if time.Since(time.Unix(start.Sec, int64(start.Usec)*1000)) > time.Second {
		f.strange[pid] = start
	}
	return false
}

// end kills the members until two looks in a row find none, and reports whether that came within limit.
func (f *family) end(limit time.Duration) bool {
	empty := 0
	for until := time.Now().Add(limit); ; time.Sleep(20 * time.Millisecond) {
		f.mu.Lock()
		clear(f.strange) // a process that has become another program since shows its mark now
		f.mu.Unlock()
		living, ok := f.look()
		empty++
		if !ok || len(living) > 0 {
			empty = 0
		}
		if empty == 2 {
			return true
		}
		for _, pid := range living {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
		if time.Now().After(until) {
			return false
		}
	}
}

// sweepProcesses ends the processes that carry the mark of a job whose own process is gone. A parent of such a process that is no part
// of this program is of the job too: it is a program of the system, whose mark is hidden.
func sweepProcesses(mark string) bool {
	f := newFamily(mark, 0)
	if _, ok := f.look(); !ok {
		return false
	}
	f.above()
	return f.end(sweepLimit)
}

// above adds the parents of the members up to the first process of the system or of this program.
func (f *family) above() {
	f.mu.Lock()
	defer f.mu.Unlock()
	ours := map[int]bool{}
	for pid := os.Getpid(); pid > 1 && !ours[pid]; {
		ours[pid] = true
		p, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
		if err != nil {
			break
		}
		pid = int(p.Eproc.Ppid)
	}
	for pid := range f.members {
		for {
			p, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
			if err != nil || p.Eproc.Ppid <= 1 || ours[int(p.Eproc.Ppid)] {
				break
			}
			pid = int(p.Eproc.Ppid)
			parent, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
			if err != nil || int(parent.Eproc.Ucred.Uid) != os.Getuid() {
				break
			}
			if _, member := f.members[pid]; member {
				break
			}
			f.members[pid] = parent.Proc.P_starttime
		}
	}
}
