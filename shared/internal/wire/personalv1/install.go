package personalv1

import (
	"encoding/json"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

// The one-command connection of an own computer (D-177). The routes of the page go through trusted Core; the two routes of
// the program carry no Core assertion: the install token starts a request and the program's key signs every question.
const (
	// InstallCreatePath issues an install token for the owner Core names.
	InstallCreatePath = wire.MachinePathPrefix + "personal-workers:install-create"
	// InstallReadPath reads one request of the owner Core names.
	InstallReadPath = wire.MachinePathPrefix + "personal-workers:install-read"
	// InstallApprovePath records the owner's confirmation of a request with the scope Core derived.
	InstallApprovePath = wire.MachinePathPrefix + "personal-workers:install-approve"
	// InstallStartPath is posted by the program with the install token to start a request.
	InstallStartPath = wire.MachinePathPrefix + "personal/install-start"
	// InstallPollPath is posted by the program, signed with its key, to learn whether the owner confirmed.
	InstallPollPath = wire.MachinePathPrefix + "personal/install-poll"
)

// Request states the page and the program read.
const (
	// InstallWaiting: the install token was issued and no program started a request with it.
	InstallWaiting = "waiting"
	// InstallRequested: a program asks to connect and waits for the owner.
	InstallRequested = "requested"
	// InstallApproved: the owner confirmed; the program is picking the pairing approval up.
	InstallApproved = "approved"
	// InstallConnected: the program enrolled and the computer exists.
	InstallConnected = "connected"
	// InstallExpired: the request ran out of time.
	InstallExpired = "expired"
)

const (
	installStartDomain = "breans-personal-install-start-v2:"
	installPollDomain  = "breans-personal-install-poll-v1:"
)

// InstallStartSigningBytes is the exact text the program signs to start a request: a fixed domain, then the fields in this
// order. A start signature is never a poll signature, since the two domains differ.
func InstallStartSigningBytes(token, hostID string, publicKey []byte, machineName, osName string) []byte {
	raw, _ := json.Marshal(struct {
		Token       string `json:"token"`
		HostID      string `json:"hostId"`
		PublicKey   []byte `json:"publicKey"`
		MachineName string `json:"machineName"`
		OS          string `json:"os"`
	}{token, hostID, publicKey, machineName, osName})
	return append([]byte(installStartDomain), raw...)
}

// InstallPollSigningBytes is the exact text the program signs to ask about its request at issuedAt (milliseconds).
func InstallPollSigningBytes(id string, issuedAt int64) []byte {
	raw, _ := json.Marshal(struct {
		ID       string `json:"id"`
		IssuedAt int64  `json:"issuedAt"`
	}{id, issuedAt})
	return append([]byte(installPollDomain), raw...)
}

// InstallCreateRequest asks for an install token for the named owner; DisplayName is the owner's name of the computer.
type InstallCreateRequest struct {
	wire.Header
	OwnerID     string `json:"ownerId"`
	DisplayName string `json:"displayName,omitempty"`
}

// InstallIssue is the one-time answer: the token is shown only to its owner and only here.
type InstallIssue struct {
	wire.Header
	ID        string    `json:"id"`
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expiresAt"`
}

// InstallReadRequest reads one request of the named owner.
type InstallReadRequest struct {
	wire.Header
	OwnerID string `json:"ownerId"`
	ID      string `json:"id"`
}

// Install is the owner's view of a request; MachineName and OS are what the program said about itself.
type Install struct {
	wire.Header
	ID          string    `json:"id"`
	State       string    `json:"state"`
	DisplayName string    `json:"displayName,omitempty"`
	HostID      string    `json:"hostId,omitempty"`
	MachineName string    `json:"machineName,omitempty"`
	OS          string    `json:"os,omitempty"`
	ExpiresAt   time.Time `json:"expiresAt"`
}

// InstallApproveRequest confirms a request. Scope is the whole boundary Core derived for the owner and the host of the
// request; the Orchestrator repeats the owner, the code and the state checks under its lock.
type InstallApproveRequest struct {
	wire.Header
	OwnerID  string `json:"ownerId"`
	ID       string `json:"id"`
	UserCode string `json:"userCode"`
	Scope    Scope  `json:"scope"`
}

// InstallStartRequest starts a request from the computer; Signature proves the private key of PublicKey.
type InstallStartRequest struct {
	wire.Header
	Token             string `json:"token"`
	HostID            string `json:"hostId"`
	PublicKey         []byte `json:"publicKey"`
	MachineName       string `json:"machineName,omitempty"`
	OS                string `json:"os,omitempty"`
	Signature         []byte `json:"signature"`
	PreviousSignature []byte `json:"previousSignature,omitempty"`
}

// ReplacementProof binds the previous machine key to the new signed installation.
func ReplacementProof(signature []byte) []byte {
	return append([]byte("breans-personal-replacement-v1:"), signature...)
}

// InstallStarted is what the program shows the person: the request and the code to compare with the page.
type InstallStarted struct {
	wire.Header
	ID        string    `json:"id"`
	UserCode  string    `json:"userCode"`
	ExpiresAt time.Time `json:"expiresAt"`
}

// InstallPollRequest is the program's signed question; IssuedAt is its clock in milliseconds.
type InstallPollRequest struct {
	wire.Header
	ID        string `json:"id"`
	IssuedAt  int64  `json:"issuedAt"`
	Signature []byte `json:"signature"`
}

// InstallPollResponse answers a poll: pending while the owner has not confirmed, approved with a fresh one-use pairing
// approval once they did, expired when the request ran out of time.
type InstallPollResponse struct {
	wire.Header
	State     string             `json:"state"`
	Challenge *ChallengeResponse `json:"challenge,omitempty"`
}
