package meetingengine

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/webpage"
)

var (
	// ErrNoDisplay reports a computer without a graphical session: there is nowhere to show the sign-in window.
	ErrNoDisplay = errors.New("meetingengine: there is no graphical session to show a window in")
	// ErrNoSignIn reports a platform that has no sign-in page of its own.
	ErrNoSignIn = errors.New("meetingengine: this platform has no sign-in page")
	// ErrProfileBusy reports that the profile is in use by a meeting or an open sign-in window.
	ErrProfileBusy = errors.New("meetingengine: the sign-in profile is busy")
)

// SignInTools is the installed full browser. It shows the sign-in window and attends the meetings of a signed-in profile.
type SignInTools struct {
	Dir    string
	Target string
	// Session is the environment of the graphical session on Linux (DISPLAY, WAYLAND_DISPLAY, XDG_RUNTIME_DIR,
	// XAUTHORITY, DBUS_SESSION_BUS_ADDRESS), filled by the caller from its configuration; nothing else of it is used.
	// macOS needs none.
	Session []string
}

// signInPrograms is the browser itself inside the toolset, by target.
func signInProgram(target string) string {
	if strings.HasPrefix(target, "darwin-") {
		return "browser/" + app + "/MacOS/Google Chrome for Testing"
	}
	return "browser/chrome"
}

// Browser is the path of the full browser, checked with all of its programs and libraries against their pins.
func (t SignInTools) Browser() (string, error) {
	archives, _ := SignInPins(t.Target)
	return webpage.CheckPrograms(t.Dir, archives, signInProgram(t.Target), "browser/")
}

// LocateSignIn returns the installed full browser of [SignInToolsetVersion] under root, or [ErrNotInstalled].
func LocateSignIn(root string) (SignInTools, error) {
	target := webpage.Target()
	if _, ok := SignInPins(target); !ok {
		return SignInTools{}, fmt.Errorf("%w: no sign-in browser for %s", ErrNotInstalled, target)
	}
	dir := filepath.Join(root, SignInToolsetVersion)
	if _, err := os.Stat(filepath.Join(dir, webpage.InstalledFile)); err != nil {
		return SignInTools{}, fmt.Errorf("%w: %s", ErrNotInstalled, SignInToolsetVersion)
	}
	return SignInTools{Dir: dir, Target: target}, nil
}

// EnsureSignIn installs the full browser under root when it is missing. It is for the owner's explicit wish to sign in:
// [Ensure] never downloads it.
func EnsureSignIn(ctx context.Context, root string, client *http.Client, progress webpage.Progress) (SignInTools, error) {
	if t, err := LocateSignIn(root); err == nil {
		return t, nil
	}
	target := webpage.Target()
	archives, ok := SignInPins(target)
	if !ok {
		return SignInTools{}, fmt.Errorf("%w: no sign-in browser for %s", ErrNotInstalled, target)
	}
	dir, err := webpage.Install(ctx, webpage.Set{Root: root, Version: SignInToolsetVersion, Title: "Браузер для входа", Target: target, Archives: archives}, client, progress)
	if err != nil {
		return SignInTools{}, err
	}
	return SignInTools{Dir: dir, Target: target}, nil
}

// signInPage is where a person signs in to a platform.
func signInPage(p Platform) (string, error) {
	switch p {
	case Telemost:
		return "https://passport.yandex.ru/auth?retpath=https%3A%2F%2Ftelemost.yandex.ru%2F", nil
	case Meet:
		return "https://accounts.google.com/ServiceLogin?continue=https%3A%2F%2Fmeet.google.com%2F", nil
	case Zoom:
		return "https://zoom.us/signin", nil
	case Teams:
		return "https://teams.microsoft.com/", nil
	case Jitsi:
	}
	return "", ErrNoSignIn
}

// SignIn opens a visible window of the full browser on the sign-in page of p, with the profile of profileDir (made with
// mode 0700 when missing), and waits until the owner closes it; the end of ctx closes it. Nothing drives this window: it
// has no DevTools and no switches of automation, and nothing of the profile is read, copied or written elsewhere.
func SignIn(ctx context.Context, tools SignInTools, p Platform, profileDir string) error {
	page, err := signInPage(p)
	if err != nil {
		return err
	}
	var session []string
	if runtime.GOOS == "linux" {
		if session, err = graphicalSession(tools.Session); err != nil {
			return err
		}
	}
	program, err := tools.Browser()
	if err != nil {
		return err
	}
	return signInAt(ctx, program, page, profileDir, session)
}

// graphicalSession keeps of env what a window needs and requires a display.
func graphicalSession(env []string) ([]string, error) {
	var out []string
	display := false
	for _, v := range env {
		name, value, _ := strings.Cut(v, "=")
		switch name {
		case "DISPLAY", "WAYLAND_DISPLAY":
			display = display || value != ""
		case "XDG_RUNTIME_DIR", "XAUTHORITY", "DBUS_SESSION_BUS_ADDRESS":
		default:
			continue
		}
		out = append(out, v)
	}
	if !display {
		return nil, ErrNoDisplay
	}
	return out, nil
}

// windowArgs are the switches of the sign-in window: those that keep the profile readable by the meeting browser.
func windowArgs(profile string) []string {
	args := []string{
		"--user-data-dir=" + profile,
		"--no-first-run",
		"--no-default-browser-check",
		"--password-store=basic",
		"--use-mock-keychain",
		"--disable-breakpad",
		"--disable-crash-reporter",
		"--disable-component-update",
		"--disable-default-apps",
		"--disable-sync",
	}
	if runtime.GOOS == "linux" {
		args = append(args, "--ozone-platform-hint=auto")
	}
	return args
}

// signInAt runs the window; extra switches are for tests.
func signInAt(ctx context.Context, program, page, profileDir string, session []string, extra ...string) error {
	release, err := lockProfile(profileDir)
	if err != nil {
		return err
	}
	defer release()
	env, err := webpage.Environment(profileDir)
	if err != nil {
		return err
	}
	args := append(windowArgs(profileDir), extra...)
	cmd := webpage.GroupCommand(ctx, program, append(env, session...), append(args, page)...)
	webpage.CloseGently(cmd)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("meetingengine: the browser did not start: %w", err)
	}
	exited := make(chan error, 1)
	go func() {
		err := cmd.Wait()
		_ = webpage.KillGroup(cmd)
		exited <- err
	}()
	var closed <-chan struct{}
	if runtime.GOOS == "darwin" {
		// On macOS an application lives on without windows: the closing of the last one has to be noticed.
		watch, stop := context.WithCancel(ctx)
		defer stop()
		closed = windowsClosed(watch, cmd.Process.Pid)
	}
	select {
	case err = <-exited:
	case <-closed:
		if ctx.Err() == nil {
			_ = cmd.Process.Signal(syscall.SIGTERM)
		}
		select {
		case err = <-exited:
		case <-time.After(10 * time.Second):
			_ = webpage.KillGroup(cmd)
			err = <-exited
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return fmt.Errorf("meetingengine: the sign-in window ended badly: %w", err)
	}
	return nil
}

// windowScript counts the windows of a process that are big enough to be a browser window; the menu bar and helper windows
// of macOS are smaller. Sizes and owners are readable without any permission of the owner; titles and content are not read.
const windowScript = `ObjC.import('CoreGraphics');
function run(argv) {
  const pid = Number(argv[0]);
  const list = ObjC.deepUnwrap(ObjC.castRefToObject($.CGWindowListCopyWindowInfo($.kCGWindowListOptionAll, $.kCGNullWindowID)));
  return String(list.filter((w) => w.kCGWindowOwnerPID === pid && w.kCGWindowLayer === 0 &&
    w.kCGWindowBounds.Width >= 200 && w.kCGWindowBounds.Height >= 100).length);
}`

// windowsClosed is closed when the process had windows and has had none for a few seconds. When the windows cannot be
// counted it stays open: the owner then quits the browser.
func windowsClosed(ctx context.Context, pid int) <-chan struct{} {
	closed := make(chan struct{})
	go func() {
		seen, gone := false, 0
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
			n, err := countWindows(ctx, pid)
			switch {
			case err != nil:
				gone = 0
			case n > 0:
				seen, gone = true, 0
			case seen:
				gone++
			}
			if gone >= 3 {
				close(closed)
				return
			}
		}
	}()
	return closed
}

func countWindows(ctx context.Context, pid int) (int, error) {
	ctx, done := context.WithTimeout(ctx, 5*time.Second)
	defer done()
	cmd := exec.CommandContext(ctx, "/usr/bin/osascript", "-l", "JavaScript", "-e", windowScript, strconv.Itoa(pid)) //nolint:gosec // a fixed system program and script; the argument is a number
	cmd.Env = []string{}
	out, err := cmd.Output()
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(string(out)))
}

// lockProfile makes the profile directory private and takes it for one user at a time: a meeting or a sign-in window.
func lockProfile(dir string) (func(), error) {
	if !filepath.IsAbs(dir) {
		return nil, errors.New("meetingengine: the profile directory must be an absolute path")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	st, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !st.IsDir() {
		return nil, errors.New("meetingengine: the profile is not a directory of its own")
	}
	if err := os.Chmod(dir, 0o700); err != nil { //nolint:gosec // a directory needs the search bit
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, ".breans.lock"), os.O_CREATE|os.O_RDWR, 0o600) //nolint:gosec // a lock file in the profile
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrProfileBusy
		}
		return nil, err
	}
	return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); _ = f.Close() }, nil
}
