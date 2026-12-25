package workv1

const (
	// OpAgentPostGrant installs a credential digest on the owner's socket.
	OpAgentPostGrant = "agent_post_grant"
	// OpAgentPostRevoke removes a participant's posting grant.
	OpAgentPostRevoke = "agent_post_revoke"
	// OpAgentPost sends a note as a credentialed local agent.
	OpAgentPost = "agent_post"
	// OpAgentInbox reads the authenticated agent’s addressed peer messages.
	OpAgentInbox = "agent_inbox"
)

// MaxAgentInboxPage bounds a page of addressed peer messages.
const MaxAgentInboxPage = 100

// AgentPostCredential identifies a scoped Work or Chat and its exact participant.
// The secret is raw base64url of 32 random bytes, kept in a private local file.
type AgentPostCredential struct {
	WorkID           string `json:"work_id,omitempty"`
	ChatID           string `json:"chat_id,omitempty"`
	ParticipantID    string `json:"participant_id"`
	Secret           string `json:"secret"`
	Coordinate       bool   `json:"coordinate,omitempty"`
	ReadOwnProfile   bool   `json:"read_own_profile,omitempty"`
	CreateAgents     bool   `json:"create_agents,omitempty"`
	CreateWorks      bool   `json:"create_works,omitempty"`
	CreateChats      bool   `json:"create_chats,omitempty"`
	InviteAgents     bool   `json:"invite_agents,omitempty"`
	ExecuteOwnTasks  bool   `json:"execute_own_tasks,omitempty"`
	ExecuteChatTurns bool   `json:"execute_chat_turns,omitempty"`
	ScheduleChatOwn  bool   `json:"schedule_chat_own,omitempty"`
	ScheduleOwn      bool   `json:"schedule_own,omitempty"`
}

// AgentPostGrantPayload names the author, digest and allowed destinations.
type AgentPostGrantPayload struct {
	ParticipantID   string   `json:"participant_id"`
	Digest          string   `json:"digest"`
	Recipients      []string `json:"recipients"`
	Broadcast       bool     `json:"broadcast,omitempty"`
	ReadInbox       bool     `json:"read_inbox,omitempty"`
	ReadOwnProfile  bool     `json:"read_own_profile,omitempty"`
	WakeRecipient   string   `json:"wake_recipient_id,omitempty"`
	Coordinate      bool     `json:"coordinate,omitempty"`
	CreateAgents    int      `json:"create_agents,omitempty"`
	CreateWorks     int      `json:"create_works,omitempty"`
	CreateChats     int      `json:"create_chats,omitempty"`
	InviteAgents    int      `json:"invite_agents,omitempty"`
	ExecuteOwnTasks bool     `json:"execute_own_tasks,omitempty"`
	ScheduleOwn     bool     `json:"schedule_own,omitempty"`
}

// AgentPostRevokePayload names the participant whose credential is revoked.
type AgentPostRevokePayload struct {
	ParticipantID string `json:"participant_id"`
}

// AgentPostPayload carries the credential and one direct or broadcast note.
type AgentPostPayload struct {
	Secret      string `json:"secret"`
	RecipientID string `json:"recipient_id,omitempty"`
	Broadcast   bool   `json:"broadcast,omitempty"`
	Request     bool   `json:"request,omitempty"`
	Text        string `json:"text"`
}

// AgentInboxPayload reads one authorized page after a durable journal sequence.
type AgentInboxPayload struct {
	Secret string `json:"secret"`
	After  int64  `json:"after_seq,omitempty"`
	Limit  int    `json:"limit,omitempty"`
}

// AgentInboxMessage is an addressed note, request or answer in a local Work.
type AgentInboxMessage struct {
	ID         string `json:"id"`
	From       string `json:"from"`
	Kind       string `json:"kind"`
	Text       string `json:"text"`
	ReplyTo    string `json:"reply_to,omitempty"`
	QuestionID string `json:"question_id,omitempty"`
	Seq        int64  `json:"seq"`
}

// AgentInboxPage only contains messages visible to the authenticated agent.
// NextAfter is the last returned sequence, or the supplied cursor if empty.
type AgentInboxPage struct {
	Messages  []AgentInboxMessage `json:"messages"`
	NextAfter int64               `json:"next_after_seq"`
	HasMore   bool                `json:"has_more"`
}
