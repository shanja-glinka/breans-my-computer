package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

// fileScopeAttempts keeps the count of the restarts the scope watch asked for one target set in a file of the state
// directory, so the count survives the restarts themselves (D-173 item 7): the file holds the target and the count, and is
// removed once the running set is the approved one. A file that cannot be read counts as no attempts; one that cannot be
// written is an error of Record, and the watch then does not restart at all, so the bound cannot be lost.
type fileScopeAttempts struct {
	path string
	mu   sync.Mutex
}

// scopeTargetKey is the text of a target set: its executors joined by commas, or "none" for an empty set.
func scopeTargetKey(target []string) string {
	if len(target) == 0 {
		return "none"
	}
	return strings.Join(target, ",")
}

// read returns the recorded target and count, or an empty target when there is no usable record.
func (f *fileScopeAttempts) read() (target string, count int) {
	raw, err := os.ReadFile(f.path)
	if err != nil {
		return "", 0
	}
	if _, err := fmt.Sscanf(strings.TrimSpace(string(raw)), "%s %d", &target, &count); err != nil || count < 0 {
		return "", 0
	}
	return target, count
}

// Count implements [hostworker.ScopeAttempts].
func (f *fileScopeAttempts) Count(target []string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	if recorded, count := f.read(); recorded == scopeTargetKey(target) {
		return count
	}
	return 0
}

// Record implements [hostworker.ScopeAttempts]. The record replaces the file atomically (a temporary file in the same
// directory, synced, then renamed), and any failure is returned: the watch restarts only after a record that was kept.
func (f *fileScopeAttempts) Record(target []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := scopeTargetKey(target)
	recorded, count := f.read()
	if recorded != key {
		count = 0
	}
	tmp, err := os.CreateTemp(filepath.Dir(f.path), ".scope-restart-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	_, werr := tmp.WriteString(key + " " + strconv.Itoa(count+1) + "\n")
	serr := tmp.Sync()
	cerr := tmp.Close()
	if err := errors.Join(werr, serr, cerr); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Rename(name, f.path); err != nil {
		_ = os.Remove(name)
		return err
	}
	return nil
}

// Clear implements [hostworker.ScopeAttempts].
func (f *fileScopeAttempts) Clear() {
	f.mu.Lock()
	defer f.mu.Unlock()
	_ = os.Remove(f.path)
}
