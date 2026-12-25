package workapi

import (
	"errors"
	"fmt"
	"net"
)

// errForeignPeer reports a connection whose peer runs as another uid than the work core.
var errForeignPeer = errors.New("workapi: the peer is not the owner of the work core")

// errPeerUnsupported reports a platform whose socket peers have no credential check, so the
// work core refuses to start there.
var errPeerUnsupported = errors.New("workapi: peer credentials are not supported on this platform")

// errNotUnixConn reports a connection that is not a Unix socket connection.
var errNotUnixConn = errors.New("workapi: connection is not a unix socket")

// checkPeer refuses a connection whose peer uid is not own. The read of the peer uid is injected, so
// the decision is tested without a socket.
func checkPeer(own uint32, peer func() (uint32, error)) error {
	uid, err := peer()
	if err != nil {
		return fmt.Errorf("read peer credentials: %w", err)
	}
	if uid != own {
		return errForeignPeer
	}
	return nil
}

// peerUIDOf returns the uid of the process at the other end of conn.
func peerUIDOf(conn net.Conn) (uint32, error) {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return 0, errNotUnixConn
	}
	return peerUID(uc)
}
