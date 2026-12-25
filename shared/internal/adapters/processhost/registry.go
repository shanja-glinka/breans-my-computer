package processhost

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// groupEnv names the variable that marks a recorded run. Every process the run starts inherits it, so the processes of
// a group that carry the run's marker are that run's, and no other.
const groupEnv = "BREANS_GROUP"

// errProcessGone reports a process that exited while its environment was read.
var errProcessGone = errors.New("process is gone")

// Registry keeps one record per process group that a personal computer's model CLI runs in (IMPL-059 B15b). Each run has
// a group of its own, so ending the worker's group does not reach it; the record lets the next start of the worker end
// what a crashed worker left running. A record holds the group id, the start time of the group leader as ps prints it
// (lstart), the boot the run belongs to and the run's marker (groupEnv). The reaper ends a recorded group only when one of its
// live processes carries the run's marker in its environment, and only in the boot that wrote the record.
type Registry struct {
	dir string
	// env reads the environment a process started with. NewRegistry sets the platform reader; tests replace it.
	env func(pid int) ([]string, error)
}

// ReapResult says what Reap did with the records it read.
type ReapResult struct {
	// Ended lists the groups whose processes of an earlier worker were ended.
	Ended []int
	// Undecided lists the groups whose record was kept and nothing in them was signalled, because the ownership of a
	// process could not be read or the boot could not be named. The next start tries again.
	Undecided []int
}

// NewRegistry opens the directory of group records, creating it with mode 0700 when it is missing.
func NewRegistry(dir string) (*Registry, error) {
	if dir == "" {
		return nil, errors.New("process group registry needs a directory")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create process group registry: %w", err)
	}
	return &Registry{dir: dir, env: readProcessEnv}, nil
}

// newMarker returns a fresh 128-bit marker for one run, as hex.
func newMarker() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("make group marker: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

// markRun prepares cfg for a run: when cfg has a registry, the run gets a fresh marker in its environment, and the
// marker is returned for the record. Without a registry it changes nothing and returns "".
func markRun(cfg *Config) (string, error) {
	if cfg.Registry == nil {
		return "", nil
	}
	marker, err := newMarker()
	if err != nil {
		return "", err
	}
	env := cfg.Env
	if env == nil {
		env = os.Environ()
	}
	cfg.Env = append(slices.Clone(env), groupEnv+"="+marker)
	return marker, nil
}

// record stores group pgid, whose leader is the process with the same id, with the leader's start time, the current boot
// and the run's marker. A leader that has already exited records nothing: its group is ended by the caller's normal
// cleanup.
func (r *Registry) record(pgid int, marker string) error {
	start, found, err := leaderStart(pgid)
	if err != nil {
		return err
	}
	if !found {
		return nil
	}
	boot, err := bootID()
	if err != nil {
		return err
	}
	name := strconv.Itoa(pgid)
	tmp := filepath.Join(r.dir, "."+name+".tmp")
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600) //nolint:gosec // the registry directory is owned by this process
	if err != nil {
		return fmt.Errorf("write process group record: %w", err)
	}
	_, werr := fmt.Fprintf(f, "%d %s %s %s\n", pgid, start, boot, marker)
	serr := f.Sync()
	cerr := f.Close()
	if err := errors.Join(werr, serr, cerr); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("write process group record: %w", err)
	}
	if err := os.Rename(tmp, filepath.Join(r.dir, name)); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("publish process group record: %w", err)
	}
	return nil
}

// forget deletes the record of group pgid. A record that is already gone is not an error.
func (r *Registry) forget(pgid int) error {
	err := os.Remove(filepath.Join(r.dir, strconv.Itoa(pgid)))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// Reap runs before the worker serves anything. For each record, the group is ended (TERM, then KILL after grace for what
// did not stop) when one of its live members carries the run's marker: a reused id cannot hold such a process, so the
// whole group is the run's, including members whose environment cannot be read. A record is deleted when its group
// holds no live member, when its boot is another one, or when its leader started at another time (the id was reused).
// A record is kept, and reported in Undecided, when no member is marked but one cannot be read. An error means a group
// could not be ended; its record stays, and the next start tries again.
func (r *Registry) Reap(ctx context.Context, grace time.Duration) (ReapResult, error) {
	var res ReapResult
	entries, err := os.ReadDir(r.dir)
	if err != nil {
		return res, fmt.Errorf("read process group registry: %w", err)
	}
	boot, bootErr := bootID()
	var failures []error
	for _, entry := range entries {
		path := filepath.Join(r.dir, entry.Name())
		rec, ok := readRecord(path, entry.Name())
		if !ok || rec.pgid == os.Getpid() || rec.pgid == syscall.Getpgrp() {
			// Torn writes, temporary files and records that name this worker's own group are not ends to make.
			_ = os.Remove(path)
			continue
		}
		if bootErr != nil {
			res.Undecided = append(res.Undecided, rec.pgid)
			continue
		}
		if rec.boot != boot {
			// Another boot: its processes are gone, and their ids mean nothing in this boot.
			_ = os.Remove(path)
			continue
		}
		current, found, err := leaderStart(rec.pgid)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		if found && current != rec.start {
			// The id was reused, so the recorded group is gone; the new process is not ours to signal.
			_ = os.Remove(path)
			continue
		}
		marked, unknown, err := r.membership(ctx, rec)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		switch {
		case marked:
			// A member carries the run's 128-bit marker, so the whole group is the run's: a reused id cannot hold such a process.
			if err := endGroup(ctx, rec.pgid, grace); err != nil {
				failures = append(failures, fmt.Errorf("end group %d: %w", rec.pgid, err))
				continue
			}
			res.Ended = append(res.Ended, rec.pgid)
		case unknown:
			// No member is marked, but one cannot be read: nothing is signalled, and the next start tries again.
			res.Undecided = append(res.Undecided, rec.pgid)
			continue
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			failures = append(failures, err)
		}
	}
	return res, errors.Join(failures...)
}

// groupRecord is one parsed record: "<pgid> <lstart...> <boot> <marker>".
type groupRecord struct {
	pgid                int
	start, boot, marker string
}

// readRecord parses the record file name; ok is false for anything that is not a record of this format.
func readRecord(path, name string) (rec groupRecord, ok bool) {
	if strings.HasPrefix(name, ".") {
		return groupRecord{}, false
	}
	id, err := strconv.Atoi(name)
	if err != nil || id <= 1 {
		return groupRecord{}, false
	}
	raw, err := os.ReadFile(path) //nolint:gosec // a record of the registry directory
	if err != nil {
		return groupRecord{}, false
	}
	f := strings.Fields(string(raw))
	if len(f) < 4 || f[0] != name {
		return groupRecord{}, false
	}
	rec = groupRecord{pgid: id, start: strings.Join(f[1:len(f)-2], " "), boot: f[len(f)-2], marker: f[len(f)-1]}
	if rec.start == "" || rec.boot == "" || !validMarker(rec.marker) {
		return groupRecord{}, false
	}
	return rec, true
}

// validMarker reports whether m is a marker that newMarker could have made.
func validMarker(m string) bool {
	b, err := hex.DecodeString(m)
	return err == nil && len(b) == 16
}

// membership reads the live members of the record's group. marked reports that one of them carries the run's marker.
// unknown reports that one of them has an environment that cannot be read or is empty: the kernel hides the environment
// of Apple platform binaries on macOS.
func (r *Registry) membership(ctx context.Context, rec groupRecord) (marked, unknown bool, err error) {
	processes, err := snapshot(ctx)
	if err != nil {
		return false, false, err
	}
	want := groupEnv + "=" + rec.marker
	for _, p := range processes {
		if p.group != rec.pgid {
			continue
		}
		env, envErr := r.env(p.pid)
		switch {
		case errors.Is(envErr, errProcessGone):
		case envErr != nil || len(env) == 0:
			unknown = true
		case slices.Contains(env, want):
			marked = true
		}
	}
	return marked, unknown, nil
}

// endGroup sends TERM to group pgid, waits up to grace for its members to end, then sends KILL and waits briefly more.
func endGroup(ctx context.Context, pgid int, grace time.Duration) error {
	if err := killGroup(pgid, syscall.SIGTERM); err != nil {
		return err
	}
	if waitGroupGone(ctx, pgid, grace) {
		return nil
	}
	if err := killGroup(pgid, syscall.SIGKILL); err != nil {
		return err
	}
	if waitGroupGone(ctx, pgid, 2*time.Second) {
		return nil
	}
	return fmt.Errorf("group %d did not end after KILL", pgid)
}

// killGroup sends sig to every process of group pgid; a group that is already gone is not an error.
func killGroup(pgid int, sig syscall.Signal) error {
	if err := syscall.Kill(-pgid, sig); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("signal group %d: %w", pgid, err)
	}
	return nil
}

// waitGroupGone polls until no process that is not a zombie is left in group pgid, or wait has passed.
func waitGroupGone(ctx context.Context, pgid int, wait time.Duration) bool {
	deadline := time.Now().Add(wait)
	for {
		processes, err := snapshot(ctx)
		if err == nil && !slices.ContainsFunc(processes, func(p processSample) bool { return p.group == pgid }) {
			return true
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// leaderStart returns the start time of process pid as ps prints it, with found false when no such process exists. The
// time is read with the C locale, so that every read of a record compares the same text.
func leaderStart(pid int) (start string, found bool, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var out strings.Builder
	cmd := exec.CommandContext(ctx, "/bin/ps", "-o", "lstart=", "-p", strconv.Itoa(pid)) //nolint:gosec // fixed program, numeric argument
	cmd.Env = []string{"LC_ALL=C"}
	cmd.Stdout = &out
	if runErr := cmd.Run(); runErr != nil {
		// ps exits with status 1 and prints nothing when no process has that id.
		if exit, ok := errors.AsType[*exec.ExitError](runErr); ok && exit.ExitCode() == 1 && out.Len() == 0 {
			return "", false, nil
		}
		return "", false, fmt.Errorf("read start of process %d: %w", pid, runErr)
	}
	start = canonicalStart(out.String())
	return start, start != "", nil
}

// canonicalStart is a start time with its runs of spaces folded to one, as a record stores it: ps pads a one-digit
// day of the month with a space, so the raw text and the stored text would otherwise differ for the same process.
func canonicalStart(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
