//go:build linux

package workapi

import (
	"fmt"
	"net"

	"golang.org/x/sys/unix"
)

// peerCredSupported tells the server that the platform can read the uid of a socket peer.
const peerCredSupported = true

// peerUID reads the uid of the peer of a Unix socket with SO_PEERCRED.
func peerUID(conn *net.UnixConn) (uint32, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return 0, fmt.Errorf("peer credentials: %w", err)
	}
	var cred *unix.Ucred
	var credErr error
	if err := raw.Control(func(fd uintptr) {
		// A file descriptor fits in int on every supported platform.
		cred, credErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil {
		return 0, fmt.Errorf("peer credentials: %w", err)
	}
	if credErr != nil {
		return 0, fmt.Errorf("peer credentials: %w", credErr)
	}
	return cred.Uid, nil
}
