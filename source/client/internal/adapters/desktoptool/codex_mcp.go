package desktoptool

import (
	"context"
	"errors"
	"os/exec"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/personalupdate"
)

// ServeCodexMCP preserves the native tool protocol while arbitrating access with the local desktop viewer.
// Persistent sessions receive only the native app catalogue, which contains no window images or input operations.
func ServeCodexMCP(ctx context.Context, transport mcp.Transport, native *exec.Cmd, catalogueOnly bool) error {
	output, err := native.StdoutPipe()
	if err != nil {
		return err
	}
	defer func() { _ = output.Close() }()
	input, err := native.StdinPipe()
	if err != nil {
		return err
	}
	defer func() { _ = input.Close() }()
	if err := native.Start(); err != nil {
		return err
	}
	stopNative := sync.OnceFunc(func() {
		_ = native.Process.Kill()
		_ = native.Wait()
	})
	defer stopNative()

	client := mcp.NewClient(&mcp.Implementation{Name: "breans-desktop", Version: "1"}, nil)
	upstream, err := client.Connect(ctx, &mcp.IOTransport{Reader: output, Writer: input}, nil)
	if err != nil {
		return err
	}
	defer func() { _ = upstream.Close() }()

	options := &mcp.ServerOptions{}
	if !catalogueOnly {
		options.Instructions = upstream.InitializeResult().Instructions
	}
	server := mcp.NewServer(upstream.InitializeResult().ServerInfo, options)
	for tool, err := range upstream.Tools(ctx, nil) {
		if err != nil {
			return err
		}
		if catalogueOnly && tool.Name != "list_apps" {
			continue
		}
		server.AddTool(tool, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return callCodexDesktop(ctx, upstream, stopNative, tool.Name, req.Params.Arguments)
		})
	}
	return server.Run(ctx, transport)
}

func callCodexDesktop(ctx context.Context, upstream *mcp.ClientSession, stopNative func(), name string, args any) (*mcp.CallToolResult, error) {
	if name == "list_apps" {
		return upstream.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	}
	_, closeLease, err := personalupdate.OpenDesktopLease(ctx, false)
	if err != nil {
		text := err.Error()
		if errors.Is(err, personalupdate.ErrDesktopBusy) {
			text += ": the owner or another agent has desktop control. Wait for control to be returned and observe the app again."
		}
		return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil
	}
	defer closeLease()
	result, err := upstream.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		// A cancelled request can still be executing in the native client. Its process must
		// finish before this call lets the owner or another tool acquire the GUI.
		stopNative()
	}
	return result, err
}
