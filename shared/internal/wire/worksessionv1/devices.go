package worksessionv1

import "github.com/shanja-glinka/agent-threads/services/main/internal/wire"

// ReasonDeviceConsent is the computer's refusal of a session with full access, a terminal, its input or the screen without an access that a
// device the person approved on this computer has signed (IMPL-125, D-227 item 5). It is an ordinary reason of a start, an input and a
// closed attach.
const ReasonDeviceConsent = "device_consent_required"

// FrameDevices carries one [DevicesRequest] to a computer and its [DevicesReply] back, in Data; CommandID pairs them. The reply travels in
// memory only. A computer whose program knows the frame says so with Devices in its [FrameSessions].
const FrameDevices = "devices"

// DevicesPath is Core's call about the devices of one computer of a person (route class [RouteClass]).
const DevicesPath = wire.MachinePathPrefix + "work-sessions:devices"

// Operations of a [DevicesRequest].
const (
	// DevicesStatus reads the approved devices and the open accesses.
	DevicesStatus = "status"
	// DevicesApprove asks the person at the computer to approve PublicKey.
	DevicesApprove = "approve"
	// DevicesChallenge gives DeviceID a one-time challenge to sign.
	DevicesChallenge = "challenge"
	// DevicesOpen opens an access by the signature of DeviceID.
	DevicesOpen = "open"
	// DevicesClose closes the access of a conversation at once; it needs no signature, because it only takes away.
	DevicesClose = "close"
	// DevicesForget removes an approved device with the accesses it opened; no signature either.
	DevicesForget = "forget"
	// DevicesDecisionChallenge gives DeviceID, an approved device, a one-time challenge for one [DevicesDecide]; it opens no access.
	DevicesDecisionChallenge = "decision_challenge"
	// DevicesDecide answers for the person by the signature of DeviceID, an approved device: RequestedID gets its place in the list or leaves it.
	DevicesDecide = "decide"
)

// States of the device a request names.
const (
	DeviceUnknown  = "unknown"
	DeviceWaiting  = "waiting"
	DeviceApproved = "approved"
	DeviceRefused  = "refused"
)

// Refusals of a [DevicesReply].
const (
	DevicesRefusedInvalid   = "invalid"
	DevicesRefusedDevice    = "device_not_approved"
	DevicesRefusedSignature = "signature_refused"
	DevicesRefusedChallenge = "challenge_expired"
	// DevicesRefusedLimit: too many requests; the person approves the device by the command on the computer or later.
	DevicesRefusedLimit = "too_many_requests"
	// DevicesRefusedStore: the computer cannot read or write its list of devices.
	DevicesRefusedStore = "list_unavailable"
	// DevicesRefusedStopping: what ran under the access the person took away in this conversation has not stopped yet.
	DevicesRefusedStopping = "still_stopping"
	// DevicesRefusedRequest: the device to decide about waits no more. It was answered elsewhere or its time is over.
	DevicesRefusedRequest = "request_closed"
	// DevicesRefusedFull: the list holds no more approved devices.
	DevicesRefusedFull = "too_many_devices"
)

// DevicesRequest is one question to the computer about its devices. The computer trusts none of it but the signature.
type DevicesRequest struct {
	Op string `json:"op"`
	// DeviceID is the ID of the key of the asking device; status names it to learn the state of that device.
	DeviceID  string `json:"deviceId,omitempty"`
	PublicKey string `json:"publicKey,omitempty"`
	Name      string `json:"name,omitempty"`
	// ConversationID is the conversation the access is for.
	ConversationID string `json:"conversationId,omitempty"`
	TTLSeconds     int64  `json:"ttlSeconds,omitempty"`
	Challenge      string `json:"challenge,omitempty"`
	Signature      string `json:"signature,omitempty"`
	// RequestedID is the waiting device a decision is about, and Allow is the answer; both are signed.
	RequestedID string `json:"requestedId,omitempty"`
	Allow       bool   `json:"allow,omitempty"`
}

// WaitingDevice is one device that waits for the person. Whoever decides computes its ID and its code from PublicKey.
type WaitingDevice struct {
	ID string `json:"id"`
	// RequestID names this one asking, for the message about it. A request made before the program knew it has none.
	RequestID string `json:"requestId,omitempty"`
	Name      string `json:"name"`
	PublicKey string `json:"publicKey"`
	// SecondsLeft is counted by the computer.
	SecondsLeft int64 `json:"secondsLeft"`
	// Tell allows one message about the request in the chat of the computer: an approved device can answer, and the hour holds few of them.
	Tell bool `json:"tell,omitempty"`
}

// ApprovedDevice is one device the person approved on the computer; the times are the computer's, RFC 3339.
type ApprovedDevice struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	ApprovedAt string `json:"approvedAt"`
	LastUsedAt string `json:"lastUsedAt,omitempty"`
}

// OpenAccess is one open access. SecondsLeft is counted by the computer.
type OpenAccess struct {
	ConversationID string `json:"conversationId"`
	DeviceID       string `json:"deviceId"`
	SecondsLeft    int64  `json:"secondsLeft"`
}

// DevicesReply is the computer's answer: what holds after the operation.
type DevicesReply struct {
	Refusal string `json:"refusal,omitempty"`
	// Device is the state of the device the request names.
	Device string `json:"device"`
	// Dialog is true while a window about that device is open on the computer.
	Dialog bool `json:"dialog,omitempty"`
	// OtherDevicePending is an owner-visible hint for an approved device ID. The status read does not authenticate that device.
	OtherDevicePending bool             `json:"otherDevicePending,omitempty"`
	Challenge          string           `json:"challenge,omitempty"`
	Devices            []ApprovedDevice `json:"devices"`
	Access             []OpenAccess     `json:"access"`
	// Decides says that this program takes a [DevicesDecide]; an earlier one leaves the answer to the person at the computer.
	Decides bool `json:"decides,omitempty"`
	// Pending are the requests the named device may see: its own while it waits, those of the others when it is approved.
	Pending []WaitingDevice `json:"pending,omitempty"`
	// Decided is the request this operation answered, as the list held it, and DecidedBy the name of the approved device that answered.
	Decided   *WaitingDevice `json:"decided,omitempty"`
	DecidedBy string         `json:"decidedBy,omitempty"`
}

// Reach of a computer in a [DevicesResponse].
const (
	// DevicesReached: Reply is the answer of the computer.
	DevicesReached = "reached"
	// DevicesOffline: the computer has no connection now.
	DevicesOffline = "offline"
	// DevicesOutdated: the program of the computer knows no devices and works as before until its update.
	DevicesOutdated = "outdated"
)

// DevicesCall is Core's request for the computer HostID of OwnerID.
type DevicesCall struct {
	wire.Header
	OwnerID string         `json:"ownerId"`
	HostID  string         `json:"hostId"`
	Request DevicesRequest `json:"request"`
}

// DevicesResponse answers a [DevicesCall].
type DevicesResponse struct {
	wire.Header
	Reach string       `json:"reach"`
	Reply DevicesReply `json:"reply"`
}
