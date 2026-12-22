package meetings

import (
	"context"
	"errors"
	"time"
)

// ErrEngineUnavailable is returned by an [Engine] that cannot attend meetings or transcribe on this computer: the job is
// refused with [ReasonEngineUnavailable].
var ErrEngineUnavailable = errors.New("meetings: this build has no meeting engine")

// ErrToolsMissing is returned by an [Engine] whose programs are not installed: the job is refused with [ReasonToolsMissing].
var ErrToolsMissing = errors.New("meetings: the programs of the meetings are not installed")

// Engine attends meetings and transcribes recordings. Both calls block until the job is over; they return when ctx ends and
// leave nothing running.
type Engine interface {
	// Meeting joins the meeting of r, reports to s and leaves on [ControlLeave] from c.
	Meeting(ctx context.Context, r MeetingRequest, c <-chan Control, s Sink) error
	// Transcribe turns the recording of r into utterances reported to s.
	Transcribe(ctx context.Context, r FileRequest, s Sink) error
}

// MeetingRequest is what the engine is told about the meeting to attend.
type MeetingRequest struct {
	JobID int
	// Platform and Link are the canonical form of the owner's link; Link may carry the meeting password.
	Platform, Link string
	// BotName is the name the participants see.
	BotName string
	// AudioDir is the private directory of the sound not recognised yet; it is removed when the job ends.
	AudioDir string
	// Origin is what the times of the utterances count from on a return to an interrupted meeting; zero is the moment of
	// entering.
	Origin time.Time
}

// FileRequest is what the engine is told about the recording to transcribe.
type FileRequest struct {
	JobID int
	// Path is the private copy of the recording.
	Path string
	// AudioDir is the private directory of the decoded sound; it is removed when the job ends.
	AudioDir string
}

// Control is a command of the owner to a running meeting.
type Control string

// ControlLeave asks the engine to leave the meeting and finish the transcript.
const ControlLeave Control = "leave"

// Phase is where a meeting is, as the engine reports it.
type Phase string

// The phases of a meeting.
const (
	PhaseJoining     Phase = "joining"
	PhaseWaitingRoom Phase = "waiting_room"
	PhaseInMeeting   Phase = "in_meeting"
	PhaseEnded       Phase = "ended"
	PhaseRefused     Phase = "refused"
)

// Sink takes what the engine observes. It is safe for concurrent use. An error means the observation was not kept and the
// engine should stop.
type Sink interface {
	// Phase reports a change of phase; reason is one of the Reason constants for [PhaseEnded] and [PhaseRefused].
	Phase(p Phase, reason string) error
	// Participants reports the names of the participants other than the bot.
	Participants(names []string) error
	// Utterance keeps one piece of recognised speech or one message of the chat.
	Utterance(u Utterance) error
	// Trouble reports what keeps the transcript from being whole: one of the Trouble constants.
	Trouble(code string) error
}

// The troubles of a meeting the bot stays in.
const (
	TroubleRecognition = "recognition_failed"
	TroubleNoSound     = "no_sound_capture"
	TroubleChat        = "chat_unavailable"
)
