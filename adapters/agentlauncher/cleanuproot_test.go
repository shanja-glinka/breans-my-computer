package agentlauncher

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// verbLauncher is a root launcher whose verbs log their argv and answer with status: a stand-in
// for the cleanup-root and complete verbs of the real one.
func verbLauncher(t *testing.T, status int) (l *Launcher, calls string) {
	t.Helper()
	dir := t.TempDir()
	calls = filepath.Join(dir, "calls")
	sudo, launcher := filepath.Join(dir, "sudo"), filepath.Join(dir, "launcher")
	if err := os.WriteFile(sudo, []byte("#!/bin/sh\nshift\nexec \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(launcher, []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" >> '"+calls+"'\nexit "+strconv.Itoa(status)+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return New(Config{Sudo: sudo, Launcher: launcher, Sessions: filepath.Join(dir, "sessions")}), calls
}

// IMPL-059 B2b finding 9: the root verb is called with exactly `cleanup-root --turn <32 hex>
// --path <path>`, for the attempt root and for the probe root of that turn; exit 0 is removed and
// 127 is absent, both success; 126 is the launcher's refusal while the turn is live.
func TestCleanupRootCallsTheRootVerbAndMapsItsStatuses(t *testing.T) {
	t.Parallel()
	turn := NewTurnID()
	for status, want := range map[int]error{0: nil, 127: nil, 126: ErrRootRefused} {
		l, calls := verbLauncher(t, status)
		for _, path := range []string{filepath.Join(l.sessions, "b1", "attempts", turn), l.ProbeRoot(turn)} {
			err := l.CleanupRoot(context.Background(), turn, path)
			if !errors.Is(err, want) || (want == nil) != (err == nil) {
				t.Errorf("exit %d, %s: error %v, want %v", status, path, err, want)
			}
			raw, _ := os.ReadFile(calls)
			lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
			if got, wantLine := lines[len(lines)-1], "cleanup-root --turn "+turn+" --path "+path; got != wantLine {
				t.Errorf("argv %q, want %q", got, wantLine)
			}
		}
	}
	if l, _ := verbLauncher(t, 2); l.CleanupRoot(context.Background(), turn, l.ProbeRoot(turn)) == nil {
		t.Error("another failure is an error")
	}
}

// Only the roots of that turn are asked for: no call is made for anything else.
func TestCleanupRootRefusesAPathThatIsNotARootOfThatTurn(t *testing.T) {
	t.Parallel()
	turn, other := NewTurnID(), NewTurnID()
	l, calls := verbLauncher(t, 0)
	for name, tc := range map[string]struct{ turn, path string }{
		"another turn's attempt root":  {turn, filepath.Join(l.sessions, "b1", "attempts", other)},
		"the CLI folder inside":        {turn, filepath.Join(l.sessions, "b1", "attempts", turn, "cli")},
		"the session root":             {turn, filepath.Join(l.sessions, "b1")},
		"a root deeper than a binding": {turn, filepath.Join(l.sessions, "b1", "x", "attempts", turn)},
		"the principal store":          {turn, filepath.Join(filepath.Dir(l.sessions), "principals", "h-codex")},
		"a dotdot path":                {turn, filepath.Join(l.sessions, "b1", "attempts", turn) + "/../../.."},
		"a short turn":                 {"abc", l.ProbeRoot("abc")},
		"a probe root of another":      {turn, l.ProbeRoot(other)},
		"a relative path":              {turn, "attempts/" + turn},
	} {
		if err := l.CleanupRoot(context.Background(), tc.turn, tc.path); err == nil {
			t.Errorf("%s must be refused", name)
		}
	}
	if _, err := os.Stat(calls); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the launcher was called for a path that is not a root of the turn: %v", err)
	}
}

// B2b-2 fix round 2, finding 3: the host asks for the staged leases with exactly
// `return-staged-leases` (no argument) and reads the count; a refusal, a launcher without the
// verb and an answer of another shape are errors, never a count.
func TestReturnStagedLeasesCallsTheRootVerbAndReadsTheCount(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		script string
		want   int
		fail   bool
	}{
		"two returned": {script: "echo 'returned 2'", want: 2},
		"none":         {script: "echo 'returned 0'", want: 0},
		"refused":      {script: "echo 'launch: caller scope refused' >&2; exit 126", fail: true},
		"no such verb": {script: "echo 'launch: unknown mode' >&2; exit 126", fail: true},
		"odd answer":   {script: "echo 'returned many'", fail: true},
		"no answer":    {script: "exit 0", fail: true},
	} {
		dir := t.TempDir()
		calls := filepath.Join(dir, "calls")
		sudo, launcher := filepath.Join(dir, "sudo"), filepath.Join(dir, "launcher")
		if err := os.WriteFile(sudo, []byte("#!/bin/sh\nshift\nexec \"$@\"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(launcher, []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" >> '"+calls+"'\n"+tc.script+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		l := New(Config{Sudo: sudo, Launcher: launcher, Sessions: filepath.Join(dir, "sessions")})
		got, err := l.ReturnStagedLeases(context.Background())
		if (err != nil) != tc.fail || got != tc.want {
			t.Errorf("%s: %d, %v", name, got, err)
		}
		if raw, _ := os.ReadFile(calls); string(raw) != "return-staged-leases\n" {
			t.Errorf("%s: argv %q", name, raw)
		}
	}
}

// CompleteRun reports "no record" only for the launcher's 127 answer, asks once, and never for
// an answer that consumed a record (0) or refused (126, another failure).
func TestCompleteRunReportsNoRecordOnlyForTheNoRecordAnswer(t *testing.T) {
	t.Parallel()
	for status, want := range map[int]bool{127: true, 0: false, 126: false, 1: false} {
		l, calls := verbLauncher(t, status)
		turn := NewTurnID()
		noRecord, err := l.CompleteRun(turn)
		if noRecord != want {
			t.Errorf("exit %d: noRecord = %v, want %v", status, noRecord, want)
		}
		if (err == nil) != (status == 0) {
			t.Errorf("exit %d: error %v", status, err)
		}
		raw, _ := os.ReadFile(calls)
		if got := strings.Count(string(raw), "complete --turn "+turn); got != 1 {
			t.Errorf("exit %d: the launcher was asked %d times (%q)", status, got, raw)
		}
	}
}
