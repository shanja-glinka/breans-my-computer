package orchestration

import (
	"context"
	"errors"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/discussionv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
)

// ErrCandidateConflict reports a candidate that differs from the candidate already buffered for its attempt; the conflict is
// stored, and the terminal sealed for the attempt carries it instead of the first pair.
var ErrCandidateConflict = errors.New("discussion candidate conflicts with the buffered candidate of its attempt")

// ErrAttemptClosed reports a candidate or a seal for an attempt that is not live for the given run, host and dispatch fence, or that
// is already sealed.
var ErrAttemptClosed = errors.New("discussion attempt is not live for this run, host or fence")

// ErrTerminalConflict reports a terminal version that was sealed earlier with another digest.
var ErrTerminalConflict = errors.New("discussion terminal version is sealed with another digest")

// ErrAckMismatch reports an acknowledgment that does not match the stored terminal of its relay row; the row stays pending.
var ErrAckMismatch = errors.New("discussion acknowledgment does not match the sealed terminal")

// ErrTerminalNotFound reports that no terminal is sealed for the run of a Discussion read.
var ErrTerminalNotFound = errors.New("discussion terminal is not sealed for this run")

// CandidateInput is one verified candidate submission, bound to its attempt, its host and the dispatch fence of the attempt.
type CandidateInput struct {
	RunID         string
	AttemptID     string
	HostID        string
	DispatchFence int64
	ActionKey     string
	GrantID       string
	BodyDigest    string
	Body          []byte
	// Fence is the fence the candidate grant names; it must equal the fence of the handout of the attempt.
	Fence orchv1.Fence
	// GrantExpiresAt is the expiry the candidate grant names; it must equal the expiry of the handout of the attempt.
	GrantExpiresAt time.Time
	// Execution is the execution identity the candidate names; it must equal the one the handout of the attempt issued.
	Execution discussionv1.Execution
	// Expired reports that the grant had expired on the Orchestrator clock when the candidate arrived: an exact repeat of a stored
	// candidate is still answered with its receipt, a new candidate is refused (IMPL-083 phase 5 F09).
	Expired bool
}

// CandidateBuffered is the stored receipt of a candidate and whether it conflicts with the candidate already buffered for its attempt.
type CandidateBuffered struct {
	ReceiptID  string
	BodyDigest string
	Conflict   bool
}

// TerminalKey identifies one sealed terminal version of an attempt of a Discussion run.
type TerminalKey struct {
	RunID          string
	AttemptID      string
	ReceiptVersion int64
}

// RelayClaim is one due terminal leased to the relay, with the number of its sends before this lease.
type RelayClaim struct {
	// Key is the key of the leased row; the relay sends Terminal only when it names the same key (IMPL-083 phase 5 R2-ORCH-11).
	Key      TerminalKey
	Terminal discussionv1.Terminal
	// Digest is the digest column of the stored row, which never changes; the relay sends Terminal only when it carries this digest
	// (IMPL-083 phase 5 R3-ORCH-09).
	Digest   string
	Attempts int32
}

// DiscussionStore is the durable side of the Discussion candidate buffer, the terminal seal and the terminal relay to Core.
type DiscussionStore interface {
	// BufferCandidate stores one candidate of a live attempt and returns its receipt.
	BufferCandidate(ctx context.Context, in CandidateInput) (CandidateBuffered, error)
	// SealTerminal seals the terminal of body with its relay row in one transaction.
	SealTerminal(ctx context.Context, body discussionv1.TerminalBody, transportLost bool) (discussionv1.Terminal, error)
	// ClaimRelays leases up to limit due terminals for lease.
	ClaimRelays(ctx context.Context, limit int, lease time.Duration) ([]RelayClaim, error)
	// DeferRelay postpones the next send of a terminal by delay and records why it was not acknowledged.
	DeferRelay(ctx context.Context, key TerminalKey, delay time.Duration, code string) error
	// AckRelay marks the relay row of ack acknowledged when ack matches the stored terminal exactly.
	AckRelay(ctx context.Context, ack discussionv1.TerminalAck) error
}

// DiscussionResultSender delivers one sealed terminal to Core and returns the acknowledgment Core answers with.
type DiscussionResultSender interface {
	PostTerminal(ctx context.Context, term discussionv1.Terminal) (discussionv1.TerminalAck, error)
}

// CandidateSubmitter receives the candidate of a live Discussion attempt from the host that runs it and answers with its receipt.
type CandidateSubmitter interface {
	SubmitCandidate(ctx context.Context, host string, cand discussionv1.Candidate) (discussionv1.CandidateReceipt, error)
}

// TerminalReader reads the terminal sealed for a Discussion run, which Core reads when the relay of that terminal did not arrive (IMPL-084 phase 4-D2).
type TerminalReader interface {
	// SealedTerminal returns the terminal sealed last for runID, or ErrTerminalNotFound when none is sealed.
	SealedTerminal(ctx context.Context, runID string) (discussionv1.Terminal, error)
}
