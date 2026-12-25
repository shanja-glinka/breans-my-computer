// Package folderdialog opens the system folder dialog of the desktop of this computer (IMPL-070, D-127). It exists for macOS
// only: it asks the system program osascript to show "choose folder". Every other system, and a macOS without a desktop
// session for the user of the work core, answers that the dialog is unavailable, so the owner types the path or uses the
// terminal command instead. The picked path is returned to the caller and is neither logged nor kept.
package folderdialog

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"runtime"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// script is the whole program given to osascript. It carries no text of a person or of a path.
const script = `POSIX path of (choose folder with prompt "Choose the project folder")`

// readScript is the same dialog for a folder the personal assistant may read (D-223 item 6): the choice is the permission.
const readScript = `POSIX path of (choose folder with prompt "Choose a folder your Breans assistant may read. It changes nothing there.")`

// cancelMarker is what osascript prints to its error output when the person closes the dialog (error number -128).
const cancelMarker = "(-128)"

// The dialog has no time limit of its own: it ends only when the person picks a folder, closes it, or the computer cannot show
// it, or when the context of the caller ends (the process stops). A bound on the start of osascript cannot be told apart from
// a dialog that is open and waiting for a person, so there is no timer at all.

// Result is what a finished program printed and returned. A program that could not be started or was killed is reported as
// an error of Runner instead.
type Result struct {
	Stdout, Stderr string
	ExitCode       int
}

// Runner starts a program and waits for it. The real one uses os/exec; a test supplies its own, so no dialog is ever opened by a
// test.
type Runner interface {
	// Run starts name with args and returns its result. A non-zero exit is a Result, not an error; a program that cannot be
	// started, or that ctx ended, is an error.
	Run(ctx context.Context, name string, args ...string) (Result, error)
}

// Dialog is the folder dialog of this computer; it implements [workstate.FolderDialog].
type Dialog struct {
	goos string
	run  Runner
}

var _ workstate.FolderDialog = (*Dialog)(nil)

// New returns the dialog of the running system, which starts the real osascript on macOS.
func New() *Dialog { return &Dialog{goos: runtime.GOOS, run: execRunner{}} }

// NewWith returns a dialog for the named system and runner, for tests and for hosts that supply their own runner.
func NewWith(goos string, run Runner) *Dialog { return &Dialog{goos: goos, run: run} }

// Supported reports whether this system has a dialog to open, which is what the computer announces to Core.
func (d *Dialog) Supported() bool { return d.goos == "darwin" }

// Pick shows the dialog and returns the folder the person chose. The person closing the dialog is
// [workstate.ErrDialogCancelled]. The dialog stays open as long as the person needs: it is closed only when ctx ends, which
// is the process stopping, and that is reported as [workstate.ErrDialogUnavailable] with nobody left to read it. Any other
// failure, including a system that has no dialog, is [workstate.ErrDialogUnavailable]. Errors carry no path.
func (d *Dialog) Pick(ctx context.Context) (string, error) { return d.pick(ctx, script) }

// PickReadable shows the dialog that asks which folder the personal assistant may read; its results are those of [Dialog.Pick].
func (d *Dialog) PickReadable(ctx context.Context) (string, error) { return d.pick(ctx, readScript) }

func (d *Dialog) pick(ctx context.Context, script string) (string, error) {
	if !d.Supported() || d.run == nil {
		return "", workstate.ErrDialogUnavailable
	}
	res, err := d.run.Run(ctx, "osascript", "-e", script)
	if err != nil {
		return "", workstate.ErrDialogUnavailable
	}
	if res.ExitCode != 0 {
		if strings.Contains(res.Stderr, cancelMarker) {
			return "", workstate.ErrDialogCancelled
		}
		return "", workstate.ErrDialogUnavailable
	}
	path := strings.TrimSpace(res.Stdout)
	if path == "" || !strings.HasPrefix(path, "/") {
		return "", workstate.ErrDialogUnavailable
	}
	if len(path) > 1 {
		path = strings.TrimRight(path, "/")
	}
	return path, nil
}

// execRunner starts a program with os/exec.
type execRunner struct{}

// Run starts name with args and returns its output and exit status.
func (execRunner) Run(ctx context.Context, name string, args ...string) (Result, error) {
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // the only caller is Dialog.Pick, which passes the constant program osascript and the constant script of this package
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) && ctx.Err() == nil {
		return Result{Stdout: stdout.String(), Stderr: stderr.String(), ExitCode: exit.ExitCode()}, nil
	}
	if err != nil {
		return Result{}, err
	}
	return Result{Stdout: stdout.String(), Stderr: stderr.String()}, nil
}
