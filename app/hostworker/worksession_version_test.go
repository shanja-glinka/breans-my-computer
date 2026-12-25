package hostworker

import "testing"

// The first message of a new session can come before its journal names the CLI version. The session is read by the version of the CLI
// that was started for it, not by the probe of the host's start: a host that started without a CLI, or with the owner's, and then got
// its own copy (D-181) would otherwise refuse the message as journal_unsupported.
func TestSessionIsReadByTheVersionStartedForIt(t *testing.T) {
	m := &WorkSessions{cfg: WorkSessionsConfig{Versions: map[string]string{}, VersionNow: func(executor string) string {
		if executor == "codex" {
			return "0.169.0"
		}
		return ""
	}}, keys: map[string]*keyState{}}
	if got := m.versionNow("codex"); got != "0.169.0" {
		t.Fatalf("versionNow = %q", got)
	}
	m.keys["new"] = &keyState{Key: "new", Executor: "codex", CLIVersion: m.versionNow("codex")}
	if got := m.journalVersion("new", "codex"); got != "0.169.0" {
		t.Fatalf("journal version of the new session = %q, want the version started for it", got)
	}
	// A session that predates the record, and an executor nothing is known of, keep the probe of the host's start.
	m.cfg.Versions["claude"] = "2.1.326"
	m.keys["old"] = &keyState{Key: "old", Executor: "claude"}
	if got := m.journalVersion("old", "claude"); got != "2.1.326" {
		t.Fatalf("journal version of the older session = %q", got)
	}
	if got := m.journalVersion("none", "claude"); got != "2.1.326" {
		t.Fatalf("journal version of an unknown session = %q", got)
	}
}
