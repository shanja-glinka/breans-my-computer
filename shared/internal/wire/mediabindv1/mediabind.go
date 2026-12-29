package mediabindv1

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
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
	Voice       *Voice `json:"voice,omitempty"`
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
// bytes like an upload (size, sniffed type, normalised name) and holds them to
// the list of D-44 unless OwnerChat says otherwise, makes OwnerID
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
	// OwnerChat is set by Messenger only when the conversation is the personal one of OwnerID: the file may then have any type
	// (D-221 item 5). Without it, as from a Messenger that predates the field, Core holds the file to the list of D-44.
	OwnerChat bool `json:"ownerChat,omitempty"`
	// Staged names the bytes the owner's computer already stored in Core for a helper result ([StagedContent]); Content is then
	// empty. Core takes a staged file only for OwnerChat.
	Staged *StagedContent `json:"staged,omitempty"`
}

// StagedContent identifies a file of a helper result that the owner's computer streamed to Core before the turn's result: the
// helper task, the turn that sent it, the ordinal of the file there, and the facts of its bytes. The media id of the file is
// [StagedMediaID].
type StagedContent struct {
	TaskID    string `json:"taskId"`
	AttemptID string `json:"attemptId"`
	Ordinal   int    `json:"ordinal"`
	SHA256    string `json:"sha256"`
	Size      int64  `json:"size"`
}

// StagedMediaID is the media id of the file ordinal of the turn attemptID: Core stores the streamed bytes under it and Messenger
// reserves it for the attachment, so the computer never names a media object. It has the form of a uuid.
func StagedMediaID(attemptID string, ordinal int) string {
	sum := sha256.Sum256([]byte("helper-file\x00" + attemptID + "\x00" + strconv.Itoa(ordinal)))
	id := sum[:16]
	id[6] = id[6]&0x0f | 0x80 // version 8: a name-based id of our own form
	id[8] = id[8]&0x3f | 0x80
	h := hex.EncodeToString(id)
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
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
	Direct bool `json:"direct,omitempty"`
	// Personal marks an allowed personal conversation with an agent.
	Personal bool `json:"personal,omitempty"`
	// Group marks an allowed group conversation outside Work.
	Group bool `json:"group,omitempty"`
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

// Voice is what Core knows about a voice message now.
type Voice struct {
	DurationMs  int    `json:"durationMs"`
	LimitMs     int    `json:"limitMs"`
	Peaks       []byte `json:"peaks"`
	State       string `json:"state"` // none, working, done, failed: waiting is working for everyone outside Core
	Text        string `json:"text,omitempty"`
	Language    string `json:"language,omitempty"`
	ProcessedMs int    `json:"processedMs,omitempty"`
	Truncated   bool   `json:"truncated,omitempty"`
	Failure     string `json:"failure,omitempty"`
	Revision    int64  `json:"revision"`
}

// VoiceChangedPath is served by Messenger, issuer Core, route class media-bind.
const VoiceChangedPath = wire.MachinePathPrefix + "media:voice-changed"

// VoiceChangedRequest tells the present state of a voice message; a repeat is safe.
type VoiceChangedRequest struct {
	wire.Header
	MediaID string `json:"mediaId"`
	Voice   Voice  `json:"voice"`
}

// VoiceChangedResponse tells how many messages took it.
type VoiceChangedResponse struct {
	wire.Header
	Messages int `json:"messages"`
}
