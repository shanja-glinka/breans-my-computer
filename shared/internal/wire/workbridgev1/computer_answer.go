package workbridgev1

import (
	"strings"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

// The answer to a request the lead of a work handed over to the agent of the owner's computer (D-241, D-155 item 7). Messenger, which keeps the
// request, tells Core how it ended; Core queues the command computer_answer for the computer of the work, whose local core gives it to the lead.
// It is data of a machine: no message of the owner and no right of theirs.
const (
	// ComputerAnswerPath is the route Messenger tells the end of a request on, repeated until Core answers.
	ComputerAnswerPath = wire.MachinePathPrefix + "work:computer-answer"
	// OpComputerAnswer brings the lead of a work what became of its request to the computer. Only Core sends it, never the owner's site, and only
	// to a computer that announces CapabilityWorkComputerAnswerV1.
	OpComputerAnswer = "computer_answer"
	// CapabilityWorkComputerAnswerV1 is announced by a computer whose work core takes OpComputerAnswer. For any other computer the command waits
	// as the head of its work: an older core would refuse the unknown operation for good.
	CapabilityWorkComputerAnswerV1 = "work_computer_answer_v1"
	// ComputerAnswerIDPrefix starts the ids of these commands; the id of the request follows, so a repeated answer is the same command.
	ComputerAnswerIDPrefix = "computer-answer:"
)

// ComputerAnswerDone and the other states describe the progress the lead may see.
const (
	ComputerAnswerDone            = "done"
	ComputerAnswerEnded           = "ended"
	ComputerAnswerFailed          = "failed"
	ComputerAnswerDeclined        = "declined"
	ComputerAnswerCancelled       = "cancelled"
	ComputerAnswerNotDelivered    = "not_delivered"
	ComputerAnswerFilesWaiting    = "files_waiting"
	ComputerAnswerFilesApplied    = "files_applied"
	ComputerAnswerFilesDismissed  = "files_dismissed"
	ComputerAnswerFilesExpired    = "files_expired"
	ComputerAnswerFilesIncomplete = "files_incomplete"
)

// Bounds of the words of an answer, in bytes; Messenger bounds them in characters below these.
const (
	maxComputerTitleBytes  = 512
	maxComputerAnswerBytes = 2 << 10
)

// ComputerAnswerArgs are the arguments of OpComputerAnswer. ItemID and ParticipantID name the task and the participant that asked, when Core knew
// them; the answer goes to the present lead in any case. Answer is the short word of the computer's agent, absent when the owner did not let it out
// of the private chat.
type ComputerAnswerArgs struct {
	HandoffID     string `json:"handoffId"`
	ItemID        string `json:"itemId,omitempty"`
	ParticipantID string `json:"participantId,omitempty"`
	State         string `json:"state"`
	Title         string `json:"title"`
	Answer        string `json:"answer,omitempty"`
}

// Valid reports whether the answer names a request, a known state and words within their bounds.
func (a ComputerAnswerArgs) Valid() bool {
	switch a.State {
	case ComputerAnswerFilesWaiting:
		if a.Answer != "" {
			return false
		}
	case ComputerAnswerFilesApplied, ComputerAnswerFilesDismissed, ComputerAnswerFilesExpired, ComputerAnswerFilesIncomplete:
	case ComputerAnswerDone, ComputerAnswerEnded, ComputerAnswerFailed, ComputerAnswerDeclined, ComputerAnswerCancelled, ComputerAnswerNotDelivered:
	default:
		return false
	}
	for _, s := range []string{a.HandoffID, a.ItemID, a.ParticipantID, a.Title, a.Answer} {
		if !utf8.ValidString(s) || strings.ContainsRune(s, 0) {
			return false
		}
	}
	return a.HandoffID != "" && len(a.HandoffID) <= MaxCommandIDBytes-len(ComputerAnswerIDPrefix) && len(a.CommandID()) <= MaxCommandIDBytes &&
		len(a.ItemID) <= MaxIDBytes && len(a.ParticipantID) <= MaxIDBytes &&
		strings.TrimSpace(a.Title) != "" && len(a.Title) <= maxComputerTitleBytes && len(a.Answer) <= maxComputerAnswerBytes
}

// CommandID is the id of the command that carries the answer.
func (a ComputerAnswerArgs) CommandID() string {
	if a.State == ComputerAnswerFilesWaiting {
		return ComputerAnswerIDPrefix + "waiting:" + a.HandoffID
	}
	return ComputerAnswerIDPrefix + a.HandoffID
}

// ComputerAnswerRequest is the request of ComputerAnswerPath.
type ComputerAnswerRequest struct {
	wire.Header
	OwnerID string             `json:"ownerId"`
	WorkID  string             `json:"workId"`
	Answer  ComputerAnswerArgs `json:"answer"`
}

// ComputerAnswerResponse says that Core keeps the answer, or that there is no such work to tell it to any more; neither is asked again.
type ComputerAnswerResponse struct {
	wire.Header
}
