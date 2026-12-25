package desktoptool

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/personalupdate"
)

func TestCodexDesktopCallSharesTheViewerLease(t *testing.T) {
	ctx := t.Context()
	callCtx, cancelCall := context.WithCancel(ctx)
	t.Cleanup(cancelCall)
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	server := mcp.NewServer(&mcp.Implementation{Name: "test-desktop", Version: "1"}, nil)
	var clicked atomic.Int32
	server.AddTool(&mcp.Tool{Name: "click", InputSchema: map[string]any{"type": "object"}}, func(ctx context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		_, release, err := personalupdate.OpenDesktopLease(ctx, false)
		if release != nil {
			release()
		}
		if !errors.Is(err, personalupdate.ErrDesktopBusy) {
			return nil, errors.New("native click ran without the shared lease")
		}
		clicked.Add(1)
		return &mcp.CallToolResult{}, nil
	})
	server.AddTool(&mcp.Tool{Name: "drag", InputSchema: map[string]any{"type": "object"}}, func(ctx context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		cancelCall()
		<-ctx.Done()
		return nil, ctx.Err()
	})
	upstreamServer, err := server.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = upstreamServer.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "test-breans", Version: "1"}, nil)
	upstream, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = upstream.Close() })

	_, ownerRelease, err := personalupdate.OpenDesktopLease(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	stopNative := func() { _ = upstream.Close() }
	result, err := callCodexDesktop(ctx, upstream, stopNative, "click", map[string]any{})
	ownerRelease()
	if err != nil || !result.IsError || !strings.Contains(result.Content[0].(*mcp.TextContent).Text, "desktop_busy") || clicked.Load() != 0 {
		t.Fatalf("native click while viewer held the lease: result=%+v err=%v clicks=%d", result, err, clicked.Load())
	}
	result, err = callCodexDesktop(ctx, upstream, stopNative, "click", map[string]any{})
	if err != nil || result.IsError || clicked.Load() != 1 {
		t.Fatalf("native click after viewer released the lease: result=%+v err=%v clicks=%d", result, err, clicked.Load())
	}
	stoppedUnderLease := false
	_, err = callCodexDesktop(callCtx, upstream, func() {
		_, release, takeoverErr := personalupdate.OpenDesktopLease(ctx, false)
		if release != nil {
			release()
		}
		stoppedUnderLease = errors.Is(takeoverErr, personalupdate.ErrDesktopBusy)
		stopNative()
	}, "drag", map[string]any{})
	if err == nil || !stoppedUnderLease {
		t.Fatalf("interrupted native input let the viewer acquire the lease before stopping: err=%v stoppedUnderLease=%v", err, stoppedUnderLease)
	}
}
