//go:build !darwin && !linux

package workapi

import "net"

// peerCredSupported is false here: Listen refuses to start on a platform without a peer
// credential check, so no connection is ever accepted without one.
const peerCredSupported = false

// peerUID has no credential source on this platform; it always fails.
func peerUID(_ *net.UnixConn) (uint32, error) {
	return 0, errPeerUnsupported
}
