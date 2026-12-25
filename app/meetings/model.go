package meetings

import (
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Kind of a job.
type Kind string

// The kinds of jobs.
const (
	KindMeeting Kind = "meeting"
	KindFile    Kind = "file"
)

// Status of a job.
type Status string

// The statuses of a job. A queued job waits for the work core to confirm it; an interrupted meeting may still be rejoined.
const (
	StatusQueued       Status = "queued"
	StatusAccepted     Status = "accepted"
	StatusJoining      Status = "joining"
	StatusWaitingRoom  Status = "waiting_room"
	StatusInMeeting    Status = "in_meeting"
	StatusTranscribing Status = "transcribing"
	StatusInterrupted  Status = "interrupted"
	StatusDone         Status = "done"
	StatusRefused      Status = "refused"
	StatusCancelled    Status = "cancelled"
	StatusFailed       Status = "failed"
)

// Terminal reports a status the job never leaves.
func (s Status) Terminal() bool {
	switch s {
	case StatusDone, StatusRefused, StatusCancelled, StatusFailed:
		return true
	case StatusQueued, StatusAccepted, StatusJoining, StatusWaitingRoom, StatusInMeeting, StatusTranscribing, StatusInterrupted:
		return false
	}
	return true // an unknown status of a newer build is never run
}

// The reasons a job ended or was refused.
const (
	ReasonNoCore            = "no_core"
	ReasonLimit             = "limit"
	ReasonNeedSignIn        = "need_signin"
	ReasonNotAdmitted       = "not_admitted"
	ReasonCaptcha           = "captcha"
	ReasonBadLink           = "bad_link"
	ReasonEnded             = "ended"
	ReasonAlone             = "alone"
	ReasonTimeLimit         = "time_limit"
	ReasonLeft              = "left"
	ReasonBlocked           = "blocked"
	ReasonTimeout           = "timeout"
	ReasonLayoutChanged     = "layout_changed"
	ReasonStopped           = "stopped_by_participant"
	ReasonRevoked           = "revoked"
	ReasonInterrupted       = "interrupted"
	ReasonToolsMissing      = "tools_missing"
	ReasonEngineUnavailable = "engine_unavailable"
	ReasonEngineFailed      = "engine_failed"
	// ReasonAnnouncementFailed ends a meeting under an account whose participants could not be told about the notes, and
	// ReasonProfileBusy refuses one whose account is in use by another meeting or a sign-in window.
	ReasonAnnouncementFailed = "announcement_failed"
	ReasonProfileBusy        = "busy"
)

// Request is the content of a job that never changes (request.json).
type Request struct {
	Version int    `json:"version"`
	ID      int    `json:"id"`
	Kind    Kind   `json:"kind"`
	Scope   string `json:"scope"`
	// Platform and Link are the canonical meeting link of a meeting job; Room names the meeting whatever the form of the link.
	Platform string `json:"platform,omitempty"`
	Link     string `json:"link,omitempty"`
	Room     string `json:"room,omitempty"`
	// BasisMessage, BasisAt and BasisSeq are the message of the owner the job was entered by; the time is zero where messages
	// have none, and the order is that of the messages of a Work.
	BasisMessage string    `json:"basisMessage,omitempty"`
	BasisAt      time.Time `json:"basisAt,omitzero"`
	BasisSeq     int64     `json:"basisSeq,omitzero"`
	BotName      string    `json:"botName,omitempty"`
	// Input is the name of the private copy of a recording in the job directory; InputName is how the owner's file was called.
	Input     string    `json:"input,omitempty"`
	InputName string    `json:"inputName,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	// AcceptBy is when the command stops waiting: the work core never takes the job after it.
	AcceptBy time.Time `json:"acceptBy"`
}

// State is the changing part of a job (state.json).
type State struct {
	Status       Status    `json:"status"`
	Reason       string    `json:"reason,omitempty"`
	Detail       string    `json:"detail,omitempty"`
	Participants []string  `json:"participants,omitempty"`
	Troubles     []string  `json:"troubles,omitempty"`
	Utterances   int       `json:"utterances,omitempty"`
	Attempts     int       `json:"attempts,omitempty"`
	JoinedAt     time.Time `json:"joinedAt,omitzero"`
	EndedAt      time.Time `json:"endedAt,omitzero"`
	// UpdatedAt is the last sign of life of the job: the running process touches it.
	UpdatedAt time.Time `json:"updatedAt"`
}

// Job is a request with its state.
type Job struct {
	Request Request
	State   State
}

// Utterance is one line of a transcript. Start and End are seconds from the start of the recording; a Chat line is a message
// of the meeting chat, a Gap line marks time the computer did not listen.
type Utterance struct {
	Start   float64 `json:"start"`
	End     float64 `json:"end"`
	Speaker string  `json:"speaker,omitempty"`
	Text    string  `json:"text"`
	Chat    bool    `json:"chat,omitempty"`
	Gap     bool    `json:"gap,omitempty"`
}

// Command is one line of control.jsonl.
type Command struct {
	Op string    `json:"op"`
	At time.Time `json:"at"`
}

// The commands of control.jsonl: the agent's leave and a participant's stop.
const (
	CommandLeave = "leave"
	CommandStop  = "stop"
)

// StopPhrase is what a participant writes into the chat to end the notes; the engine looks for the same words.
const StopPhrase = "стоп конспект"

// stopAsked reports the stop phrase in a short message, by the rule of the engine.
func stopAsked(text string) bool {
	words := strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	return len(words) <= 6 && strings.Contains(" "+strings.Join(words, " ")+" ", " "+StopPhrase+" ")
}

const (
	maxNameRunes    = 80
	maxParticipants = 100
	// maxUtteranceBytes bounds one kept line: a longer piece of speech is split, so a page of a transcript always moves on.
	maxUtteranceBytes = 2000
	maxSpeechBytes    = 64 << 10
	maxDetailBytes    = 300
)

// clean drops from text what a terminal or a reader would act on: control characters and the marks that turn the direction of
// text; line breaks and tabs become spaces, so untrusted text never starts a line of the output.
func clean(s string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t' || r == '\r' || r == 0x85 || r == 0x2028 || r == 0x2029:
			return ' '
		case unicode.IsControl(r) || r == 0x061c || r == 0x200e || r == 0x200f || (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069):
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, "\uFFFD")))
}

// CleanName is a name of a participant or of the bot: one line of at most 80 characters.
func CleanName(s string) string {
	s = clean(s)
	if utf8.RuneCountInString(s) > maxNameRunes {
		s = string([]rune(s)[:maxNameRunes])
	}
	return s
}

// cut is s shortened to at most n bytes on a rune boundary.
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// split cuts text into pieces of at most maxUtteranceBytes, at a space where there is one.
func split(text string) []string {
	var out []string
	for len(text) > maxUtteranceBytes {
		head := cut(text, maxUtteranceBytes)
		if i := strings.LastIndexByte(head, ' '); i > maxUtteranceBytes/2 {
			head = head[:i]
		}
		out = append(out, head)
		text = strings.TrimSpace(text[len(head):])
	}
	if text != "" {
		out = append(out, text)
	}
	return out
}
