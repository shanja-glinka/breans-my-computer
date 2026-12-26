package workbridgev1

import (
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

// Projection and site-command routes of IMPL-067 B3b (design rev 3 in the task card). The host side is
// formatted with the signed host id; Orchestrator forwards each call to the matching Core route with the
// Authority it built from the verified personal worker, exactly as for the B3a routes.
const (
	HostEventsPathFormat   = wire.MachinePathPrefix + "hosts/%s/work:events"
	HostCommandsPathFormat = wire.MachinePathPrefix + "hosts/%s/work:commands"
	HostAckPathFormat      = wire.MachinePathPrefix + "hosts/%s/work:commands:ack"

	EventsPath   = wire.MachinePathPrefix + "work:events"
	CommandsPath = wire.MachinePathPrefix + "work:commands"
	AckPath      = wire.MachinePathPrefix + "work:commands:ack"

	// HostRunsWaitPathFormat is the held wait of a local core for a change of its runs (IMPL-083 phase 2, design fix D6): Orchestrator
	// answers it itself from its jobs, it is not forwarded to Core.
	HostRunsWaitPathFormat = wire.MachinePathPrefix + "hosts/%s/work:runs:wait"
)

// Bounds of the projection and command bodies.
const (
	// MaxBatchEvents bounds the events of one push.
	MaxBatchEvents = 64
	// MaxBatchBytes bounds the encoded events of one push; a larger single event goes alone.
	MaxBatchBytes = 1 << 20
	// MaxEventPayloadBytes bounds the payload of one event, a baseline chunk included.
	MaxEventPayloadBytes = 1 << 20
	// MaxTextBytes bounds a text carried in an event; a longer text is carried as its first MaxTextBytes
	// (cut at a UTF-8 boundary) with Truncated, its full size and sha256.
	MaxTextBytes = 64 << 10
	// MaxCommandIDBytes bounds a site command id, so "site:"+id and the ids derived from it fit
	// workv1.MaxIDBytes.
	MaxCommandIDBytes = 64
	// MaxCommandArgsBytes bounds the typed arguments of one site command.
	MaxCommandArgsBytes = 64 << 10
	// MaxCommandsPerPoll bounds the commands one poll returns.
	MaxCommandsPerPoll = 16
	// MaxWaitMS bounds how long a commands poll or a runs wait is held (IMPL-083 phase 2, design fix D2): Core holds at most this long,
	// Orchestrator calls Core with MaxWaitMS + 2 s and writes its answer within its own write timeout.
	MaxWaitMS = 20_000
	// MaxRunsPerWait bounds the runs of one runs wait.
	MaxRunsPerWait = 64
)

// Event kinds of a projection epoch's baseline: start, snapshot chunks, end; every other kind is a kind of the
// local journal.
const (
	EventBaselineStart    = "baseline_start"
	EventBaselineSnapshot = "baseline_snapshot"
	EventBaselineEnd      = "baseline_end"
)

// Codes of the projection and command routes beyond the shared wire codes.
const (
	// CodeBindingMismatch: the host is the bound host of the work but with an older or newer generation;
	// the local core re-registers (same host, newer generation) and retries.
	CodeBindingMismatch wire.Code = "binding_mismatch"
	// CodeBoundElsewhere: the work is bound to another host; the local core stops pushing and polling for it
	// until the owner rebinds explicitly.
	CodeBoundElsewhere wire.Code = "bound_elsewhere"
)

// Event is one event of the local journal as it is stored on the computer. Digest is the sha256 of the
// stored event bytes (never of a rebuilt snapshot); At is RFC 3339 UTC; Payload is the canonical JSON of
// every entity the transition changed.
type Event struct {
	Seq        int64           `json:"seq"`
	Kind       string          `json:"kind"`
	ItemID     string          `json:"itemId,omitempty"`
	CommandRef string          `json:"commandRef,omitempty"`
	Origin     string          `json:"origin"`
	At         string          `json:"at"`
	Payload    json.RawMessage `json:"payload"`
	Digest     string          `json:"digest"`
}

// EventsBody is one push of a work's events, consecutive by Seq. An empty push is the keep-alive of the
// local core's connection.
type EventsBody struct {
	WorkID string  `json:"workId"`
	Events []Event `json:"events"`
}

// HostEventsRequest is the host request of HostEventsPathFormat.
type HostEventsRequest struct {
	wire.Header
	EventsBody
}

// EventsRequest is the forwarded request of EventsPath.
type EventsRequest struct {
	wire.Header
	Authority Authority  `json:"authority"`
	Body      EventsBody `json:"body"`
}

// EventsResponse answers a push of the work WorkID: ConfirmedSeq is Core's confirmed position of the work's current epoch;
// ResyncFrom, when positive, is the seq the local core must push from next.
type EventsResponse struct {
	wire.Header
	// WorkID names the work the answer is for, so the local core never applies an answer to another work.
	WorkID       string `json:"workId"`
	ConfirmedSeq int64  `json:"confirmedSeq"`
	ResyncFrom   int64  `json:"resyncFrom,omitempty"`
	// NeedBaseline asks the local core to write a baseline and push from its baseline_start: the work's epoch is new
	// (or restarted) and Core accepts nothing else first.
	NeedBaseline bool `json:"needBaseline,omitempty"`
	// AwaitingJournalCheckpoint asks the host to send an empty push after draining its journal.
	AwaitingJournalCheckpoint bool `json:"awaitingJournalCheckpoint,omitempty"`
	// Staged are the receipts of the candidates this push carried and Core applied or replayed, one per candidate event with a seq up to
	// ConfirmedSeq, in journal order (IMPL-083 phase 4 P1). Present only for a push that carried a candidate event, so every other answer encodes as before.
	Staged []StagedCandidate `json:"staged,omitempty"`
}

// Site command operations: the operations the local core allows the work's owner.
const (
	OpAcceptMessage = "accept_message"
	OpAnswer        = "answer"
	OpAssign        = "assign"
	OpClarify       = "clarify"
	OpStop          = "stop"
	OpAcceptResult  = "accept_result"
	OpReconcile     = "reconcile"
	// OpResumeWork lifts the hold of the whole work before its time ("Continue now", OQ-34): only the owner sends it.
	// Core takes it on intake like the other site commands (GraphQL resumeWork, migration 00088, IMPL-067 slice 11F-S).
	OpResumeWork = "resume_work"
	// OpConfigureLimits is the owner's change of the limits of the work's service policy (IMPL-069, D-121): the local
	// core turns it into a policy-only registration Core confirms, so the same work runs on under the new limits.
	OpConfigureLimits = "configure_limits"
	// OpApplyTeam is the owner's move of a work to another revision of the team of its pool (IMPL-070, D-133): the local
	// core registers the work again with that assembly revision, as a re-registration does; nothing of the work is reset.
	OpApplyTeam = "apply_team"
	// OpMoreReview is the owner's word for one more round of fixes of a task whose review rounds are used up (IMPL-070).
	OpMoreReview = "more_review"
	// OpProjectCondition removes or restores a condition in the owner's project journal (D-248).
	// Core sends it only to a computer announcing CapabilityWorkProjectMemoryV1.
	OpProjectCondition = "project_condition"
	// OpRetryItem is the owner's word to start a failed task again with a new series of attempts (IMPL-119, D-221 item 6). Core hands it out
	// only to a computer that announces CapabilityWorkRetryV1.
	OpRetryItem = "retry_item"
	// OpPauseCooperator pauses the cooperator of the work at the word of its owner (IMPL-069 item 2, migration 00092): its
	// coordination item does not start, and the team goes on. Only the owner sends it; the arguments are the empty object.
	OpPauseCooperator = "pause_cooperator"
	// OpResumeCooperator runs the cooperator of the work again at the word of its owner, whatever paused it (the pause of the
	// owner, the pause after idle turns, the escalation of a review). Only the owner sends it; the arguments are the empty
	// object. It is not OpResumeWork, which lifts the hold of the whole work at the limit of the provider.
	OpResumeCooperator = "resume_cooperator"
	// OpReleaseBox takes the copy of the project of the work away at the word of its owner (IMPL-071, D-143): the local core checks the
	// conditions and the computer checks the disk; the branch and its commits stay. The arguments are the empty object.
	OpReleaseBox = "release_box"
	// OpOpenBox makes the copy again from the branch of the work. The arguments are the empty object.
	OpOpenBox = "open_box"
	// OpRecheckBox proves the directory of the copy against the record again and lifts the block when it is the recorded one (the empty object).
	OpRecheckBox = "recheck_box"
	// OpRebindBox takes the folder the work is now bound to as the copy of the record, with a new identity (the empty object).
	OpRebindBox = "rebind_box"
	// OpClearTerminal lifts the block of a terminal whose start has no known outcome: the owner says the shell is not running (the empty object).
	OpClearTerminal = "clear_terminal"
	// OpBoxAutoRelease sets whether the copy is taken away when the work is finished (BoxAutoReleaseArgs).
	OpBoxAutoRelease = "box_auto_release"
	// OpStopWork stops the whole work because its owner deleted the conversation of the work (IMPL-072, P9): every open item stops, the
	// running turns end the usual way and nothing starts again; the history stays. Core queues it on the word of Messenger (work:stop) and
	// hands it out only to a computer that announces CapabilityWorkStopV1. The arguments are the empty object.
	OpStopWork = "stop_work"
	// OpApplyResult transfers the result of the work into the folder of its owner, OpReturnResult takes the last transfer back and OpOpenResult opens the
	// folder or the page of the result on the computer (D-224 item 6). Only the owner sends them, no agent has them, and Core hands them out only to
	// a computer that announces CapabilityWorkResultV1 and only for ResultCommandLife after the press.
	OpApplyResult  = "apply_result"
	OpReturnResult = "return_result"
	OpOpenResult   = "open_result"
	// OpDueDuty delivers a server-scheduled one-shot to the duty slot of a managed Work.
	OpDueDuty = "due_duty"
)

// IsResourceOp reports whether op is a command of the resource of a work; Core hands one out only to a computer that announces
// CapabilityWorkResourcesV1.
func IsResourceOp(op string) bool {
	switch op {
	case OpReleaseBox, OpOpenBox, OpRecheckBox, OpRebindBox, OpClearTerminal, OpBoxAutoRelease:
		return true
	}
	return false
}

// ResultCommandLife is how long a press on a result waits for its computer: a transfer or a window that comes hours later would surprise the owner.
const ResultCommandLife = 10 * time.Minute

// IsResultOp reports whether op is a command of the result of a work (D-224 item 6).
func IsResultOp(op string) bool {
	return op == OpApplyResult || op == OpReturnResult || op == OpOpenResult
}

// Command is one site command handed to the local core. Args is the typed argument object of Op, validated
// by Core on intake and again by the local core; every id the operation needs is derived from CommandID.
type Command struct {
	CommandID string          `json:"commandId"`
	WorkID    string          `json:"workId"`
	Op        string          `json:"op"`
	Args      json.RawMessage `json:"args"`
	CreatedAt string          `json:"createdAt"`
	// DeliveryCount is how many times Core has handed this command out, this delivery included (1 on the first).
	DeliveryCount int `json:"deliveryCount"`
	// NativeNotAfter is the grant deadline Core attaches to a leased native Work command.
	NativeNotAfter time.Time `json:"nativeNotAfter,omitzero"`
	// WorkInput carries the ordered provenance of a v4 Work command.
	WorkInput *WorkInput `json:"workInput,omitempty"`
	// PublicationRejection is a v4 delivery outside the context input cursor.
	PublicationRejection *RejectedReceipt `json:"publicationRejection,omitempty"`
	// PublicationVisible is a v4 delivery of a visible publication outside the context input cursor (IMPL-083 phase 4 P3).
	PublicationVisible *VisibleReceipt `json:"publicationVisible,omitempty"`
}

// CommandsBody asks for the next commands of the works bound to the signing host. WaitMS > 0 asks Core to hold the request until
// a command is ready or WaitMS passes (at most MaxWaitMS; IMPL-083 phase 2): an empty answer then means nothing became ready in time.
// A server that does not know WaitMS refuses the request as invalid; the local core then polls without it (design fix D4).
type CommandsBody struct {
	Limit  int `json:"limit"`
	WaitMS int `json:"waitMs,omitempty"`
	// WorkContractVersion opts into typed Work deliveries.
	WorkContractVersion int `json:"workContractVersion,omitempty"`
	// Stalled are the works of the host whose events Core does not accept (IMPL-119); absent while every push goes through. A server
	// that does not know the field refuses the request; the local core then polls without it.
	Stalled []WorkStall `json:"stalled,omitempty"`
}

// Bounds of the report of stalled works.
const (
	// MaxStalledWorks bounds the works one poll reports.
	MaxStalledWorks = 32
	// MaxStallCodeBytes bounds the code of the last refusal.
	MaxStallCodeBytes = 64
)

// WorkStall is what a computer reports of a work whose events it could not get accepted: how many of them it holds, the sequence
// and the time (RFC 3339) of the first of them and the code of the last refusal. A report whose first event Core has confirmed
// since is late, and Core drops it.
type WorkStall struct {
	WorkID   string `json:"workId"`
	Events   int64  `json:"events"`
	FirstSeq int64  `json:"firstSeq"`
	Since    string `json:"since"`
	Code     string `json:"code"`
}

// SinceTime returns the time of the first event not accepted, in UTC, or false when Since is not one.
func (s WorkStall) SinceTime() (time.Time, bool) {
	at, err := time.Parse(time.RFC3339Nano, s.Since)
	if err != nil || !ValidStallTime(at) {
		return time.Time{}, false
	}
	return at.UTC(), true
}

// ValidStallTime reports whether a report can carry the moment: one whose year in UTC is 1 to 9999, whatever its own offset says.
func ValidStallTime(at time.Time) bool {
	year := at.UTC().Year()
	return !at.IsZero() && year >= 1 && year <= 9999
}

// ValidStalled reports whether the report of stalled works is within its bounds: at most MaxStalledWorks, each naming a work, a
// positive number of events, a positive first sequence, a time and a code of lower-case letters and underscores.
func ValidStalled(stalled []WorkStall) bool {
	if len(stalled) > MaxStalledWorks {
		return false
	}
	for _, s := range stalled {
		_, timed := s.SinceTime()
		if s.WorkID == "" || len(s.WorkID) > MaxIDBytes || !utf8.ValidString(s.WorkID) || strings.ContainsRune(s.WorkID, 0) || s.Events < 1 || s.FirstSeq < 1 || !timed ||
			s.Code == "" || len(s.Code) > MaxStallCodeBytes || strings.ContainsFunc(s.Code, func(r rune) bool { return (r < 'a' || r > 'z') && r != '_' }) {
			return false
		}
	}
	return true
}

// RunToken names one run of a local core's execution request with the token of the state it last saw: an opaque value of
// Orchestrator (the run's state and update time). An empty token asks for the current one.
type RunToken struct {
	RunID string `json:"runId"`
	Token string `json:"token,omitempty"`
}

// HostRunsWaitRequest is the host request of HostRunsWaitPathFormat: at most MaxRunsPerWait runs of the signing host's owner.
// Orchestrator answers at once when a token is empty or already stale; otherwise it holds the request up to WaitMS (at most
// MaxWaitMS) and answers when any run changed.
type HostRunsWaitRequest struct {
	wire.Header
	Runs   []RunToken `json:"runs"`
	WaitMS int        `json:"waitMs"`
}

// RunsWaitResponse lists the runs whose token differs from the one asked with, each with its current token; a run Orchestrator
// does not know for this host's owner is listed with an empty token. An empty list means nothing changed within WaitMS.
type RunsWaitResponse struct {
	wire.Header
	Runs []RunToken `json:"runs"`
}

// HostCommandsRequest is the host request of HostCommandsPathFormat.
type HostCommandsRequest struct {
	wire.Header
	CommandsBody
}

// CommandsRequest is the forwarded request of CommandsPath.
type CommandsRequest struct {
	wire.Header
	Authority Authority    `json:"authority"`
	Body      CommandsBody `json:"body"`
}

// CommandsResponse lists the leased commands, at most one per work (the head of each work's queue).
type CommandsResponse struct {
	wire.Header
	Commands            []Command `json:"commands"`
	WorkContractVersion int       `json:"workContractVersion,omitempty"`
}

// Outcomes of a command acknowledgement.
const (
	OutcomeAccepted        = "accepted"
	OutcomeAlreadyAccepted = "already_accepted"
	OutcomeRefused         = "refused"
)

// AckBody is the local core's answer to one command: accepted, already accepted, or refused with the
// domain refusal code and a bounded reason.
type AckBody struct {
	CommandID           string              `json:"commandId"`
	WorkID              string              `json:"workId"`
	Outcome             string              `json:"outcome"`
	Code                string              `json:"code,omitempty"`
	Reason              string              `json:"reason,omitempty"`
	WorkContractVersion int                 `json:"workContractVersion,omitempty"`
	InputAck            *WorkInputAck       `json:"inputAck,omitempty"`
	PublicationAck      *WorkPublicationAck `json:"publicationAck,omitempty"`
	VisibleAck          *WorkVisibleAck     `json:"visibleAck,omitempty"`
}

// HostAckRequest is the host request of HostAckPathFormat.
type HostAckRequest struct {
	wire.Header
	AckBody
}

// AckRequest is the forwarded request of AckPath.
type AckRequest struct {
	wire.Header
	Authority Authority `json:"authority"`
	Body      AckBody   `json:"body"`
}

// AckResponse carries the command's state after the acknowledgement.
type AckResponse struct {
	wire.Header
	CommandID string `json:"commandId"`
	State     string `json:"state"`
}
