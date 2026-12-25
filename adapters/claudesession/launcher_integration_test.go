//go:build integration

package claudesession

import (
	"context"
	"net"
	"net/http"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

func TestLoopbackLauncherMCPAndClose(t *testing.T) {
	launcher, err := NewLauncher(Config{Sessions: &fakeRunner{}})
	if err != nil {
		t.Fatal(err)
	}
	agent, err := launcher.Launch(t.Context(), ports.AgentServerSpec{Bin: "/fake/bin/claude", Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	srv := agent.(*server)
	t.Cleanup(func() { closeWithinTest(t, srv) })
	addr := srv.listener.Addr().(*net.TCPAddr)
	if !addr.IP.IsLoopback() {
		t.Fatalf("MCP listener address: %v", addr)
	}
	client := &http.Client{Timeout: time.Second}
	t.Cleanup(client.CloseIdleConnections)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+addr.String()+threadPathPrefix+"unknown", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated request: HTTP %d", resp.StatusCode)
	}
	closeWithinTest(t, srv)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	var dialer net.Dialer
	if conn, err := dialer.DialContext(ctx, "tcp", addr.String()); err == nil {
		_ = conn.Close()
		t.Fatal("the MCP listener still accepts connections")
	}
}
