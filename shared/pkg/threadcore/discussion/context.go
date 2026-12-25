package discussion

import "github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"

// ContextFor names the history a round of a discussion cycle needs: every
// message up to and including the trigger, and the agent messages of the rounds
// before round (INTERACTION.md «Round 0», «Mutual rounds»).
func ContextFor(threadID, triggerID string, round int) threadcore.ContextNeed {
	return threadcore.ContextNeed{ThreadID: threadID, UpToEventID: triggerID, MaxRound: round}
}
