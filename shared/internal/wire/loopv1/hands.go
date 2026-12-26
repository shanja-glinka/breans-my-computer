package loopv1

import "time"

// CapabilityHands is the executor's ability to ask the host before each native computer call.
const CapabilityHands = "assistant_loop_hands_v1"

// HandsTurnMax bounds a running turn that can use the computer.
const HandsTurnMax = 60 * time.Minute

// These codes describe why the program refused a native call.
const (
	HandsTurnOver              = "turn_over"
	HandsUnknownTool           = "unknown_tool"
	HandsNotAsked              = "not_asked"
	HandsAccessClosed          = "access_closed"
	HandsStopping              = "stopping"
	HandsForeignText           = "foreign_text"
	HandsDeviceConsentRequired = "device_consent_required"
	HandsNotSaved              = "not_saved"
)

// These codes and [HandsAccessClosed] name why the program stopped a running turn. A terminal result of the turn's inputs carries one as its
// reason, whether or not the turn had used the computer, and such a turn is never repeated by itself.
const (
	HandsTurnLimit      = "turn_limit"
	HandsProgramUpdated = "program_updated"
	HandsGateLost       = "gate_lost"
)

// HandsOutcome reports the native computer access of a turn, independently of any text or Breans tool output.
type HandsOutcome struct {
	// Used reports whether at least one native computer call was allowed.
	Used bool `json:"used,omitempty"`
	// Refused is the last refusal code unless a later call was allowed.
	Refused string `json:"refused,omitempty"`
}
