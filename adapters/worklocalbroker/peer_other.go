//go:build !darwin && !linux

package worklocalbroker

import (
	"io/fs"
	"net"
)

// peerCredSupported is false here: Listen refuses to start on a platform without a peer credential check.
const peerCredSupported = false

// peerUID has no credential source on this platform; it always fails.
func peerUID(_ *net.UnixConn) (uint32, error) {
	return 0, errPeerUnsupported
}

// fileOwner has no owner source on this platform, so Listen cannot verify a socket directory here.
func fileOwner(_ fs.FileInfo) (uint32, bool) {
	return 0, false
}
