//go:build !linux

package projectkit

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"syscall"
)

// enter becomes the command: its number, its exit code and its signals are the ones of the command itself.
func enter(argv []string, stderr io.Writer) int {
	program, err := exec.LookPath(argv[0])
	if err != nil {
		program = argv[0]
	}
	if err := began(); err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	err = syscall.Exec(program, argv, os.Environ()) //nolint:gosec // the command the kit chose
	_, _ = fmt.Fprintf(stderr, "%s: %v\n", argv[0], err)
	return 127
}
