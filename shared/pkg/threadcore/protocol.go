package threadcore

import (
	"errors"
	"fmt"
)

// Protocol names the protocol a unit of work follows.
type Protocol string

// Protocols the core knows.
const (
	// ProtocolDiscussion is the round-based discussion protocol (D-39, D-40,
	// D-42).
	ProtocolDiscussion Protocol = "discussion"

	// ProtocolWork is the work protocol of the host runtime.
	ProtocolWork Protocol = "work"
)

// ErrUnknownProtocol reports a protocol name the core does not know.
var ErrUnknownProtocol = errors.New("unknown protocol")

// ParseProtocol converts a received or stored name into a Protocol and
// rejects every other value, the empty string included: an unknown protocol
// is never taken for discussion.
func ParseProtocol(raw string) (Protocol, error) {
	switch p := Protocol(raw); p {
	case ProtocolDiscussion, ProtocolWork:
		return p, nil
	default:
		return "", fmt.Errorf("%w: %q", ErrUnknownProtocol, raw)
	}
}
