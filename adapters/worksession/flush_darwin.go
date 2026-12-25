package worksession

import "golang.org/x/sys/unix"

// discardInput drops what the terminal of fd received but nobody read yet
// (tcflush TCIFLUSH: TIOCFLUSH with FREAD on macOS); an fd that is not a
// terminal is left alone.
func discardInput(fd int) error { return unix.IoctlSetPointerInt(fd, unix.TIOCFLUSH, 1) }
