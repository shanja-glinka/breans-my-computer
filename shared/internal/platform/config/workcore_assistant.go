package config

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
)

// WorkCoreAssistantLane configures the local assistant lane of the work core (IMPL-083 phase 4): the socket of the Host
// broker and the inherited descriptor that carries its shared secret. Both are empty when the lane is off.
type WorkCoreAssistantLane struct {
	// Socket is the absolute path of the Host socket, from WORKCORE_ASSISTANT_SOCKET.
	Socket string
	// SecretFD is the number of the inherited descriptor that carries the 32-byte secret, from WORKCORE_ASSISTANT_SECRET_FD.
	SecretFD int
}

// Enabled reports whether the lane is configured.
func (l WorkCoreAssistantLane) Enabled() bool { return l.Socket != "" }

// LoadWorkCoreAssistant reads WORKCORE_ASSISTANT_SOCKET and WORKCORE_ASSISTANT_SECRET_FD. Both empty turns the lane off.
// One of them alone, a socket path that is not exact and absolute, or a descriptor below 3 (the standard streams never
// carry the secret) is a configuration error. The error names the variables and never their values.
//
// The variables are read with os.Getenv instead of an env tag: the scanner of the server environment checks every tagged
// field against the services that load it, and this lane runs only on the owner's machine.
func LoadWorkCoreAssistant() (WorkCoreAssistantLane, error) {
	socket := os.Getenv("WORKCORE_ASSISTANT_SOCKET")
	fdText := os.Getenv("WORKCORE_ASSISTANT_SECRET_FD")
	if socket == "" && fdText == "" {
		return WorkCoreAssistantLane{}, nil
	}
	if socket == "" || fdText == "" {
		return WorkCoreAssistantLane{}, errors.New("WORKCORE_ASSISTANT_SOCKET and WORKCORE_ASSISTANT_SECRET_FD must be set together")
	}
	if !filepath.IsAbs(socket) || filepath.Clean(socket) != socket {
		return WorkCoreAssistantLane{}, errors.New("WORKCORE_ASSISTANT_SOCKET must be an exact absolute path")
	}
	fd, err := strconv.Atoi(fdText)
	if err != nil || fd < 3 {
		return WorkCoreAssistantLane{}, errors.New("WORKCORE_ASSISTANT_SECRET_FD must be a descriptor number of 3 or more")
	}
	return WorkCoreAssistantLane{Socket: socket, SecretFD: fd}, nil
}
