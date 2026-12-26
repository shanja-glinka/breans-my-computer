package orchv1

import (
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/meetingv1"
)

// ComputerJobLegMax bounds the CLI runtime of one computer job leg.
const ComputerJobLegMax = time.Hour

// LoopJob identifies one leg of a Chat helper job with a persistent workspace.
type LoopJob struct {
	// Key is the task ID of the job's first leg.
	Key string `json:"key"`
	// Leg is the one-based number of this run in the job.
	Leg int `json:"leg"`
	// Shown is the last leg before this one whose result the conversation shows, 0 for none. The computer sends the files of a later leg again:
	// the owner stopped the job while its result was on the way, so nobody has seen them.
	Shown int `json:"shown,omitempty"`
}

// LoopParent is the frozen provenance of a Chat helper created from an assistant tool call.
type LoopParent struct {
	// TaskID is the parent assistant input's task ID.
	TaskID string `json:"taskId"`
	// ActionKey is the provider thread, turn and call key.
	ActionKey string `json:"actionKey"`
	// CallID is the provider's original computer_task call ID.
	CallID string `json:"callId"`
	// AllowWebSearch records the parent's Chat profile's public-search permission.
	// The host must also verify its local native-tool guard before enabling search.
	AllowWebSearch bool `json:"allowWebSearch,omitempty"`
	// Workspace gives the helper a working folder of its own run with write access under the Work folder profile (D-195 item 12,
	// D-113): its shell works in the folder, the network stays off, and the files it leaves in the out folder go to the owner. An
	// observe-only helper never has it.
	Workspace bool `json:"workspace,omitempty"`
	// SkillKeys are the skills of the owner's computer the helper runs by, separated by spaces, each "<key>:<hex sha256 of the text
	// that was read>": the computer copies each skill's folder into the working folder only while its text is still the one read. The
	// text of such a skill never leaves the computer.
	SkillKeys string `json:"skillKeys,omitempty"`
	// FilesMax and FileMaxBytes are the limits Messenger applies to the files of the helper's result (its configured bounds of one
	// reply within the helper bounds of loopv1): the computer keeps on the computer every file past them instead of sending it into a
	// refusal (IMPL-085 review F06). Zero means the helper bounds of loopv1.
	FilesMax     int `json:"filesMax,omitempty"`
	FileMaxBytes int `json:"fileMaxBytes,omitempty"`
	// MeetingScope is the scope of the meetings of this conversation and agent, "personal:<conversation>:<agent>", set only for a
	// helper that holds the commands of meetings (IMPL-117); MeetingLinks are the links to meetings the owner wrote in the
	// conversation with their messages (meetingv1.EncodeLinks). A computer runs no meeting command of a helper without the scope.
	MeetingScope string `json:"meetingScope,omitempty"`
	MeetingLinks string `json:"meetingLinks,omitempty"`
	// Job reaches only a personal computer that supports a persistent job workspace.
	Job *LoopJob `json:"job,omitempty"`
}

// validMeeting accepts no meeting basis, or a personal scope with bounded links on a helper with a working folder.
func (p LoopParent) validMeeting() bool {
	if p.MeetingScope == "" {
		return p.MeetingLinks == ""
	}
	return p.Workspace && meetingv1.ValidPersonalScope(p.MeetingScope) && len(p.MeetingLinks) <= meetingv1.MaxLinksBytes
}

// SkillKeyList returns the entries of SkillKeys, each "<key>:<hex digest>".
func (p LoopParent) SkillKeyList() []string { return strings.Fields(p.SkillKeys) }

// Valid reports whether the provenance carries a complete action key and original call ID.
func (p LoopParent) Valid() bool {
	thread, rest, ok := strings.Cut(p.ActionKey, ":")
	turn, call, complete := strings.Cut(rest, ":")
	return p.TaskID != "" && p.CallID != "" && ok && complete && thread != "" && turn != "" && call == p.CallID && p.validSkillKeys() &&
		p.FilesMax >= 0 && p.FileMaxBytes >= 0 && p.validMeeting() &&
		(p.Job == nil || p.Workspace && p.Job.Key != "" && len(p.Job.Key) <= 128 && p.Job.Leg > 0 && p.Job.Shown >= 0 && p.Job.Shown < p.Job.Leg)
}

// MaxLoopParentSkillKeys bounds the skills of the owner's computer one helper runs by.
const MaxLoopParentSkillKeys = 4

// validSkillKeys accepts no keys, or up to [MaxLoopParentSkillKeys] entries of distinct keys of 24 lowercase hex digits, each with the
// 64 hex digits of its digest, on a helper with a working folder, written once each with single spaces.
func (p LoopParent) validSkillKeys() bool {
	if p.SkillKeys == "" {
		return true
	}
	keys := p.SkillKeyList()
	if !p.Workspace || len(keys) > MaxLoopParentSkillKeys || strings.Join(keys, " ") != p.SkillKeys {
		return false
	}
	seen := make(map[string]bool, len(keys))
	for _, entry := range keys {
		k, digest, ok := strings.Cut(entry, ":")
		if !ok || len(k) != 24 || strings.Trim(k, "0123456789abcdef") != "" || seen[k] || len(digest) != 64 || strings.Trim(digest, "0123456789abcdef") != "" {
			return false
		}
		seen[k] = true
	}
	return true
}
