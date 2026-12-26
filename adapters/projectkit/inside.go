package projectkit

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"runtime"
	"strconv"
	"syscall"
	"time"
)

// beganFile is the file of the program inside the guard that is told when the guard stands and the command starts: without that word
// nothing has run.
const beganFile = 3

// The questions of a probe: about the guard of a run and about the one of an installation.
const (
	probeRun     = "--probe-run"
	probeInstall = "--probe-install"
)

// Inside is "workcore project inside": the first program behind the guard. It starts the command that follows "--", or, with the
// word of a probe and the path of a file outside the copy, tries what the guard must refuse. No agent and no person calls it.
func Inside(args []string, stderr io.Writer) int {
	switch {
	case len(args) > 1 && args[0] == "--":
		return enter(args[1:], stderr)
	case len(args) == 2 && (args[0] == probeRun || args[0] == probeInstall):
		if err := tryFence(args[1], args[0] == probeInstall); err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return 1
		}
		return 0
	}
	_, _ = fmt.Fprintln(stderr, "workcore project inside: called by the program itself only")
	return 2
}

// nowhere is an address of the documentation (RFC 5737): nobody answers there.
const nowhere = "192.0.2.1:9"

func tryFence(beside string, install bool) error {
	// On macOS the network inside is the one of this computer: a run has only it, an installation all but it.
	shared := runtime.GOOS == "darwin"
	if _, err := os.ReadFile(beside); err == nil { //nolint:gosec // the file the kit made for this question
		return errors.New("a file beside the copy is read")
	}
	if err := os.WriteFile(beside, nil, 0o600); err == nil { //nolint:gosec // the same file
		return errors.New("a file beside the copy is written")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var d net.Dialer
	for _, network := range []string{"tcp", "udp"} {
		if install && shared {
			break
		}
		conn, err := d.DialContext(ctx, network, nowhere)
		if err == nil {
			_, err = conn.Write([]byte("x"))
			_ = conn.Close()
		}
		if !refused(err) {
			return fmt.Errorf("the network outside is open: %s: %w", network, err)
		}
	}
	for _, port := range closedPorts() {
		conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		if err == nil {
			_ = conn.Close()
		}
		// The guard refuses a port with nobody behind it all the same.
		if err == nil || shared && !refused(err) {
			return fmt.Errorf("a closed port of this computer is open: %d: %w", port, err)
		}
	}
	l, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("a server cannot listen: %w", err)
	}
	defer func() { _ = l.Close() }()
	conn, err := d.DialContext(ctx, "tcp", l.Addr().String())
	if install && shared {
		if err == nil {
			_ = conn.Close()
		}
		if !refused(err) {
			return errors.New("an installation reaches this computer")
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("a server of the project does not answer: %w", err)
	}
	return conn.Close()
}

// refused reports a connection the system did not let out; one that waits for an answer was let out.
func refused(err error) bool {
	for _, no := range []error{syscall.EPERM, syscall.EACCES, syscall.ENETUNREACH, syscall.EHOSTUNREACH} {
		if errors.Is(err, no) {
			return true
		}
	}
	return false
}

// began tells the kit that the guard stands, and lets go of the file, so the command does not hold it.
func began() error {
	f := os.NewFile(beganFile, "began")
	if f == nil {
		return os.ErrInvalid
	}
	_, err := f.Write([]byte{1})
	return errors.Join(err, f.Close())
}

// join carries the bytes between two connections until both sides are done.
func join(a, b net.Conn) {
	defer func() { _ = a.Close(); _ = b.Close() }()
	done := make(chan struct{})
	half := func(to, from net.Conn) {
		_, _ = io.Copy(to, from)
		if c, ok := to.(interface{ CloseWrite() error }); ok {
			_ = c.CloseWrite()
		}
	}
	go func() { defer close(done); half(a, b) }()
	half(b, a)
	<-done
}
