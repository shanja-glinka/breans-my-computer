// Package desktopopen opens a folder or a page with the means of the system of this computer (IMPL-122, D-224 item 6). The caller decides what may be
// opened; this package takes an absolute path and nothing else.
package desktopopen

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"
)

// openTimeout bounds the program that hands the path to the desktop; it ends as soon as the desktop took it.
const openTimeout = 15 * time.Second

// ErrUnavailable reports a computer with nothing to open a folder with.
var ErrUnavailable = errors.New("desktopopen: no desktop")

// Opener opens paths on the desktop of this computer.
type Opener struct{ goos string }

// New returns the opener of this computer.
func New() Opener { return Opener{goos: runtime.GOOS} }

// Open shows the folder in the file manager, or opens the file with the program the owner reads such files with. path is absolute, so it is never
// read as an option.
func (o Opener) Open(ctx context.Context, path string) error {
	if !filepath.IsAbs(path) {
		return errors.New("desktopopen: the path is not absolute")
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, openTimeout)
	defer cancel()
	name, args, err := o.command(path, info.IsDir())
	if err != nil {
		return err
	}
	if err := exec.CommandContext(ctx, name, args...).Run(); err != nil { //nolint:gosec // no shell; a fixed program and one absolute path
		return errors.Join(ErrUnavailable, err)
	}
	return nil
}

func (o Opener) command(path string, dir bool) (program string, args []string, err error) {
	switch {
	case o.goos == "darwin" && dir:
		// Finder itself: a folder whose name ends in .app would otherwise be started as a program.
		return "/usr/bin/open", []string{"-a", "Finder", path}, nil
	case o.goos == "darwin":
		return "/usr/bin/open", []string{path}, nil
	case o.goos == "linux":
		return "xdg-open", []string{path}, nil
	}
	return "", nil, ErrUnavailable
}
