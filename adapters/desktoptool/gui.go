package desktoptool

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/personalupdate"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
)

// Environment discovers a GUI session of the calling uid without trusting the daemon's stale GUI environment.
// Discovery failures are unknown; a complete inventory without an active user session is absent.
func Environment(ctx context.Context, base []string) (env []string, session string, limits []string) {
	return guiEnvironment(ctx, runtime.GOOS, strconv.Itoa(os.Getuid()), base, capture)
}

type command func(context.Context, []string, string, ...string) ([]byte, error)

func guiEnvironment(ctx context.Context, platform, uid string, base []string, run command) (env []string, session string, limits []string) {
	env = make([]string, 0, len(base)+4)
	for _, pair := range base {
		key, _, _ := strings.Cut(pair, "=")
		if !guiKey(key) {
			env = append(env, pair)
		}
	}
	if platform == "darwin" {
		out, err := run(ctx, env, "/usr/bin/stat", "-f", "%u", "/dev/console")
		if err != nil {
			return env, "unknown", nil
		}
		if uid == "0" || strings.TrimSpace(string(out)) != uid {
			return env, "absent", nil
		}
		return env, "present", nil
	}
	if platform != "linux" {
		return env, "unknown", []string{"platform_unsupported"}
	}
	limits = []string{"linux_no_system_dialog"}
	out, err := run(ctx, env, "loginctl", "list-sessions", "--no-legend", "--no-pager")
	if err != nil {
		return env, "unknown", limits
	}
	found, unknown := false, false
	for line := range strings.SplitSeq(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[1] != uid {
			continue
		}
		info, err := run(ctx, env, "loginctl", "show-session", fields[0], "-p", "User", "-p", "Active", "-p", "Type")
		if err != nil {
			unknown = true
			continue
		}
		props := properties(info)
		if props["User"] == uid && props["Active"] == "yes" && (props["Type"] == "x11" || props["Type"] == "wayland") {
			found = true
			if props["Type"] == "wayland" {
				limits = append(limits, "wayland_input_limited")
			}
			break
		}
	}
	if !found {
		if unknown {
			return env, "unknown", limits
		}
		return env, "absent", limits
	}
	// The user manager bus must be addressed before asking it for the current GUI variables.
	env = append(env, "XDG_RUNTIME_DIR=/run/user/"+uid, "DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/"+uid+"/bus")
	out, err = run(ctx, env, "systemctl", "--user", "show-environment")
	if err != nil {
		return env, "unknown", limits
	}
	props := properties(out)
	for _, key := range []string{"DISPLAY", "WAYLAND_DISPLAY", "XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS"} {
		if v := props[key]; v != "" && !strings.ContainsAny(v, "\x00\r\n") {
			env = replaceEnv(env, key, v)
		}
	}
	return env, "present", limits
}

func guiKey(key string) bool {
	return key == "DISPLAY" || key == "WAYLAND_DISPLAY" || key == "XDG_RUNTIME_DIR" || key == "DBUS_SESSION_BUS_ADDRESS"
}

func properties(raw []byte) map[string]string {
	out := map[string]string{}
	for line := range strings.SplitSeq(string(raw), "\n") {
		key, value, ok := strings.Cut(line, "=")
		if ok {
			out[key] = value
		}
	}
	return out
}

func replaceEnv(env []string, key, value string) []string {
	var out []string
	for _, pair := range env {
		if !strings.HasPrefix(pair, key+"=") {
			out = append(out, pair)
		}
	}
	return append(out, key+"="+value)
}

type boundedOutput struct{ bytes.Buffer }

func (b *boundedOutput) Write(p []byte) (int, error) {
	if b.Len()+len(p) > 8<<20 {
		return 0, errors.New("desktop output exceeds limit")
	}
	return b.Buffer.Write(p)
}

func capture(ctx context.Context, env []string, bin string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return captureWithDeadline(ctx, env, bin, args...)
}

func captureWithDeadline(ctx context.Context, env []string, bin string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, bin, args...) //nolint:gosec // fixed discovery executable or verified signed native binary
	cmd.Env = env
	cmd.WaitDelay = time.Second
	var out boundedOutput
	cmd.Stdout, cmd.Stderr = &out, io.Discard
	if err := cmd.Run(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// Run executes a verified native binary for the explicit shell wrapper, discovering GUI variables at call time.
func Run(ctx context.Context, bin string, args, base []string, stdin io.Reader, stdout, stderr io.Writer) error {
	return runBeforeStart(ctx, bin, args, base, stdin, stdout, stderr, nil)
}

func runBeforeStart(ctx context.Context, bin string, args, base []string, stdin io.Reader, stdout, stderr io.Writer, beforeStart func(context.Context) error) error {
	env, session, _ := Environment(ctx, base)
	if session == "absent" {
		return clisupport.ErrNoDesktopSession
	}
	if session != "present" {
		return fmt.Errorf("desktop GUI session: %s", session)
	}
	cmd := exec.CommandContext(ctx, bin, args...) //nolint:gosec // path verified against signed tools metadata immediately before this call
	cmd.Env, cmd.Stdin, cmd.Stdout, cmd.Stderr = env, stdin, stdout, stderr
	inheritDesktopLease(ctx, cmd)
	cmd.WaitDelay = time.Second
	if beforeStart != nil {
		if err := beforeStart(ctx); err != nil {
			return err
		}
	}
	return cmd.Run()
}

func inheritDesktopLease(ctx context.Context, cmd *exec.Cmd) {
	if lease := personalupdate.DesktopLeaseFrom(ctx); lease != nil {
		cmd.ExtraFiles = []*os.File{lease}
	}
}
