package desktoptool

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/personalupdate"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/conversation"
)

func TestActualEvidenceRequiresNonemptyTreeAndImage(t *testing.T) {
	for _, raw := range []string{`{}`, `{"ok":true}`, `{"ok":true,"command":"snapshot","data":{"tree":{}}}`, `{"ok":false,"command":"snapshot","data":{"tree":{"role":"button","name":"x"}}}`} {
		if accessibilityOK([]byte(raw)) {
			t.Fatalf("empty/failed tree counts: %s", raw)
		}
	}
	if !accessibilityOK([]byte(`{"ok":true,"command":"snapshot","data":{"tree":{"role":"window","children":[{"role":"button","ref_id":"@x"}]}}}`)) {
		t.Fatal("read element rejected")
	}
	for _, raw := range []string{`{"ok":true,"command":"screenshot","data":{}}`, `{"ok":true,"command":"screenshot","data":{"base64":"eA=="}}`} {
		if screenshotOK([]byte(raw)) {
			t.Fatal("non-image counts as screenshot")
		}
	}
	if !screenshotOK(screenshotFixture(t)) {
		t.Fatal("real nonempty screenshot rejected")
	}
}

func TestPermissionChangeInvalidatesOlderChecksAndSurvivesStaleWriter(t *testing.T) {
	ctx := context.Background()
	layout := personalupdate.Layout{Home: t.TempDir()}
	if err := layout.Prepare(); err != nil {
		t.Fatal(err)
	}
	requested := time.Unix(5000, 0)
	old := &clisupport.DesktopState{Installed: true, Version: clisupport.DesktopVersion, GUISession: "present", PermissionsChangedAt: requested.Add(time.Second), Checks: map[string]clisupport.DesktopCheck{
		"accessibility": {Result: "ok", At: requested.Add(2 * time.Second)}, "screen_recording": {Result: "ok", At: requested.Add(2 * time.Second)},
	}}
	if err := layout.State().SaveDesktopState(old); err != nil {
		t.Fatal(err)
	}
	c := persistedDesktopClient(t, layout, true)
	if !desktopHelpSatisfied(requested, c.Status(ctx)) {
		t.Fatal("initial actual checks were not accepted")
	}
	if err := c.permissionsChanged(ctx); err != nil {
		t.Fatal(err)
	}
	invalidated := c.Status(ctx)
	if !invalidated.PermissionsChangedAt.After(old.Checks["accessibility"].At) || desktopHelpSatisfied(requested, invalidated) {
		t.Fatal("new permission change retained older proof")
	}
	// This models a daemon that loaded old before the shell opened settings and only now finishes saving.
	if err := layout.State().SaveDesktopState(old); err != nil {
		t.Fatal(err)
	}
	persisted, err := layout.State().DesktopState()
	if err != nil || !persisted.PermissionsChangedAt.Equal(invalidated.PermissionsChangedAt) || desktopHelpSatisfied(requested, persisted) {
		t.Fatalf("stale writer reversed permission invalidation: %+v %v", persisted, err)
	}
	fresh, err := c.Check(ctx)
	if err != nil || !desktopHelpSatisfied(requested, fresh) {
		t.Fatalf("new actual checks did not restore readiness: %+v %v", fresh, err)
	}
}

func TestOlderToolStateRetainsSuccessAndUpgradeCheckReportsLost(t *testing.T) {
	ctx := context.Background()
	layout := personalupdate.Layout{Home: t.TempDir()}
	if err := layout.Prepare(); err != nil {
		t.Fatal(err)
	}
	oldCheck := time.Unix(5002, 0)
	legacy := clisupport.DesktopState{Installed: true, Version: "1.2.9", GUISession: "present", PermissionsChangedAt: time.Unix(5001, 0), Checks: map[string]clisupport.DesktopCheck{
		"accessibility": {Result: "ok", At: oldCheck}, "screen_recording": {Result: "ok", At: oldCheck},
	}}
	raw, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(layout.State().Dir, "desktop.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	history, err := layout.State().DesktopState()
	if err != nil || history.Version != legacy.Version || history.Checks["accessibility"].Result != "ok" || clisupport.ValidDesktop(history) {
		t.Fatalf("older-version history was discarded or accepted as current: %+v %v", history, err)
	}
	c := persistedDesktopClient(t, layout, false)
	upgraded := c.Status(ctx)
	if upgraded.Version != clisupport.DesktopVersion || !upgraded.PermissionsChangedAt.After(oldCheck) || upgraded.Checks["accessibility"].Result != "ok" || desktopHelpSatisfied(time.Unix(5000, 0), upgraded) {
		t.Fatalf("upgrade failed to invalidate retained evidence: %+v", upgraded)
	}
	failed, err := c.Check(ctx)
	if err != nil || failed.Checks["accessibility"].Result != "lost" || failed.Checks["screen_recording"].Result != "lost" {
		t.Fatalf("upgrade discarded earlier successes instead of reporting loss: %+v %v", failed, err)
	}
	persisted, err := layout.State().DesktopState()
	if err != nil || persisted.Checks["accessibility"].Result != "lost" || !persisted.PermissionsChangedAt.Equal(upgraded.PermissionsChangedAt) {
		t.Fatalf("loss did not survive persistence: %+v %v", persisted, err)
	}
}

func desktopHelpSatisfied(requested time.Time, d *clisupport.DesktopState) bool {
	evidence := conversation.ComputerHelpEvidence{Installed: d.Installed, GUISession: d.GUISession == "present", PermissionsChangedAt: d.PermissionsChangedAt, Checks: map[string]time.Time{}}
	for capability, check := range d.Checks {
		if check.Result == "ok" {
			evidence.Checks[capability] = check.At
		}
	}
	return conversation.ComputerHelpSatisfied("desktop_permission", []string{"accessibility", "screen_recording"}, requested, evidence)
}

func persistedDesktopClient(t *testing.T, layout personalupdate.Layout, works bool) *Client {
	t.Helper()
	c := &Client{
		Wrapper: "/program/bin/breans", Load: layout.State().DesktopState, Save: layout.State().SaveDesktopState,
		Resolve: func(context.Context) (string, error) { return "/verified/native", nil },
		gui:     func(context.Context, []string) ([]string, string, []string) { return nil, "present", nil },
	}
	c.run = func(_ context.Context, _ []string, _ string, args ...string) ([]byte, error) {
		if args[2] == "list-apps" {
			return []byte(`{"ok":true,"data":[{"pid":42}]}`), nil
		}
		if works {
			if args[2] == "screenshot" {
				return screenshotFixture(t), nil
			}
			return []byte(`{"ok":true,"command":"snapshot","data":{"tree":{"role":"button","name":"Known app element"}}}`), nil
		}
		return []byte(`{"ok":true}`), nil
	}
	return c
}

func screenshotFixture(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	// The shape agent-desktop 1.3.1 really answers (checked on 17 Nov 2026): {"data":{"data":"<base64 PNG>"}}.
	raw, err := json.Marshal(map[string]any{"ok": true, "command": "screenshot", "data": map[string]string{"data": base64.StdEncoding.EncodeToString(b.Bytes())}})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestChecksUseWrapperAndPersistLossAfterEarlierSuccess(t *testing.T) {
	ctx := context.Background()
	var saved *clisupport.DesktopState
	works, installed := true, true
	c := &Client{Wrapper: "/private/program/bin/breans", Load: func() (*clisupport.DesktopState, error) {
		if saved == nil {
			return nil, nil
		}
		raw, _ := json.Marshal(saved)
		var out clisupport.DesktopState
		_ = json.Unmarshal(raw, &out)
		return &out, nil
	}, Save: func(d *clisupport.DesktopState) error { saved = d; return nil }, Resolve: func(context.Context) (string, error) {
		if !installed {
			return "", errors.New("absent")
		}
		return "/verified/native", nil
	}, gui: func(context.Context, []string) ([]string, string, []string) { return nil, "present", nil }}
	c.run = func(_ context.Context, _ []string, bin string, args ...string) ([]byte, error) {
		if bin != c.Wrapper || len(args) < 3 || !slices.Equal(args[:2], []string{"desktop", "run"}) {
			t.Fatalf("bypassed wrapper: %s %v", bin, args)
		}
		if !works {
			return []byte(`{"ok":true}`), nil
		}
		switch args[2] {
		case "list-apps":
			return []byte(`{"ok":true,"data":[{"pid":42}]}`), nil
		case "snapshot":
			return []byte(`{"ok":true,"command":"snapshot","data":{"tree":{"role":"button","name":"Known app element"}}}`), nil
		case "screenshot":
			return screenshotFixture(t), nil
		}
		return nil, errors.New("unexpected command")
	}
	first, err := c.Check(ctx)
	if err != nil || first.Checks["accessibility"].Result != "ok" || first.Checks["screen_recording"].Result != "ok" {
		t.Fatalf("actual check failed: %+v %v", first, err)
	}
	works = false
	second, err := c.Check(ctx)
	if err != nil || second.Checks["accessibility"].Result != "lost" || !second.Checks["accessibility"].At.After(first.Checks["accessibility"].At) {
		t.Fatalf("loss not preserved: %+v %v", second, err)
	}
	if second.GrantedBinary != "unknown_until_owner_acceptance" {
		t.Fatal("claimed a TCC grantee")
	}
	installed = false
	if d, err := c.Check(ctx); err != nil || d.Installed || d.Checks["screen_recording"].Result != "lost" {
		t.Fatal("removed tool retained permission proof")
	}
}

func TestLinuxGUIDiscoveryUsesCurrentUserSessionAndOnlyManagerGUIVariables(t *testing.T) {
	for _, mode := range []string{"wayland", "absent", "unknown"} {
		t.Run(mode, func(t *testing.T) {
			run := func(_ context.Context, _ []string, bin string, args ...string) ([]byte, error) {
				if bin == "systemctl" {
					return []byte("DISPLAY=:new\nWAYLAND_DISPLAY=wayland-7\nDBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/501/bus\nSECRET=do-not-copy\n"), nil
				}
				if args[0] == "list-sessions" {
					if mode == "unknown" {
						return nil, errors.New("unavailable")
					}
					if mode == "absent" {
						return []byte("1 100 other\n"), nil
					}
					return []byte("1 100 other\n7 501 owner\n"), nil
				}
				if args[1] != "7" {
					t.Fatal("looked up another user's session")
				}
				return []byte("User=501\nActive=yes\nType=wayland\n"), nil
			}
			env, state, limits := guiEnvironment(context.Background(), "linux", "501", []string{"DISPLAY=:old", "HOME=/home/owner"}, run)
			want := mode
			if mode == "wayland" {
				want = "present"
			}
			if state != want || !slices.Contains(limits, "linux_no_system_dialog") {
				t.Fatalf("state=%s limits=%v", state, limits)
			}
			joined := strings.Join(env, "\n")
			if strings.Contains(joined, ":old") || strings.Contains(joined, "SECRET") {
				t.Fatalf("stale or unrelated env: %v", env)
			}
			if mode == "wayland" && (!slices.Contains(env, "DISPLAY=:new") || !slices.Contains(limits, "wayland_input_limited")) {
				t.Fatal("current GUI env not passed")
			}
		})
	}
}
