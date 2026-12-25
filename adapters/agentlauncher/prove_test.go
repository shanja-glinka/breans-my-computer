package agentlauncher

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

const proveTurn = "0123456789abcdef0123456789abcdef"

// fakeSudo is a stand-in for `sudo -n <launcher> …`: it appends the verb and the signal to
// calls and answers `complete` with the exit status and message of the case.
func fakeSudo(t *testing.T, completeExit int, message string) (sudo, calls string) {
	t.Helper()
	dir := t.TempDir()
	calls = filepath.Join(dir, "calls")
	script := "#!/bin/sh\n" +
		"# $1=-n $2=launcher $3=verb\n" +
		"case \"$3\" in\n" +
		"signal) echo \"signal $5 $6\" >> '" + calls + "'; exit 0;;\n" +
		"complete) echo \"complete $5\" >> '" + calls + "'; echo '" + message + "' >&2; exit " + strconv.Itoa(completeExit) + ";;\n" +
		"esac\n"
	sudo = filepath.Join(dir, "sudo")
	if err := os.WriteFile(sudo, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return sudo, calls
}

// IMPL-059 B7: the host's own proof kills the unit first and then asks for the completion
// proof; a consumed or absent record proves it, a refusal does not, and a full mark store is
// named so that the startup diagnostics can say why every proof fails.
func TestProveKillsTheUnitThenAsksForTheCompletionProof(t *testing.T) {
	// Not parallel: a script just written must not be executed while another goroutine forks.
	for _, tc := range []struct {
		name     string
		exit     int
		message  string
		proven   bool
		storeful bool
	}{
		{name: "stopped and consumed", exit: 0, proven: true},
		{name: "no record, absence marked", exit: 127, message: "launch: no completion record", proven: true},
		{name: "completion remains unknown", exit: 126, message: "launch: completion remains unknown"},
		{name: "mark store full", exit: 126, message: "launch: tombstone store is full", storeful: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sudo, calls := fakeSudo(t, tc.exit, tc.message)
			l := New(Config{Sudo: sudo, Launcher: "/usr/local/lib/threads-agent/launch", Sessions: t.TempDir()})
			err := l.Prove(proveTurn)
			if (err == nil) != tc.proven {
				t.Fatalf("Prove = %v, proven want %v", err, tc.proven)
			}
			if !tc.proven {
				var recovery *ports.RecoveryError
				if !errors.As(err, &recovery) || recovery.Turn != proveTurn {
					t.Fatalf("an unproven stop must name its turn: %v", err)
				}
				if errors.Is(err, ports.ErrProofStoreFull) != tc.storeful {
					t.Fatalf("store-full = %v, want %v (%v)", errors.Is(err, ports.ErrProofStoreFull), tc.storeful, err)
				}
			}
			raw, rerr := os.ReadFile(calls)
			if rerr != nil {
				t.Fatal(rerr)
			}
			if got, want := strings.TrimSpace(string(raw)), "signal "+proveTurn+" KILL\ncomplete "+proveTurn; got != want {
				t.Fatalf("calls %q, want %q", got, want)
			}
		})
	}
}

// IMPL-059 B7 item 7 across a host worker restart: a NEW client instance has no memory of the
// overflow, so the root launcher is the authority. It answers "store full" for a turn that
// has a completed record or an absence mark as well (the flag on /run), and the proof is refused
// with the full store named, never as a stopped unit or an absent turn.
func TestProveOfANewClientRefusesWhenTheRootLauncherStillReportsAFullStore(t *testing.T) {
	// Not parallel: a script just written must not be executed while another goroutine forks.
	sudo, calls := fakeSudo(t, 126, "launch: tombstone store is full")
	for range 2 { // two clients over the same unchanged root-launcher state
		l := New(Config{Sudo: sudo, Launcher: "/usr/local/lib/threads-agent/launch", Sessions: t.TempDir()})
		err := l.Prove(proveTurn)
		var recovery *ports.RecoveryError
		if !errors.Is(err, ports.ErrProofStoreFull) || !errors.As(err, &recovery) || recovery.Turn != proveTurn {
			t.Fatalf("a new client's proof = %v, want a refusal naming the turn and the full store", err)
		}
	}
	raw, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(raw), "complete "+proveTurn); got != 2 {
		t.Fatalf("each new client must ask the root launcher: %q", raw)
	}
}

// IMPL-059 B7 item 7: once the launcher has reported its mark store full, no later proof of
// this process succeeds, not even for a turn the launcher would now answer as absent (127) or as
// completed (0): the answer is refused as store-full without asking the launcher again.
func TestProveRefusesEveryTurnAfterTheMarkStoreWasReportedFull(t *testing.T) {
	// Not parallel: a script just written must not be executed while another goroutine forks.
	full, _ := fakeSudo(t, 126, "launch: tombstone store is full")
	l := New(Config{Sudo: full, Launcher: "/usr/local/lib/threads-agent/launch", Sessions: t.TempDir()})
	if err := l.Prove(proveTurn); !errors.Is(err, ports.ErrProofStoreFull) {
		t.Fatalf("first proof = %v, want store full", err)
	}
	const other = "fedcba9876543210fedcba9876543210"
	for _, exit := range []int{127, 0} {
		var calls string
		l.sudo, calls = fakeSudo(t, exit, "")
		err := l.Prove(other)
		var recovery *ports.RecoveryError
		if err == nil || !errors.Is(err, ports.ErrProofStoreFull) || !errors.As(err, &recovery) || recovery.Turn != other {
			t.Fatalf("exit %d: proof = %v, want a refusal that names the turn and the full store", exit, err)
		}
		raw, rerr := os.ReadFile(calls)
		if rerr != nil {
			t.Fatal(rerr)
		}
		if got := strings.TrimSpace(string(raw)); got != "signal "+other+" KILL" {
			t.Fatalf("exit %d: calls %q, want the kill alone", exit, got)
		}
	}
}
