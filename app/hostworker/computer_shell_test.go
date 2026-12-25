package hostworker

import (
	"testing"

	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

func TestComputerShellNeedsNoCLIOrWorkBindingAndSurvivesBindingChanges(t *testing.T) {
	source := &shellSource{}
	m, rt, _ := newShellSessions(t, source, true)
	m.cfg.OwnLogin = true
	m.UseDevices(everyAccess{})
	m.cfg.ComputerHome = t.TempDir()
	args := ws1.ShellStartArgs{Kind: ws1.KindComputer, ConversationID: "c1", SessionID: "computer-terminal", Key: "a1b2c3d4e5f6a7b8"}
	if reason := m.startShell(t.Context(), args); reason != "" {
		t.Fatalf("computer terminal: %s", reason)
	}
	if len(rt.started) != 1 || rt.started[0].Dir != m.cfg.ComputerHome || source.reads != 0 {
		t.Fatal("computer terminal used a work binding")
	}
	source.rebind()
	m.watchShellsOnce(t.Context())
	if len(rt.stopped) != 0 || source.reads != 0 {
		t.Fatal("work-binding watcher killed computer terminal")
	}
	m.cfg.OwnLogin = false
	args.Key = "b1b2c3d4e5f6a7b8"
	if reason := m.startShell(t.Context(), args); reason == "" {
		t.Fatal("shared host started computer terminal")
	}
	if reason := m.start(t.Context(), "anything", ws1.StartArgs{Computer: true}); reason != "computer_session_denied" {
		t.Fatalf("shared host accepted Computer: %q", reason)
	}
}

// TestStandFakeComputerRunsTheComputerInItsOwnFolder: the stand's fake personal host has no own login, yet its conversation with
// the computer and the computer's terminal must start (IMPL-077: "the computer refused the session" on the stand). They run in the
// host's own folder; the gate still refuses a project, a worker profile or memory, as on a real computer.
func TestStandFakeComputerRunsTheComputerInItsOwnFolder(t *testing.T) {
	source := &shellSource{}
	m, rt, _ := newShellSessions(t, source, true)
	m.cfg.OwnLogin, m.cfg.FakeComputer = false, true
	m.UseDevices(everyAccess{})
	m.cfg.ComputerHome = t.TempDir()
	args := ws1.ShellStartArgs{Kind: ws1.KindComputer, ConversationID: "c1", SessionID: "computer-terminal", Key: "c1b2c3d4e5f6a7b8"}
	if reason := m.startShell(t.Context(), args); reason != "" {
		t.Fatalf("fake computer terminal: %s", reason)
	}
	if len(rt.started) != 1 || rt.started[0].Dir != m.cfg.ComputerHome {
		t.Fatal("fake computer terminal ran outside its folder")
	}
	if reason := m.start(t.Context(), "anything", ws1.StartArgs{Computer: true}); reason == "computer_session_denied" {
		t.Fatal("fake computer refused its own session")
	}
	for name, bad := range map[string]ws1.StartArgs{"project": {Computer: true, Project: "p"}, "memory": {Computer: true, Context: "memory"}} {
		if reason := m.start(t.Context(), "anything", bad); reason != "computer_session_denied" {
			t.Fatalf("%s: %q", name, reason)
		}
	}
	m.cfg.FakeComputer = false
	args.Key = "d1b2c3d4e5f6a7b8"
	if reason := m.startShell(t.Context(), args); reason == "" {
		t.Fatal("a host without a computer started its terminal")
	}
}
