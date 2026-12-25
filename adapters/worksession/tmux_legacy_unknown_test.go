package worksession_test

import (
	"context"
	"net"
	"os"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksession"
)

// K3: the shared server of an earlier version answers, but its sessions cannot be read. Their
// state is unknown, not absent: the list fails instead of succeeding without them, so the host
// neither publishes their absence nor stops a live session. A legacy server that is plainly gone
// (nobody listens) is still an absence, and a session of its own server is unaffected.
func TestTmuxLegacyServerThatCannotBeReadFailsTheList(t *testing.T) {
	tm := newTmux(t)
	ctx := context.Background()
	const own = "c1c2c3c4c5c6c7c8"
	if err := tm.Start(ctx, ports.WorkSessionSpec{Key: own, Dir: "/tmp", Argv: []string{"/bin/sh", "-c", "sleep 300"}, Cols: 80, Rows: 24}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tm.Stop(context.Background(), own) })

	legacy := worksession.LegacySocket(tm)
	listener, err := net.Listen("unix", legacy)
	if err != nil {
		t.Fatal(err)
	}
	// Something that is not tmux serves the shared socket: it accepts and hangs up.
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	if sessions, err := tm.List(ctx); err == nil {
		t.Fatalf("list = %+v with an unreadable legacy server, want an error (unknown state)", sessions)
	}

	// Nobody listens any more: the legacy server is confirmed gone, and the list succeeds.
	_ = listener.Close()
	if err := os.Remove(legacy); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	sessions, err := tm.List(ctx)
	if err != nil || len(sessions) != 1 || sessions[0].Key != own {
		t.Fatalf("list = %+v, %v: a gone legacy server must not fail the list", sessions, err)
	}
}
