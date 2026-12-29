// Package speechv1 is the machine contract of dictation (D-225 items 1 and 2): a computer that can turn speech into text asks for the
// recordings waiting for it, reads one and answers with its text. The host speaks to Orchestrator, which names the host and its owner
// from its own records and relays the call to Core. Asking is the announcement: a computer that does not ask is not there.
package speechv1

import (
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

// RouteClass is the class of the Orchestrator→Core routes.
const RouteClass = "speech"

// The routes of Core.
const (
	PollPath      = wire.MachinePathPrefix + "speech:poll"
	RecordingPath = wire.MachinePathPrefix + "speech:recording"
	AnswerPath    = wire.MachinePathPrefix + "speech:answer"
)

// The route patterns of Orchestrator for hosts.
const (
	HostPollRoute      = wire.MachinePathPrefix + "hosts/{host}/speech:poll"
	HostRecordingRoute = wire.MachinePathPrefix + "hosts/{host}/speech:recording"
	HostAnswerRoute    = wire.MachinePathPrefix + "hosts/{host}/speech:answer"
)

// HostPath returns the address of the verb ("poll", "recording" or "answer") for hostID.
func HostPath(hostID, verb string) string {
	return fmt.Sprintf(wire.MachinePathPrefix+"hosts/%s/speech:%s", hostID, verb)
}

// Bounds of the contract.
const (
	// MaxWaitMs is the longest a poll is held.
	MaxWaitMs = 20_000
	// MaxRecordingBytes bounds a recording: five minutes of 16 kHz mono 16-bit sound and its header.
	MaxRecordingBytes = 5*60*16000*2 + 64<<10
	// MaxTextBytes bounds the text of one recording.
	MaxTextBytes = 64 << 10
)

// What a computer says of its recogniser.
const (
	// StateMissing is a computer that installs the recogniser when it is first needed.
	StateMissing = "missing"
	// StatePreparing is a computer that installs it now.
	StatePreparing = "preparing"
	// StateReady is a computer that recognises at once.
	StateReady = "ready"
	// StateUnable is a computer whose installation failed; it tries again later.
	StateUnable = "unable"
)

// Why a computer could not recognise a recording it took.
const (
	// FailureTools is a recogniser that does not run there: another computer may do it.
	FailureTools = "tools"
	// FailureRecording is a recording that is not readable speech for any computer.
	FailureRecording = "recording"
)

// Kinds of a recording. Empty is a dictation: a computer released before D-270 knows no other.
const (
	// KindVoice is the shared text of a voice message; its holder may answer.
	KindVoice = "voice"
	// KindListen is the sound for one turn of an agent; no answer is accepted.
	KindListen = "listen"
)

// Lease names one recording a computer took.
type Lease struct {
	// ID is the dictation, or the media for the other kinds.
	ID string `json:"id"`
	// LeaseID is a uuid; for KindListen the signed token.
	LeaseID string `json:"leaseId"`
	Kind    string `json:"kind,omitempty"`
	// Basis and ExpiresAt (Unix milliseconds) are set for KindListen only, and the token signs both. Basis is the binding key of the
	// conversation message or "message:<id>" of a thread.
	Basis     string `json:"basis,omitempty"`
	ExpiresAt int64  `json:"expiresAt,omitempty"`
}

// RecordingContentType describes the recording route. A listen grant may
// return an ordinary sound file in its original container.
func (l Lease) RecordingContentType() string {
	if l.Kind == KindListen {
		return "application/octet-stream"
	}
	return "audio/wav"
}

// PollBody asks for a recording, or keeps the one in work.
type PollBody struct {
	// Voice tells that this program recognises voice messages.
	Voice bool `json:"voice,omitempty"`
	// Progress is how much of Working is done, from 0 to 1.
	Progress float64 `json:"progress,omitempty"`
	State    string  `json:"state"`
	Working  *Lease  `json:"working,omitempty"`
	WaitMs   int     `json:"waitMs"`
}

// HostPollRequest is PollBody from a host.
type HostPollRequest struct {
	wire.Header
	PollBody
}

// Host is the computer as Orchestrator knows it. An empty OwnerID is a server of the platform.
type Host struct {
	HostID  string `json:"hostId"`
	OwnerID string `json:"ownerId,omitempty"`
}

// PollRequest is PollBody relayed to Core.
type PollRequest struct {
	wire.Header
	Host Host     `json:"host"`
	Body PollBody `json:"body"`
}

// PollResponse answers a poll. Nothing set means that nothing happened while it was held.
type PollResponse struct {
	// Voice tells that Core serves voice messages: the host may offer transcribe_audio in Discussion.
	Voice bool `json:"voice,omitempty"`
	// MaxSeconds is the longest part of the recording to recognise; zero for a dictation.
	MaxSeconds int `json:"maxSeconds,omitempty"`
	wire.Header
	// Recording is a recording to recognise in Language.
	Recording *Lease `json:"recording,omitempty"`
	Language  string `json:"language,omitempty"`
	// Prepare asks the computer to install its recogniser: its owner dictates.
	Prepare bool `json:"prepare,omitempty"`
	// Stop tells that the recording in work is not wanted any more.
	Stop bool `json:"stop,omitempty"`
}

// HostRecordingRequest reads the sound of a taken recording.
type HostRecordingRequest struct {
	wire.Header
	Lease
}

// RecordingRequest is HostRecordingRequest relayed to Core.
type RecordingRequest struct {
	wire.Header
	Host  Host  `json:"host"`
	Lease Lease `json:"lease"`
}

// AnswerBody is the text of a recording, or why there is none. An empty text without a failure is silence.
type AnswerBody struct {
	Language    string `json:"language,omitempty"`    // up to 16 bytes
	Model       string `json:"model,omitempty"`       // up to 128 bytes
	ProcessedMs int    `json:"processedMs,omitempty"` // zero means not reported: the whole part that was given
	Lease
	Text    string `json:"text,omitempty"`
	Failure string `json:"failure,omitempty"`
}

// HostAnswerRequest is AnswerBody from a host.
type HostAnswerRequest struct {
	wire.Header
	AnswerBody
}

// AnswerRequest is AnswerBody relayed to Core.
type AnswerRequest struct {
	wire.Header
	Host Host       `json:"host"`
	Body AnswerBody `json:"body"`
}

// Ack is the answer without content.
type Ack struct{ wire.Header }

// FailureReleased gives a voice back unfinished: the turn was cancelled or refused. For KindVoice only.
const FailureReleased = "released"

// MaxVoiceTextBytes bounds the text of a voice message.
const MaxVoiceTextBytes = 32 << 10
