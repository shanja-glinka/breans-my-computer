package worklocalbroker

import (
	"errors"
	"fmt"
	"net"
)

var (
	// errForeignPeer reports a connection whose peer runs as another uid than the owner of the lane.
	errForeignPeer = errors.New("worklocalbroker: the peer is not the owner of the local lane")
	// errPeerUnsupported reports a platform without peer credentials; Listen refuses to start there.
	errPeerUnsupported = errors.New("worklocalbroker: peer credentials are not supported on this platform")
	// errNotUnixConn reports a connection that is not a Unix socket connection.
	errNotUnixConn = errors.New("worklocalbroker: connection is not a unix socket")
)

// checkPeer refuses a connection whose peer uid is not own. The peer read is injected, so the decision is tested
// without a socket (IMPL-083 phase 4 §4.2: peer UID).
func checkPeer(own uint32, peer func() (uint32, error)) error {
	uid, err := peer()
	if err != nil {
		return fmt.Errorf("worklocalbroker: read peer credentials: %w", err)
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
