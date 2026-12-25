package workconvv1

import "github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"

// PublicationGrant is the publication binding Core grants with a message it ordered onto a local route (IMPL-083 phase 4 L10): the route
// scope, the publication scope its candidates are staged under, the representative that may publish, the policy and the generations
// of the right and of the writer. Messenger installs it before the turn of the message can preview a reply.
type PublicationGrant struct {
	Scope            workleasev1.WorkScope `json:"scope"`
	Publication      PublicationScope      `json:"publication"`
	AgentID          string                `json:"agentId"`
	PolicyVersion    string                `json:"policyVersion"`
	RightGeneration  int64                 `json:"rightGeneration"`
	WriterGeneration int64                 `json:"writerGeneration"`
}

// Valid binds the publication scope to the same Work, conversation and container as the route scope.
func (g PublicationGrant) Valid() bool {
	return g.Scope.Valid() && g.Publication.Valid() && g.Scope.WorkID == g.Publication.WorkID &&
		g.Scope.ContainerID == g.Publication.ContainerID && g.Scope.ConversationID == g.Publication.ConversationID &&
		workleasev1.ValidIDs(g.AgentID, g.PolicyVersion) && g.RightGeneration > 0 && g.WriterGeneration > 0
}
