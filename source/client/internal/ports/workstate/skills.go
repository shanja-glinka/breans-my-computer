package workstate

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// ErrSkillCallLimit reports that an attempt exhausted its durable native call allowance.
var ErrSkillCallLimit = errors.New("participant skill call budget exhausted")

// SkillCallReceipt is the durable answer to one participant skill call. Replays within the attempt return the same
// receipt identity and its stored response without re-execution. Completion may resolve a pending preparation's
// response to applied or refused; receipt identity and fingerprint remain unchanged.
type SkillCallReceipt struct {
	RequestID   string          `json:"request_id"`
	Fingerprint string          `json:"fingerprint"`
	Response    json.RawMessage `json:"response"`
}

// SkillPriorCall is an ephemeral, bounded view of a call receipt from another attempt of the same work. The runtime filters
// these by participant and terminal outcome before exposing receipt recovery to the current participant.
type SkillPriorCall struct {
	ExecutionRequestID string           `json:"execution_request_id"`
	ParticipantID      string           `json:"participant_id"`
	Outcome            string           `json:"outcome"`
	Receipt            SkillCallReceipt `json:"receipt"`
}

// SkillCoverage is server-verified evidence that one primary acceptance-packet page was returned by a native read for one
// participant attempt. It is copied to a later attempt only when the prior attempt completed successfully.
type SkillCoverage struct {
	ExecutionRequestID string `json:"execution_request_id"`
	ParticipantID      string `json:"participant_id"`
	Outcome            string `json:"outcome"`
	ItemID             string `json:"item_id"`
	PacketVersion      string `json:"packet_version"`
	PageNumber         int    `json:"page_number"`
}

// SkillSession is metadata owned by a participant attempt. Data is opaque to the store and carries staged operations
// and verified source-read coverage; Calls are the idempotency journal for the participant-facing skill API.
type SkillSession struct {
	Data          json.RawMessage    `json:"data,omitempty"`
	Calls         []SkillCallReceipt `json:"calls,omitempty"`
	Notices       []SkillCallReceipt `json:"notices,omitempty"`
	Coverage      []SkillCoverage    `json:"coverage,omitempty"`
	PriorCoverage []SkillCoverage    `json:"-"`
	PriorCalls    []SkillPriorCall   `json:"-"`
}

// SkillTransition runs with the work and its participant-attempt metadata in the same SQLite transaction. It returns
// the next domain state, journal events and outbox requests, updated metadata, and the response to persist for the call.
type SkillTransition func(s work.State, session SkillSession) (work.State, []work.Event, []work.Outgoing, SkillSession, json.RawMessage, error)

// SkillStore is an optional extension of Store for native participant calls. Keeping it separate preserves the Store
// contract for legacy callers and in-memory fakes. Calls and their metadata commit with domain events; completion
// consumes pending metadata in the same transaction as the trusted terminal report.
type SkillStore interface {
	ApplySkillCall(ctx context.Context, workID, executionRequestID, requestID, fingerprint string, fn SkillTransition) (Receipt, work.State, json.RawMessage, error)
	ApplySkillCompletion(ctx context.Context, workID, commandID, fingerprint, executionRequestID string, fn SkillTransition) (Receipt, work.State, error)
}

// SkillSessionReader reads the state of a Work and the metadata of one participant attempt without writing anything: a check that must not
// consume a call of the attempt's allowance (the Telegram read scope of a Work attempt, IMPL-084 phase 7 R2-06) reads through it.
type SkillSessionReader interface {
	ReadSkillSession(ctx context.Context, workID, executionRequestID string) (work.State, SkillSession, error)
}

// SkillReceiptReader looks up a bounded set of exact request matches in the same Work and actual participant as the
// current execution. More than one receipt is an ambiguity, never permission to guess the newest operation.
type SkillReceiptReader interface {
	ReadSkillReceipts(context.Context, string, string, string, string) ([]SkillPriorCall, error)
}
