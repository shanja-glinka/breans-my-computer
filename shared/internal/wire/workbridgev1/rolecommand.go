package workbridgev1

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

const (
	// HostRoleCommandPathFormat is the route the computer signs for a command check.
	HostRoleCommandPathFormat = wire.MachinePathPrefix + "hosts/%s/work:role-command"
	// RoleCommandPath is the route Orchestrator forwards the check to Core on.
	RoleCommandPath = wire.MachinePathPrefix + "work:role-command"
	// RoleCommandAllowed means the command may run.
	RoleCommandAllowed = "allowed"
	// RoleCommandPending means a decision or a matching command is missing.
	RoleCommandPending = "pending"
	// RoleCommandRefused means the owner declined the command.
	RoleCommandRefused = "refused"
)

// RoleCommandBody identifies a command of a role in the registered Work.
type RoleCommandBody struct {
	WorkID  string `json:"workId"`
	RoleKey string `json:"roleKey"`
	Digest  string `json:"digest"`
}

// Valid reports whether the request contains a full fingerprint and bounded identifiers.
func (b RoleCommandBody) Valid() bool {
	return b.WorkID != "" && len(b.WorkID) <= MaxIDBytes && b.RoleKey != "" && len(b.RoleKey) <= MaxRoleKeyBytes &&
		ValidRoleCommandDigest(b.Digest)
}

// ValidRoleCommandDigest reports whether a digest is a full lower-case SHA-256 fingerprint.
func ValidRoleCommandDigest(digest string) bool {
	return len(digest) == 64 && strings.Trim(digest, "0123456789abcdef") == ""
}

// HostRoleCommandRequest carries the command check on the verified host route.
type HostRoleCommandRequest struct {
	wire.Header
	RoleCommandBody
}

// RoleCommandRequest carries the command check with Orchestrator's verified authority.
type RoleCommandRequest struct {
	wire.Header
	Authority Authority       `json:"authority"`
	Body      RoleCommandBody `json:"body"`
}

// RoleCommandResponse carries the current classification and consent for one command.
type RoleCommandResponse struct {
	wire.Header
	Foreign  bool   `json:"foreign"`
	Decision string `json:"decision"`
}

// Valid reports whether the response carries a recognized decision.
func (r RoleCommandResponse) Valid() bool {
	switch r.Decision {
	case RoleCommandAllowed:
		return true
	case RoleCommandPending, RoleCommandRefused:
		return r.Foreign
	default:
		return false
	}
}

// UnmarshalJSON requires the foreign flag explicitly so an incomplete response cannot confirm trusted provenance.
func (r *RoleCommandResponse) UnmarshalJSON(raw []byte) error {
	type response RoleCommandResponse
	var decoded struct {
		response
		Foreign *bool `json:"foreign"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return err
	}
	if decoded.Foreign == nil {
		return errors.New("role command response has no foreign flag")
	}
	*r = RoleCommandResponse(decoded.response)
	r.Foreign = *decoded.Foreign
	return nil
}
