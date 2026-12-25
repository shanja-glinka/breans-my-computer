//go:build unix

package roletoolexec

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
)

// gone waits for the process pid to end and reports whether it did.
func gone(pid int) bool {
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

// TestARunStopsWhatItStartedAndNothingElse is T17 and the identity half of T20 (IMPL-072 A6.6): a check leaves a process behind
// on success, on failure, at its time limit and when it is cancelled; each time the process is stopped with the group of the
// check, and a process of someone else that runs alongside, in a group of its own, is never touched.
func TestARunStopsWhatItStartedAndNothingElse(t *testing.T) {
	foreign := exec.Command("/bin/sleep", "30")
	foreign.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := foreign.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = foreign.Process.Kill(); _ = foreign.Wait() })

	cases := []struct {
		name    string
		tail    string
		timeout time.Duration
		cancel  bool
		exit    int
		timed   bool
	}{
		{name: "success", tail: "exit 0", exit: 0},
		{name: "failure", tail: "exit 3", exit: 3},
		{name: "timeout", tail: "sleep 30", timeout: 300 * time.Millisecond, exit: -1, timed: true},
		{name: "cancel", tail: "sleep 30", cancel: true, exit: -1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if c.cancel {
				time.AfterFunc(300*time.Millisecond, cancel)
			}
			script := "sleep 30 >/dev/null 2>&1 & echo $! > child; " + c.tail
			res, err := Run(ctx, dir, []string{"/bin/sh", "-c", script}, c.timeout)
			if err != nil || res.ExitCode != c.exit || res.TimedOut != c.timed || res.StopFailed {
				t.Fatalf("result = %+v, %v", res, err)
			}
			raw, err := os.ReadFile(filepath.Join(dir, "child"))
			if err != nil {
				t.Fatal(err)
			}
			child, err := strconv.Atoi(strings.TrimSpace(string(raw)))
			if err != nil {
				t.Fatal(err)
			}
			if !gone(child) {
				_ = syscall.Kill(child, syscall.SIGKILL)
				t.Fatalf("the process %d the check started outlived it", child)
			}
			if c.name == "success" || c.name == "failure" {
				if !res.Leftover {
					t.Fatalf("a process the program left was not reported: %+v", res)
				}
			}
			if err := syscall.Kill(foreign.Process.Pid, 0); err != nil {
				t.Fatalf("a process outside the group of the check was stopped: %v", err)
			}
		})
	}
}

// TestStopGroupNeverSignalsTheGroupsOfTheSystem keeps the guard of stopGroup: group 0 is the group of the caller and 1 is the
// group of init; neither is a group a run created.
func TestStopGroupNeverSignalsTheGroupsOfTheSystem(t *testing.T) {
	for _, pgid := range []int{-1, 0, 1} {
		if left, err := stopGroup(pgid, time.Millisecond); left || err != nil {
			t.Fatalf("stopGroup(%d) = %v, %v", pgid, left, err)
		}
	}
}

// TestTheGroupIsStoppedWhileItsNumberIsHeld is the identity half of T20 (IMPL-072 A6.6): what the program left is stopped while the
// ended program is not collected yet, so the id of its group still names it and cannot be another process's group; only then is the
// program collected.
func TestTheGroupIsStoppedWhileItsNumberIsHeld(t *testing.T) {
	dir := t.TempDir()
	var held, childGone bool
	beforeCollect = func(pid int) {
		held = syscall.Kill(pid, 0) == nil
		raw, err := os.ReadFile(filepath.Join(dir, "child"))
		if err != nil {
			return
		}
		child, err := strconv.Atoi(strings.TrimSpace(string(raw)))
		childGone = err == nil && gone(child)
	}
	t.Cleanup(func() { beforeCollect = func(int) {} })
	res, err := Run(context.Background(), dir, []string{"/bin/sh", "-c", "sleep 30 >/dev/null 2>&1 & echo $! > child; exit 0"}, 0)
	if err != nil || res.ExitCode != 0 || res.StopUnproven || !res.Leftover {
		t.Fatalf("result = %+v, %v", res, err)
	}
	if !held || !childGone {
		t.Fatalf("when the group was stopped the program was held: %v, its child was gone: %v", held, childGone)
	}
}

// TestALateCancellationSignalsNothing is the PGID half of T20 (IMPL-072 A6.6): a cancellation that comes after the program was
// collected sends no signal at all, because only the code that holds the program uncollected signals its group; and a cancellation
// while it runs signals the group before it is collected.
func TestALateCancellationSignalsNothing(t *testing.T) {
	var (
		collected atomic.Bool
		late      atomic.Int32
		early     atomic.Int32
	)
	prevSignal, prevAfter := signalGroup, afterCollect
	t.Cleanup(func() { signalGroup, afterCollect = prevSignal, prevAfter })
	signalGroup = func(pgid int, sig syscall.Signal) error {
		if collected.Load() {
			late.Add(1)
		} else {
			early.Add(1)
		}
		return prevSignal(pgid, sig)
	}
	ctx, cancel := context.WithCancel(context.Background())
	afterCollect = func(int) {
		collected.Store(true)
		cancel()
		time.Sleep(100 * time.Millisecond) // time for anything that waits on ctx to act
	}
	if _, err := Run(ctx, t.TempDir(), []string{"/bin/sh", "-c", "exit 0"}, time.Minute); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if late.Load() != 0 {
		t.Fatalf("%d signals were sent after the program was collected", late.Load())
	}

	collected.Store(false)
	afterCollect = func(int) { collected.Store(true) }
	ctx, cancel = context.WithCancel(context.Background())
	go func() { time.Sleep(200 * time.Millisecond); cancel() }()
	res, err := Run(ctx, t.TempDir(), []string{"/bin/sh", "-c", "sleep 30"}, time.Minute)
	if err != nil || res.ExitCode != -1 {
		t.Fatalf("a cancelled run: %+v, %v", res, err)
	}
	if early.Load() == 0 || late.Load() != 0 {
		t.Fatalf("a cancellation while it ran: %d signals before the collection, %d after", early.Load(), late.Load())
	}
}

// TestACancelledRunNeverStarts (IMPL-072 A6.6): a run whose context already ended does not start the program, so it has no effect.
func TestACancelledRunNeverStarts(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	dir := t.TempDir()
	if _, err := Run(ctx, dir, []string{"/usr/bin/touch", "made"}, time.Minute); !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled run = %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "made")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a cancelled run started the program: %v", err)
	}
}

// TestARunTellsItsGroupAndTheGroupIsProvenAbsentAfterwards (IMPL-072 A6.6): the caller learns the process group of the program as it
// starts, and once the run ended and its group was emptied, kill(-pgid, 0) proves the group absent; a group that stands, the group
// of this very test, and the numbers that name no group prove nothing.
func TestARunTellsItsGroupAndTheGroupIsProvenAbsentAfterwards(t *testing.T) {
	var told []int
	ctx := ports.WithToolGroupStarted(t.Context(), func(pgid int) error { told = append(told, pgid); return nil })
	res, err := Run(ctx, t.TempDir(), []string{"/bin/sh", "-c", "exit 0"}, 10*time.Second)
	if err != nil || res.ExitCode != 0 || len(told) != 1 || told[0] <= 1 {
		t.Fatalf("run %+v, error %v, groups told %v", res, err, told)
	}
	if !GroupAbsent(told[0]) {
		t.Fatalf("the group %d of an ended run is not absent", told[0])
	}
	if GroupAbsent(syscall.Getpgrp()) || GroupAbsent(0) || GroupAbsent(1) || GroupAbsent(-5) {
		t.Fatal("a group that stands or no group at all was proven absent")
	}
}

// TestAGroupTheCallerCannotKeepIsStoppedAtOnce (IMPL-072 A6.6): when the function told the group answers with an error, the program
// and its group are killed before the leader is collected and Run returns the error, so nothing runs on that nobody can find.
func TestAGroupTheCallerCannotKeepIsStoppedAtOnce(t *testing.T) {
	var pgid int
	ctx := ports.WithToolGroupStarted(t.Context(), func(g int) error { pgid = g; return errors.New("the store is full") })
	started := time.Now()
	_, err := Run(ctx, t.TempDir(), []string{"/bin/sleep", "30"}, time.Minute)
	if err == nil || !strings.Contains(err.Error(), "the store is full") || pgid <= 1 {
		t.Fatalf("error %v, group %d", err, pgid)
	}
	if time.Since(started) > 10*time.Second || !GroupAbsent(pgid) {
		t.Fatalf("the program was not stopped at once: %v, group %d absent=%v", time.Since(started), pgid, GroupAbsent(pgid))
	}
}
