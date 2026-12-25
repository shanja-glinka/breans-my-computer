// Package devicedialog asks the person at this computer whether a device may open full access to it (IMPL-125, D-227 item 5). It exists for
// macOS only: the system program osascript shows the window. Any other system, and a Mac without a desktop session, answers that the window
// is unavailable, and the person uses the command breans devices allow.
package devicedialog

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"runtime"
	"strings"
)

// ErrUnavailable means the window was not shown or nobody answered it.
var ErrUnavailable = errors.New("devicedialog: no answer")

// allowed is what the script prints for the button that allows.
const allowed = "allow"

// script is the whole program given to osascript. The name and the code come as arguments, never as a part of the program. The button that
// refuses is the default one, so Return pressed by accident allows nothing.
const script = `on run argv
	set deviceName to item 1 of argv
	set deviceCode to item 2 of argv
	set allowLabel to "Allow"
	set refuseLabel to "Don't Allow"
	set messageText to "The device “" & deviceName & "” asks for full access to this computer: a session of the assistant, the terminal and the screen." & return & return & "Code: " & deviceCode & return & return & "Allow only if you pressed the button on that device yourself and it shows the same code."
	if (user locale of (system info)) starts with "ru" then
		set allowLabel to "Разрешить"
		set refuseLabel to "Не разрешать"
		set messageText to "Устройство «" & deviceName & "» просит полный доступ к этому компьютеру: сеанс ассистента, терминал и экран." & return & return & "Код: " & deviceCode & return & return & "Разрешайте, только если вы сами нажали кнопку на этом устройстве и там показан тот же код."
	end if
	activate
	set answer to display dialog messageText with title "Breans" buttons {allowLabel, refuseLabel} default button refuseLabel with icon caution giving up after 290
	if gave up of answer then error "nobody answered"
	if button returned of answer is allowLabel then return "allow"
	return "refuse"
end run`

// Runner starts a program and returns what it printed; a program that failed is an error.
type Runner func(ctx context.Context, name string, args ...string) (string, error)

// Dialog is the window of this computer.
type Dialog struct {
	goos string
	run  Runner
}

// New returns the window of the running system.
func New() Dialog { return NewWith(runtime.GOOS, run) }

// NewWith returns a window for the named system and runner, for tests.
func NewWith(goos string, run Runner) Dialog { return Dialog{goos: goos, run: run} }

// Ask shows the window and returns the choice of the person.
func (d Dialog) Ask(ctx context.Context, name, code string) (bool, error) {
	if d.goos != "darwin" {
		return false, ErrUnavailable
	}
	if name == "" {
		name = "?"
	}
	out, err := d.run(ctx, "osascript", "-e", script, "--", name, code)
	if err != nil {
		return false, errors.Join(ErrUnavailable, err)
	}
	return strings.TrimSpace(out) == allowed, nil
}

func run(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // the only caller passes the constant program osascript and the constant script of this package
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	err := cmd.Run()
	return stdout.String(), err
}
