package desktoptool

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The range of a role is decided here, before agent-desktop runs (D-187 item 7): a refused command never reaches the binary.
func TestRoleRangeRefusesBeforeRunning(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want error
	}{
		{nil, ErrRoleCommand},
		{[]string{"screenshot"}, ErrRoleCommand},
		{[]string{"close-app", "Mail"}, ErrRoleCommand},
		{[]string{"batch", "[]"}, ErrRoleCommand},
		{[]string{"drag", "--from", "1,1"}, ErrRoleCommand},
		{[]string{"snapshot", "--trace", "leak"}, ErrRoleCommand},
		{[]string{"snapshot", "--screenshot=leak.html"}, ErrRoleCommand},
		{[]string{"press", "cmd+q", "--force"}, ErrRoleCommand},
		{[]string{"launch"}, ErrRoleCommand},
		{[]string{"launch", "-Mail"}, ErrRoleCommand},
		{[]string{"launch", "Mail", "--arg", "x"}, ErrRoleCommand},
		{[]string{"launch", "Mail", "--cdp", "9222"}, ErrRoleCommand},
		{[]string{"launch", "Mail", "--headed", "--headed"}, ErrRoleCommand},
		{[]string{"activate-app", "Mail\" to do shell script \"x"}, ErrRoleCommand},
		{[]string{"activate-app"}, ErrRoleCommand},
		{[]string{"type", "not-a-ref", "text"}, ErrRoleCommand},
		{[]string{"type", "@s1:e1"}, ErrRoleCommand},
		{[]string{"type", "@s1:e1", strings.Repeat("x", maxRoleText+1)}, ErrRoleCommand},
		{[]string{"clipboard-set"}, ErrRoleCommand},
		{[]string{"open-url", "file:///etc/passwd"}, ErrRoleURL},
		{[]string{"open-url", "javascript:alert(1)"}, ErrRoleURL},
		{[]string{"open-url", "https://x.com/a b"}, ErrRoleURL},
		{[]string{"open-url", "https://" + strings.Repeat("a", 2048)}, ErrRoleURL},
		{[]string{"open-url", "https://x.com", "extra"}, ErrRoleURL},
		{[]string{"open-url", "x-apple.systempreferences:com.apple.preference.security?Privacy_FullDisk"}, ErrRoleURL},
		{[]string{"open-url", "x-apple.systempreferences:com.apple.preference.users"}, ErrRoleURL},
		{[]string{"open-url", "file:///System/Applications/System%20Settings.app"}, ErrRoleURL},
	} {
		err := RunRole(t.Context(), "/nonexistent/agent-desktop", tc.args, nil, nil, io.Discard, io.Discard)
		if !errors.Is(err, tc.want) {
			t.Errorf("%q: got %v, want %v", tc.args, err, tc.want)
		}
	}
}

// Physical input, keys and the clipboard are in the range: they reach agent-desktop (here a missing binary, so the run itself fails).
func TestRoleRangeAdmitsInputCommands(t *testing.T) {
	for _, args := range [][]string{
		{"mouse-click", "--xy", "640,212", "--headed"},
		{"press", "cmd+v", "--app", "Mail"},
		{"press", "return", "--app", "Safari"},
		{"clipboard-set", "Андреа"},
		{"hover", "--xy", "10,10", "--headed"},
		{"launch", "Mail", "--activate"},
		{"launch", "Mail", "--activate", "--headed"},
		{"focus-window", "--app", "Mail", "--headed"},
		{"list-displays"},
	} {
		err := RunRole(t.Context(), "/nonexistent/agent-desktop", args, nil, nil, io.Discard, io.Discard)
		if errors.Is(err, ErrRoleCommand) || errors.Is(err, ErrRoleURL) {
			t.Errorf("%q was refused by the role range: %v", args, err)
		}
	}
}

// The signed desktop_image wrapper keeps its one screenshot shape; any other screenshot stays outside the range (E2).
func TestRoleWindowCaptureKeepsOnlyTheSignedShape(t *testing.T) {
	tmp := filepath.Clean(os.TempDir())
	capture := filepath.Join(tmp, "cv-Ab12Cd", "capture.png")
	if !roleWindowCapture([]string{"screenshot", "--window-id", "w-42", capture}) {
		t.Fatal("the signed window capture was refused")
	}
	for _, args := range [][]string{
		{"screenshot", "--window-id", "w-42"},
		{"screenshot", "--window-id", "w-42", "/Users/owner/Desktop/capture.png"},
		{"screenshot", "--window-id", "w-42", tmp + "/cv-Ab12Cd/../cv-Ab12Cd/capture.png"},
		{"screenshot", "--window-id", "w-42", filepath.Join(tmp, "other", "capture.png")},
		{"screenshot", "--window-id", "w-42", filepath.Join(tmp, "cv-Ab12Cd", "leak.png")},
		{"screenshot", "--window-id", "w-42", filepath.Join(tmp, "x", "cv-Ab12Cd", "capture.png")},
		{"screenshot", "--window-id", "all", capture},
		{"screenshot", "--screen", "w-42", capture},
		{"screenshot", "--window-id", "w-42", capture, "--force"},
	} {
		if roleWindowCapture(args) {
			t.Errorf("%q passed as the signed capture", args)
		}
	}
}

// A refusal only the owner can lift comes back with what to offer the owner and what to open after they agreed (D-187 item 7).
func TestRoleRemedyNamesTheOwnersFix(t *testing.T) {
	empty := string(withRoleRemedy([]string{"list-windows", "--app", "Mail"}, []byte(`{"version":"2.7","ok":true,"command":"list-windows","data":[]}`)))
	if strings.Contains(empty, "offer") || !strings.Contains(empty, `"do":["activate-app","Mail"]`) {
		t.Fatalf("no Automation remedy for a running app without windows: %s", empty)
	}
	denied := string(withRoleRemedy([]string{"launch", "Mail", "--activate"}, []byte(`{"ok":false,"command":"launch","error":{"code":"POLICY_DENIED"}}`)))
	if !strings.Contains(denied, `"launch","Mail","--activate","--headed"`) {
		t.Fatalf("no headed remedy for a refused raise: %s", denied)
	}
	refused := string(withRoleRemedy([]string{"activate-app", "Mail"}, []byte(`{"ok":false,"command":"activate-app","error":{"code":"ACTIVATE_FAILED"}}`)))
	if !strings.Contains(refused, automationPane) || !strings.Contains(refused, "Разрешить автоматизацию") {
		t.Fatalf("no Automation remedy when macOS refused to bring the app: %s", refused)
	}
	listed := `{"ok":true,"command":"list-windows","data":[{"id":"w-1"}]}`
	if got := string(withRoleRemedy([]string{"list-windows", "--app", "Mail"}, []byte(listed))); got != listed {
		t.Fatalf("a visible window got a remedy: %s", got)
	}
}
