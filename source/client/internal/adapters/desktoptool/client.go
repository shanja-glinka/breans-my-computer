package desktoptool

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	_ "image/jpeg" // Register screenshot formats without retaining image content.
	_ "image/png"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// Client checks the tool through the public program wrapper and handles only the three typed desktop commands.
// Install and Resolve must verify the running signed release; Save stores only summary evidence.
type Client struct {
	Install func(context.Context) (string, error)
	Resolve func(context.Context) (string, error)
	Load    func() (*clisupport.DesktopState, error)
	Save    func(*clisupport.DesktopState) error
	Wrapper string
	Env     []string
	mu      sync.Mutex
	run     command
	gui     func(context.Context, []string) ([]string, string, []string)
}

func (c *Client) call(ctx context.Context, args ...string) ([]byte, error) {
	if c.run != nil {
		return c.run(ctx, c.Env, c.Wrapper, append([]string{"desktop", "run"}, args...)...)
	}
	return capture(ctx, c.Env, c.Wrapper, append([]string{"desktop", "run"}, args...)...)
}

// Status reports installation independently of permissions; reading status never installs anything.
func (c *Client) Status(ctx context.Context) *clisupport.DesktopState {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.status(ctx)
}

func (c *Client) status(ctx context.Context) *clisupport.DesktopState {
	d, err := c.Load()
	if err != nil || d == nil {
		d = &clisupport.DesktopState{GUISession: "unknown"}
	}
	_, err = c.Resolve(ctx)
	installed, previousVersion := d.Installed, d.Version
	d.Installed = err == nil
	if d.Installed {
		d.Version = clisupport.DesktopVersion
	} else {
		d.Version = ""
	}
	if d.Installed != installed || d.Version != previousVersion {
		d.PermissionsChangedAt = time.Now().UTC()
		// A failed write still returns the conservative boundary; the next successful write persists it.
		_ = c.Save(d)
	}
	return d
}

// Check performs read-only accessibility and screenshot checks and preserves loss after an earlier success.
// A successful process exit, installation or permission guide alone never grants a capability.
func (c *Client) Check(ctx context.Context) (*clisupport.DesktopState, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	d := c.status(ctx)
	gui := c.gui
	if gui == nil {
		gui = Environment
	}
	_, d.GUISession, d.Limits = gui(ctx, c.Env)
	d.GrantedBinary = "unknown_until_owner_acceptance"
	if d.Checks == nil {
		d.Checks = map[string]clisupport.DesktopCheck{}
	}
	for _, capability := range []string{"accessibility", "screen_recording"} {
		// A permission change while the read is running invalidates it, even when the read finishes later.
		checkedAt := time.Now().UTC()
		ok := false
		if d.Installed && d.GUISession == "present" {
			if capability == "accessibility" {
				ok = c.accessibility(ctx)
			} else {
				raw, err := c.call(ctx, "screenshot")
				ok = err == nil && screenshotOK(raw)
			}
		}
		result := "failed"
		if ok {
			result = "ok"
		} else if old := d.Checks[capability].Result; old == "ok" || old == "lost" {
			result = "lost"
		}
		d.Checks[capability] = clisupport.DesktopCheck{Result: result, At: checkedAt}
		if !ok && runtime.GOOS == "linux" && capability == "accessibility" {
			d.Limits = append(d.Limits, "atspi_unavailable")
		}
	}
	return d, c.Save(d)
}

func (c *Client) accessibility(ctx context.Context) bool {
	app := "Finder"
	if runtime.GOOS == "linux" {
		raw, err := c.call(ctx, "list-apps")
		if err != nil {
			return false
		}
		var envelope struct {
			OK   bool            `json:"ok"`
			Data json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(raw, &envelope); err != nil || !envelope.OK {
			return false
		}
		var apps []struct {
			PID int `json:"pid"`
		}
		if err := json.Unmarshal(envelope.Data, &apps); err != nil || len(apps) == 0 || apps[0].PID <= 0 {
			return false
		}
		app = strconv.Itoa(apps[0].PID)
	}
	// macOS: the Dock is always present and reading its tree needs Accessibility; Finder often has no window, which
	// answers WINDOW_NOT_FOUND although the permission is granted (found by the live run on 17 Nov 2026).
	args := []string{"snapshot", "--app", app}
	if runtime.GOOS == "darwin" {
		args = []string{"snapshot", "--surface", "dock"}
	}
	raw, err := c.call(ctx, args...)
	return err == nil && accessibilityOK(raw)
}

type desktopElement struct {
	Role     string           `json:"role"`
	Name     string           `json:"name"`
	Ref      string           `json:"ref_id"`
	Children []desktopElement `json:"children"`
}

func nonemptyElement(e desktopElement) bool {
	if e.Role != "" && (e.Name != "" || e.Ref != "") {
		return true
	}
	return slices.ContainsFunc(e.Children, nonemptyElement)
}

func accessibilityOK(raw []byte) bool {
	var e struct {
		OK      bool   `json:"ok"`
		Command string `json:"command"`
		Data    struct {
			Tree desktopElement `json:"tree"`
		} `json:"data"`
	}
	return json.Unmarshal(raw, &e) == nil && e.OK && e.Command == "snapshot" && nonemptyElement(e.Data.Tree)
}

func screenshotOK(raw []byte) bool {
	var e struct {
		OK      bool            `json:"ok"`
		Command string          `json:"command"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &e); err != nil || !e.OK || e.Command != "screenshot" {
		return false
	}
	// agent-desktop 1.3.1 and 1.4.0 answers {"data":{"data":"<base64 PNG>"}}; a bare base64 string is accepted as well.
	var encoded string
	if json.Unmarshal(e.Data, &encoded) != nil {
		var inner struct {
			Data string `json:"data"`
		}
		if json.Unmarshal(e.Data, &inner) != nil {
			return false
		}
		encoded = inner.Data
	}
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(decoded) == 0 {
		return false
	}
	info, _, err := image.DecodeConfig(bytes.NewReader(decoded))
	return err == nil && info.Width > 0 && info.Height > 0
}

// Permissions opens the macOS guide in the owner's current GUI session. Linux has no equivalent system dialog.
func (c *Client) Permissions(ctx context.Context) error {
	if runtime.GOOS == "linux" {
		return errNoSystemDialog
	}
	if runtime.GOOS != "darwin" {
		return errors.New("platform_unsupported")
	}
	if err := c.permissionsChanged(ctx); err != nil {
		return err
	}
	_, err := c.call(ctx, "permissions", "--guide")
	return err
}

func (c *Client) permissionsChanged(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	d := c.status(ctx)
	d.PermissionsChangedAt = time.Now().UTC()
	return c.Save(d)
}

var errNoSystemDialog = errors.New("linux_no_system_dialog")

// Handle implements the host command handler for desktop actions, with no URL or executable argument.
func (c *Client) Handle(ctx context.Context, cmd ports.HostCommand, report func(ports.HostCommandUpdate)) {
	report(ports.HostCommandUpdate{State: ports.CommandRunning})
	var err error
	switch cmd.Kind {
	case "desktop_install":
		_, err = c.Install(ctx)
		if err == nil && runtime.GOOS == "darwin" {
			_, err = c.call(ctx, "version")
		}
	case "desktop_permissions":
		err = c.Permissions(ctx)
	case "desktop_check":
	default:
		report(ports.HostCommandUpdate{State: ports.CommandFailed, Reason: "unsupported_command"})
		return
	}
	d, checkErr := c.Check(ctx)
	if errors.Is(err, errNoSystemDialog) {
		report(ports.HostCommandUpdate{State: ports.CommandFailed, Reason: "linux_no_system_dialog"})
		return
	}
	if err != nil || checkErr != nil {
		report(ports.HostCommandUpdate{State: ports.CommandFailed, Reason: "desktop_action_failed"})
		return
	}
	raw, err := json.Marshal(d)
	if err != nil {
		report(ports.HostCommandUpdate{State: ports.CommandFailed, Reason: "desktop_state_failed"})
		return
	}
	report(ports.HostCommandUpdate{State: ports.CommandCompleted, Result: raw})
}

// RunChecks checks at startup and every five minutes only while the managed tool is installed.
func (c *Client) RunChecks(ctx context.Context) {
	tick := time.NewTicker(5 * time.Minute)
	defer tick.Stop()
	for {
		if _, err := c.Resolve(ctx); err == nil {
			_, _ = c.Check(ctx)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
