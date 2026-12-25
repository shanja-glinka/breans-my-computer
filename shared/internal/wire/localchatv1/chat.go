// Package localchatv1 defines the typed installed-core Chat calls and their responses.
package localchatv1

const (
	// OpCreate makes a Chat under an existing local agent factory credential.
	OpCreate = "local_chat_create"
	// OpGrant issues an owner-selected scoped Chat credential.
	OpGrant = "local_chat_grant"
	// OpRevoke retires one member's scoped Chat credential.
	OpRevoke = "local_chat_revoke"
	// OpPost records a note or an addressed request as the scoped member.
	OpPost = "local_chat_post"
	// OpHistory reads only the posts relevant to the scoped member.
	OpHistory = "local_chat_history"
	// CodeCreationLimit reports that a local Chat creation budget is full.
	CodeCreationLimit = "local_chat_creation_limit"
)

// CreatePayload selects a roster of definitions from the factory scope.
type CreatePayload struct {
	Secret   string   `json:"secret"`
	Kind     string   `json:"kind"`
	AgentIDs []string `json:"agent_ids"`
}

// GrantPayload contains only the credential digest and the owner-authorized capabilities.
type GrantPayload struct {
	AgentID          string   `json:"agent_id"`
	Digest           string   `json:"digest"`
	Recipients       []string `json:"recipients,omitempty"`
	Broadcast        bool     `json:"broadcast,omitempty"`
	ReadHistory      bool     `json:"read_history,omitempty"`
	ExecuteOwnTurns  bool     `json:"execute_own_turns,omitempty"`
	ScheduleOwn      bool     `json:"schedule_own,omitempty"`
	RequestRecipient string   `json:"request_recipient,omitempty"`
}

// RevokePayload identifies the scoped agent whose credential is retired.
type RevokePayload struct {
	AgentID string `json:"agent_id"`
}

// PostPayload selects one recipient or explicitly granted broadcast.
type PostPayload struct {
	Secret      string `json:"secret"`
	RecipientID string `json:"recipient_id,omitempty"`
	Broadcast   bool   `json:"broadcast,omitempty"`
	Request     bool   `json:"request,omitempty"`
	Text        string `json:"text"`
}

// HistoryPayload reads one page after an exclusive stored sequence.
type HistoryPayload struct {
	Secret string `json:"secret"`
	After  int64  `json:"after_seq,omitempty"`
	Limit  int    `json:"limit,omitempty"`
}

// Answer contains the outcome of one local Chat operation.
type Answer struct {
	Created   *Creation       `json:"created,omitempty"`
	Posted    *Receipt        `json:"posted,omitempty"`
	History   *Page           `json:"history,omitempty"`
	Recorded  bool            `json:"recorded,omitempty"`
	Ready     *[]ReadyTurn    `json:"ready,omitempty"`
	Claim     *TurnClaim      `json:"claim,omitempty"`
	Completed *TurnCompletion `json:"completed,omitempty"`
	Plans     *Plans          `json:"schedule,omitempty"`
}

// Creation identifies a Chat and its mode and confirms a replay when applicable.
type Creation struct {
	ChatID   string `json:"chat_id"`
	Kind     string `json:"kind"`
	Replayed bool   `json:"replayed"`
}

// Receipt identifies the created message and the separate recipient turn, if requested.
type Receipt struct {
	Seq      int64  `json:"seq"`
	TurnID   string `json:"turn_id,omitempty"`
	Replayed bool   `json:"replayed"`
}

// Page contains only the visible entries and the exclusive sequence for the next page.
type Page struct {
	Messages  []Message `json:"messages"`
	NextAfter int64     `json:"next_after_seq"`
	HasMore   bool      `json:"has_more"`
}

// Message preserves the attributed author and the addressed recipient's ready turn.
type Message struct {
	Seq       int64  `json:"seq"`
	SenderID  string `json:"sender_id"`
	Text      string `json:"text"`
	Broadcast bool   `json:"broadcast,omitempty"`
	Request   bool   `json:"request,omitempty"`
	TurnID    string `json:"turn_id,omitempty"`
}
