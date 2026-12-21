package discussion

import "github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"

// ContextFor names the history a round of a discussion cycle needs: every
// message up to and including the trigger, and the agent messages of the rounds
// before round (INTERACTION.md «Раунд 0», «Взаимные раунды»).
func ContextFor(threadID, triggerID string, round int) threadcore.ContextNeed {
	return threadcore.ContextNeed{ThreadID: threadID, UpToEventID: triggerID, MaxRound: round}
}
