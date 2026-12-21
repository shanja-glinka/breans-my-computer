package worksession

import "golang.org/x/sys/unix"

// discardInput drops what the terminal of fd received but nobody read yet
// (tcflush TCIFLUSH); an fd that is not a terminal is left alone.
func discardInput(fd int) error { return unix.IoctlSetInt(fd, unix.TCFLSH, unix.TCIFLUSH) }
