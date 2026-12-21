package orchestration

import (
	"context"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/discussionv1"
)

// LoopHostLink is the host side of the F5 protocol: the one candidate of a live Discussion attempt. An implementation returns a receipt
// only after it has checked the receipt against the candidate it answers.
type LoopHostLink interface {
	// SubmitCandidate sends the one candidate of a live attempt and returns the receipt of its buffered commit.
	SubmitCandidate(ctx context.Context, cand discussionv1.Candidate) (discussionv1.CandidateReceipt, error)
}
