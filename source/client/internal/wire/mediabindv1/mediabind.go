package mediabindv1

import (
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

// Routes: prepare/confirm/release are served by Core; lookup and
// conversation-read by Messenger.
const (
	PreparePath          = wire.MachinePathPrefix + "media:prepare"
	ConfirmPath          = wire.MachinePathPrefix + "media:confirm"
	ReleasePath          = wire.MachinePathPrefix + "media:release"
	LookupPath           = wire.MachinePathPrefix + "media:lookup"
	ConversationReadPath = wire.MachinePathPrefix + "access:conversation-read"
	// RouteClass is the service assertion route of binding calls.
	RouteClass = "media-bind"
	// AccessRouteClass is the route of Core's read-authority question.
	AccessRouteClass = "access"
)

// PublishContentPath creates an agent result file from bytes (IMPL-050
// MF2); an additive v1 route served by Core for Messenger only.
const PublishContentPath = wire.MachinePathPrefix + "media:publish-content"

// OriginMessenger is the only origin of v1.
const OriginMessenger = "messenger"

// Binding states in Core.
const (
	StatePrepared  = "prepared"
	StateConfirmed = "confirmed"
	StateFailed    = "failed"
	StateReleased  = "released"
)

// Lookup decisions of Messenger.
const (
	DecisionUsed      = "used"
	DecisionAbandoned = "abandoned"
)

// BindingKey builds "messenger:<messageId>:<mediaId>".
func BindingKey(messageID, mediaID string) string {
	return OriginMessenger + ":" + messageID + ":" + mediaID
}

// Prepare bases. BasisUpload (the default when Basis is empty) binds the
// actor's own upload; BasisForward (D-73) binds a file already confirmed
// in another conversation message that the actor may read.
const (
	BasisUpload  = "upload"
	BasisForward = "forward"
)

// PrepareRequest creates a prepared binding with a lease. With
// BasisUpload Core checks that OwnerID uploaded the unbound media and that
// it is not attached to a thread; otherwise forbidden or media_attached.
// With BasisForward OwnerID is the forwarding actor, SourceBindingKey
// names a confirmed binding of the same MediaID, and Core asks Messenger
// whether the actor reads the source conversation (fail closed →
// forbidden); the file's owner never changes. Same key and target is
// idempotent; the same key with another target is binding_conflict.
// Basis and SourceBindingKey are an additive v1 extension: older callers
// omit them and get the upload basis; an unknown basis is invalid_request.
type PrepareRequest struct {
	wire.Header
	BindingKey       string `json:"bindingKey"`
	MediaID          string `json:"mediaId"`
	OwnerID          string `json:"ownerId"`
	ConversationID   string `json:"conversationId"`
	Basis            string `json:"basis,omitempty"`
	SourceBindingKey string `json:"sourceBindingKey,omitempty"`
}

// Media is the metadata Messenger stores with the attachment.
type Media struct {
	MediaID     string `json:"mediaId"`
	Kind        string `json:"kind"`
	ContentType string `json:"contentType"`
	Name        string `json:"name"`
	SizeBytes   int64  `json:"sizeBytes"`
	Width       int    `json:"width,omitempty"`
	Height      int    `json:"height,omitempty"`
	// Placeholder is the base64 ThumbHash of an image, omitted when unknown.
	Placeholder string `json:"placeholder,omitempty"`
}

// Binding is Core's state of one binding.
type Binding struct {
	wire.Header
	BindingKey     string    `json:"bindingKey"`
	State          string    `json:"state"`
	LeaseExpiresAt time.Time `json:"leaseExpiresAt"`
	Media          Media     `json:"media"`
	Replayed       bool      `json:"replayed"`
}

// PublishContentRequest creates the file of an agent result from Content
// (08 §11, MF-A02) and confirms its binding for MessageID. Core checks the
// bytes like an upload (size, sniffed type, normalised name), makes OwnerID
// (the conversation payer) the owner, and first asks Messenger whether the
// message uses BindingKey; only "used" by MessageID creates anything. The
// same key and media id replay the stored binding; another media id is
// binding_conflict. Refusals are invalid_request (type or size) or
// forbidden (owner or origin decision).
type PublishContentRequest struct {
	wire.Header
	BindingKey     string `json:"bindingKey"`
	MediaID        string `json:"mediaId"`
	MessageID      string `json:"messageId"`
	OwnerID        string `json:"ownerId"`
	ConversationID string `json:"conversationId"`
	Name           string `json:"name"`
	Content        []byte `json:"content"`
}

// ConfirmRequest confirms a prepared binding for the committed message;
// idempotent. A released binding is invalid_state.
type ConfirmRequest struct {
	wire.Header
	BindingKey string `json:"bindingKey"`
	MessageID  string `json:"messageId"`
}

// ReleaseRequest releases a prepared binding after Messenger decided it is
// abandoned; confirmed bindings are released only when the message loses
// the attachment. Idempotent.
type ReleaseRequest struct {
	wire.Header
	BindingKey string `json:"bindingKey"`
}

// LookupRequest asks Messenger whether a message uses the binding.
type LookupRequest struct {
	wire.Header
	BindingKey string `json:"bindingKey"`
}

// LookupResponse is Messenger's final decision.
type LookupResponse struct {
	wire.Header
	BindingKey string `json:"bindingKey"`
	Decision   string `json:"decision"`
	MessageID  string `json:"messageId,omitempty"`
}

// ConversationReadRequest asks Messenger whether ActorID may currently
// read ConversationID. Core fails closed on any error.
type ConversationReadRequest struct {
	wire.Header
	ActorID        string `json:"actorId"`
	ConversationID string `json:"conversationId"`
}

// ConversationReadResponse carries the decision. OwnerID is an additive v1
// field, set only when Allowed. An older Messenger omits it, so Core treats an
// empty owner as unavailable (fail closed) and never guesses the owner.
type ConversationReadResponse struct {
	// Private requires Core to check the unlock in its own verified actor.
	Private bool `json:"private"`
	wire.Header
	Allowed bool   `json:"allowed"`
	OwnerID string `json:"ownerId,omitempty"`
}

// MarkPrivatePath registers the permanent privacy of one Messenger media scope in Core.
const MarkPrivatePath = wire.MachinePathPrefix + "media:private-conversation"

// MarkPrivateRequest is a trusted Messenger request; it never comes from a browser.
type MarkPrivateRequest struct {
	wire.Header
	ConversationID string `json:"conversationId"`
}
