package main

import (
	"context"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/personalupdate"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/personalrelease"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/personalfeed"
)

// buildTrustedKeys is the base64 of the trusted key file, set by release/build.sh with -ldflags: the release
// keys of trust/release-keys.json, or, only for the development stand, its dev key file, which replaces them.
// An empty value (a plain go build) leaves updates disabled.
//
//nolint:gochecknoglobals // set at link time by release/build.sh (-X main.buildTrustedKeys)
var buildTrustedKeys string

// personalActionMain runs one of the personal-program actions when the arguments name one (-action update, confirm,
// verify-install, verify-workcore, cli-copy or origin). It reports false when the arguments name none, so the worker runs as before.
func personalActionMain(args []string) (int, bool) {
	action, rest, ok := splitAction(args)
	if !ok {
		return 0, false
	}
	if action == clisupport.CodexDesktopAction || action == clisupport.CodexDesktopCatalogueAction {
		if len(rest) != 0 {
			return 2, true
		}
		return codexComputerUseAction(action == clisupport.CodexDesktopCatalogueAction, os.Stderr), true
	}
	return runPersonalAction(action, rest, os.Stdout, os.Stderr), true
}

// splitAction finds the -action flag, returns its value and the other arguments.
func splitAction(args []string) (action string, rest []string, ok bool) {
	for i, a := range args {
		switch {
		case (a == "-action" || a == "--action") && i+1 < len(args):
			return args[i+1], append(append([]string{}, args[:i]...), args[i+2:]...), true
		case strings.HasPrefix(a, "-action=") || strings.HasPrefix(a, "--action="):
			return a[strings.Index(a, "=")+1:], append(append([]string{}, args[:i]...), args[i+1:]...), true
		}
	}
	return "", nil, false
}

// say writes one line to w; a failed write to the terminal changes nothing about the action.
func say(w io.Writer, args ...any) {
	_, _ = fmt.Fprintln(w, args...)
}

// sayf writes formatted text to w; a failed write to the terminal changes nothing about the action.
func sayf(w io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(w, format, args...)
}

// runPersonalAction executes one action and returns the process exit code.
func runPersonalAction(action string, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("hostworker", flag.ContinueOnError)
	fs.SetOutput(stderr)
	home := fs.String("home", "", "the home directory of the program (default: the one that holds this executable)")
	feed := fs.String("feed", "", "verify-install: the directory with the downloaded feed")
	value := fs.String("value", "", "origin: the feed address")
	origin := fs.String("origin", "", "verify-install: the feed address the downloaded feed came from; the serial is compared with the highest serial of this origin (D-175)")
	guiLease := fs.Bool("gui-lease-v1", false, "internal inherited desktop lease")
	executor := fs.String("executor", "claude", "cli-copy: claude or codex")
	stateRoot := fs.String("state", "", "logins: the state root of this computer (HOST_STATE_ROOT)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if action == "passcode-reset" {
		return resetPersonalPasscode(context.Background(), stdout, stderr)
	}
	if action == "scope" {
		return printApprovedExecutors(context.Background(), stdout, stderr)
	}
	if action == "logins" {
		return loginsAction(fs.Args(), *stateRoot, stdout, stderr)
	}
	if action == "devices" {
		return devicesAction(fs.Args(), *stateRoot, stdout, stderr)
	}
	layout, err := resolveLayout(*home)
	if err != nil {
		say(stderr, "hostworker:", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	keys, err := builtinKeys()
	if err != nil {
		say(stderr, "hostworker:", err)
		return 1
	}
	if strings.HasPrefix(action, "desktop-") {
		return desktopAction(ctx, action, fs.Args(), layout, keys, *guiLease, stdout, stderr)
	}
	st := layout.State()
	switch action {
	case "cli-copy":
		started, err := runningVersion()
		if err != nil {
			say(stderr, "hostworker:", err)
			return 1
		}
		// The same installer as the background one: the download continues after a break and the mirror comes first (D-172, D-180).
		installer := newCLIInstaller(layout, keys, nil)
		installer.Source = func(source string) { say(stderr, "hostworker: CLI package source:", source) }
		r := installer.Execute(ctx, started, *executor)
		if r.Path == "" {
			say(stderr, r.Status.Reason)
			return 1
		}
		say(stdout, r.Path)
		return 0
	case "update":
		out, err := personalupdate.Updater{Layout: layout, Builtin: keys, Feed: httpFeed}.Execute(ctx, true)
		// The updater marks the owner's request under the state lock, so a live work session holds its switch for an hour, not
		// a day (IMPL-059 B15c); nothing is written here after the lock is released.
		return report(stdout, stderr, out, err)
	case "refresh-launcher":
		started, err := runningVersion()
		if err == nil {
			err = personalupdate.RefreshLauncher(ctx, layout, keys, started)
		}
		if err != nil {
			say(stderr, "hostworker:", err)
			return 1
		}
		return 0
	case "confirm":
		// A confirmation applies only to the release that runs this executable (IMPL-059 B15c).
		started, serr := runningVersion()
		if serr != nil {
			return report(stdout, stderr, personalupdate.Outcome{}, serr)
		}
		err := personalupdate.Confirmer{Layout: layout, Started: started}.Execute(ctx)
		return report(stdout, stderr, personalupdate.Outcome{Kind: personalupdate.OutcomeCurrent}, err)
	case "verify-install":
		if *feed == "" {
			say(stderr, "hostworker: verify-install needs -feed")
			return 2
		}
		out, err := personalupdate.Installer{Layout: layout, Builtin: keys, Origin: *origin}.Execute(ctx, *feed)
		return report(stdout, stderr, out, err)
	case "verify-workcore":
		// The work core of the release that runs this executable, checked against its signed release before the shell runs
		// it (breans workcore, IMPL-067 B5c); only the printed path is executed.
		started, serr := runningVersion()
		if serr != nil {
			say(stderr, "hostworker:", serr)
			return 1
		}
		path, verr := verifyWorkCore(layout, keys, started)
		if verr != nil {
			say(stderr, "hostworker:", verr)
			return 1
		}
		say(stdout, path)
		return 0
	case "origin":
		if err := st.SetOrigin(*value); err != nil {
			say(stderr, "hostworker:", err)
			return 1
		}
		return 0
	default:
		sayf(stderr, "hostworker: unknown action %q\n", action)
		return 2
	}
}

// httpFeed returns the HTTPS source of the origin; the transport is the only part of the update that touches the
// network, and it is the adapter, not the use case.
func httpFeed(origin string) (personalupdate.Source, error) {
	src, err := personalfeed.New(origin, nil)
	if err != nil {
		return nil, err
	}
	return src, nil
}

// report prints one outcome in the words the installer and the command line read, and returns the exit code.
func report(stdout, stderr io.Writer, out personalupdate.Outcome, err error) int {
	if err != nil {
		say(stderr, "hostworker:", err)
		if out.Kind == personalupdate.OutcomeDeferred {
			sayf(stderr, "hostworker: the same release is retried after %s\n", out.Until.UTC().Format(time.RFC3339))
		}
		return 1
	}
	name := ""
	if out.Label != "" {
		name = fmt.Sprintf("%s-%d", out.Label, out.Serial)
	}
	switch out.Kind {
	case personalupdate.OutcomeSwitched:
		say(stdout, "installed", name)
	case personalupdate.OutcomeRequested:
		say(stdout, "requested", name)
	case personalupdate.OutcomeDeferred:
		say(stdout, "deferred", name, out.Until.UTC().Format(time.RFC3339))
	case personalupdate.OutcomeDisabled:
		say(stdout, "disabled: no key is built into this program")
	default:
		say(stdout, out.Kind, name)
	}
	return 0
}

// resolveLayout returns the layout of the home directory. Without -home the home is the one that holds the running
// executable, which lives in versions/<label>-<serial>/.
func resolveLayout(home string) (personalupdate.Layout, error) {
	if home != "" {
		abs, err := filepath.Abs(home)
		if err != nil {
			return personalupdate.Layout{}, err
		}
		return personalupdate.Layout{Home: abs}, nil
	}
	exe, err := os.Executable()
	if err != nil {
		return personalupdate.Layout{}, fmt.Errorf("find the program: %w", err)
	}
	exe, err = filepath.EvalSymlinks(exe)
	if err != nil {
		return personalupdate.Layout{}, fmt.Errorf("find the program: %w", err)
	}
	versions := filepath.Dir(filepath.Dir(exe))
	if filepath.Base(versions) != "versions" {
		return personalupdate.Layout{}, errors.New("the program does not run from a version directory; pass -home")
	}
	return personalupdate.Layout{Home: filepath.Dir(versions)}, nil
}

// builtinKeys returns the trusted keys of this build; an empty build has none.
func builtinKeys() (personalrelease.KeySet, error) {
	if buildTrustedKeys == "" {
		return nil, nil
	}
	raw, err := base64.StdEncoding.DecodeString(buildTrustedKeys)
	if err != nil {
		return nil, fmt.Errorf("build keys are not base64: %w", err)
	}
	keys, err := personalrelease.ParseKeySet(raw)
	if err != nil {
		return nil, fmt.Errorf("build keys: %w", err)
	}
	return keys, nil
}
