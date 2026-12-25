package desktoptool

import (
	"context"
	"encoding/json"
	"io"
	"os/exec"
	"regexp"
	"runtime"
	"time"
)

// roleAppName is the name of an application an agent may bring forward: letters, digits, spaces and . _ - only, so the name can sit
// inside an AppleScript string literal without any escape.
var roleAppName = regexp.MustCompile(`^[\p{L}\p{N}][\p{L}\p{N} ._-]{0,63}$`)

// activateRoleApp brings an application to the front through macOS, which also switches to the desktop that holds its window
// (Desktop Agent's own activation does not). macOS asks the owner's Automation permission for it once (D-187 item 7).
func activateRoleApp(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) != 2 || !roleAppName.MatchString(args[1]) || runtime.GOOS != "darwin" {
		return ErrRoleCommand
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/osascript", "-e", `tell application "`+args[1]+`" to activate`) //nolint:gosec // a checked application name inside a fixed script, no shell
	inheritDesktopLease(ctx, cmd)
	out, err := cmd.CombinedOutput()
	reply := map[string]any{"ok": err == nil, "command": "activate-app", "data": map[string]string{"app": args[1]}}
	if err != nil {
		reply["error"] = map[string]string{"code": "ACTIVATE_FAILED", "message": string(out)}
	}
	if encodeErr := json.NewEncoder(stdout).Encode(reply); encodeErr != nil {
		return encodeErr
	}
	return nil
}
