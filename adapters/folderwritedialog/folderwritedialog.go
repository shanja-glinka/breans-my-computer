// Package folderwritedialog asks for write access on the owner's Mac.
package folderwritedialog

import (
	"context"
	"errors"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

// ErrUnavailable reports that the computer could not show the question or that it timed out.
var ErrUnavailable = errors.New("folderwritedialog: no answer")

const script = `on run argv
	set folderName to item 1 of argv
	set allowLabel to "Allow"
	set refuseLabel to "Not Now"
	set messageText to "Let the assistant change and create files in “" & folderName & "”? It can't delete, rename or move them. Every change can be undone for 30 days."
	if (user locale of (system info)) starts with "ru" then
		set allowLabel to "Разрешить"
		set refuseLabel to "Не сейчас"
		set messageText to "Разрешить ассистенту менять и создавать файлы в папке «" & folderName & "»? Удалять, переименовывать и перемещать он не сможет. Каждую правку можно вернуть 30 дней."
	end if
	activate
	set answer to display dialog messageText with title "Breans" buttons {allowLabel, refuseLabel} default button refuseLabel with icon caution giving up after 54
	if gave up of answer then error "nobody answered"
	if button returned of answer is allowLabel then return "allow"
	return "refuse"
end run`

// Runner runs the dialog script with separate arguments.
type Runner func(context.Context, string, ...string) (string, error)

// Dialog shows the confirmation on the local desktop.
type Dialog struct {
	goos string
	run  Runner
}

// New uses the desktop and runner of the current computer.
func New() Dialog { return NewWith(runtime.GOOS, run) }

// NewWith accepts a runner so tests can capture the arguments without showing a window.
func NewWith(goos string, runner Runner) Dialog { return Dialog{goos: goos, run: runner} }

// Ask presents a folder name and waits at most 55 seconds for the owner's choice.
func (d Dialog) Ask(ctx context.Context, name string) (bool, error) {
	if d.goos != "darwin" || d.run == nil {
		return false, ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 55*time.Second)
	defer cancel()
	out, err := d.run(ctx, "/usr/bin/osascript", "-e", script, "--", name)
	if err != nil {
		return false, errors.Join(ErrUnavailable, err)
	}
	switch strings.TrimSpace(out) {
	case "allow":
		return true, nil
	case "refuse":
		return false, nil
	default:
		return false, ErrUnavailable
	}
}

func run(ctx context.Context, program string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, program, args...).Output() //nolint:gosec // The executable and script are constants; the folder name is a script argument.
	return string(out), err
}
