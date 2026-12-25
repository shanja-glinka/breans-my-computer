package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/personalupdate"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/personalrelease"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/desktoptool"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksession"
)

func codexComputerUseBridge() string {
	if config.CodexComputerUseCommand() == "" {
		return ""
	}
	self, err := os.Executable()
	if err != nil || !filepath.IsAbs(self) {
		return ""
	}
	return self
}

func codexComputerUseAction(catalogueOnly bool, stderr io.Writer) int {
	account, err := worksession.LookupAccount()
	if err != nil {
		say(stderr, "Codex Computer Use account unavailable")
		return 1
	}
	path := config.CodexComputerUseCommandAt(account.Home)
	if path == "" {
		say(stderr, "Codex Computer Use client unavailable")
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	native := exec.CommandContext(ctx, path, "mcp") //nolint:gosec // the native client has a fixed path inside the operating system account
	native.Env = append(config.DesktopEnvironment(), "HOME="+account.Home)
	if err := desktoptool.ServeCodexMCP(ctx, &mcp.StdioTransport{}, native, catalogueOnly); err != nil && ctx.Err() == nil {
		say(stderr, "Codex Computer Use bridge unavailable")
		return 1
	}
	return 0
}

// buildToolsMetadata recovers optional metadata omitted by an older updater, verified against the signed release.
//
//nolint:gochecknoglobals // set at link time by the personal release builder
var buildToolsMetadata string

// desktopClient builds the client of the managed desktop tool. Its Wrapper is bin/breans with no fallback to the previous
// name: this worker runs only after the release's start has migrated the home (install.sh moves a pre-rename home), so bin/breans
// exists by then.
func desktopClient(layout personalupdate.Layout, keys personalrelease.KeySet, version string) *desktoptool.Client {
	raw, _ := base64.StdEncoding.DecodeString(buildToolsMetadata)
	i := personalupdate.DesktopInstaller{Layout: layout, Builtin: keys, Download: registryDownload(nil), EmbeddedMetadata: raw}
	return &desktoptool.Client{
		Install: func(ctx context.Context) (string, error) { return i.Execute(ctx, version) },
		Resolve: func(ctx context.Context) (string, error) { return i.Resolve(ctx, version) },
		Load:    layout.State().DesktopState, Save: layout.State().SaveDesktopState,
		Wrapper: filepath.Join(layout.Bin(), "breans"), Env: config.DesktopEnvironment(),
	}
}

func desktopAction(ctx context.Context, action string, args []string, layout personalupdate.Layout, keys personalrelease.KeySet, inherited bool, stdout, stderr io.Writer) int {
	if desktopUsesGUI(action) {
		segment, closeLease, err := personalupdate.OpenDesktopLease(ctx, inherited)
		if err != nil {
			_ = json.NewEncoder(stdout).Encode(map[string]any{"ok": false, "error": err.Error()})
			return 1
		}
		defer closeLease()
		ctx = segment
	}
	version, err := runningVersion()
	if err != nil {
		say(stderr, "desktop: release unavailable")
		return 1
	}
	c := desktopClient(layout, keys, version)
	switch action {
	case "desktop-run":
		bin, resolveErr := c.Resolve(ctx)
		if resolveErr != nil {
			say(stderr, "desktop: managed tool is not installed or failed verification")
			return 1
		}
		role := os.Getenv(clisupport.ManagedDesktopRoleEnv)
		if role == "1" || role == clisupport.ManagedDesktopCooperator {
			switch mode := os.Getenv(personalupdate.DesktopRoleScopeEnv); mode {
			case "navigate", "observe":
				ctx = personalupdate.WithDesktopRoleScope(ctx, personalupdate.DesktopRoleScope{ObserveOnly: mode == "observe"})
			}

			// Every command of a role goes through the role's range (D-187 item 7); a refusal is answered as agent-desktop answers.
			if role == clisupport.ManagedDesktopCooperator && len(args) != 0 && args[0] == "screenshot" {
				err = desktoptool.ErrRoleCommand
			} else {
				err = desktoptool.RunRole(ctx, bin, args, c.Env, os.Stdin, stdout, stderr)
			}
			if errors.Is(err, desktoptool.ErrRoleClickUnverified) || errors.Is(err, desktoptool.ErrMailRoleClick) ||
				errors.Is(err, desktoptool.ErrRoleCommand) || errors.Is(err, desktoptool.ErrRoleURL) {
				_ = json.NewEncoder(stdout).Encode(map[string]any{"ok": false, "error": err.Error()})
				return 1
			}
		} else {
			err = desktoptool.Run(ctx, bin, args, c.Env, os.Stdin, stdout, stderr)
		}
	case "desktop-install", "desktop-status", "desktop-permissions":
		kind := strings.ReplaceAll(action, "-", "_")
		if action == "desktop-status" {
			kind = "desktop_check"
		}
		code := 0
		c.Handle(ctx, ports.HostCommand{Kind: kind}, func(update ports.HostCommandUpdate) {
			if update.State == ports.CommandFailed {
				say(stderr, update.Reason)
				code = 1
			}
			if update.State == ports.CommandCompleted {
				_, _ = stdout.Write(append(update.Result, '\n'))
			}
		})
		return code
	default:
		return 2
	}
	if err != nil {
		_ = json.NewEncoder(stderr).Encode(map[string]string{"error": "desktop_command_failed"})
		return 1
	}
	return 0
}

func programWithDesktop(ctx context.Context, base func() *ports.ProgramStatus, c *desktoptool.Client) func() *ports.ProgramStatus {
	return func() *ports.ProgramStatus {
		p := base()
		if p == nil {
			return nil
		}
		out := *p
		out.Desktop = c.Status(ctx)
		return &out
	}
}

func desktopUsesGUI(action string) bool {
	switch action {
	case "desktop-run":
		return true
	default:
		return false
	}
}
