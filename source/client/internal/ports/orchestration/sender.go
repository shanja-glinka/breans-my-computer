package orchestration

import "context"

// DiscussionCapability is the capability a host announces for an executor when it understands the Discussion handout of IMPL-083 phase 5:
// the discussion part of its envelope, the candidate that carries the result and the receipts of the fenced attempt. The poll hands a
// Discussion turn only to a host that announced it for the executor of the turn, since an older host would run the turn, spend its
// allowance and deliver a result without the candidate that Core requires.
const DiscussionCapability = "discussion_candidate_v1"

type senderGenerationKey struct{}

// WithSenderGeneration returns ctx that carries the host registration generation the sender of a host request says it holds. The
// generation reaches the store with the request, so that a Discussion handout and the settlement of attempts are made only for the
// sender the row of the host names now, not for an older process of the same host (IMPL-083 phase 5 FIN-ORCH-05). A generation below one
// is not a generation: ctx is returned unchanged.
func WithSenderGeneration(ctx context.Context, generation int64) context.Context {
	if generation < 1 {
		return ctx
	}
	return context.WithValue(ctx, senderGenerationKey{}, generation)
}

// SenderGeneration returns the generation [WithSenderGeneration] stored in ctx; ok is false for a request that carried none, such as the
// request of a host that predates the field.
func SenderGeneration(ctx context.Context) (generation int64, ok bool) {
	generation, ok = ctx.Value(senderGenerationKey{}).(int64)
	return generation, ok
}
