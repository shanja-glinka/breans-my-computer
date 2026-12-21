package discussionv1

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

// Candidate buffers a D-40 pair under the checked one-use Orchestrator grant.
// The existing Core parser checks the candidate's semantics at terminal reduction.
type Candidate struct {
	wire.Header
	Execution Execution             `json:"execution"`
	Grant     orchv1.OperationGrant `json:"grant"`
	Body      json.RawMessage       `json:"body"`
}

// CanonicalBody gives the stable JSON bytes used for Candidate Grant.ArgsDigest.
// The outer machine assertion still signs the entire received request.
func (c Candidate) CanonicalBody() ([]byte, error) {
	// Only JSON whitespace surrounds the body; any other space is not JSON (F5K-01).
	raw := bytes.Trim(c.Body, " \t\r\n")
	if len(raw) == 0 || len(c.Body) > MaxOutputBytes || raw[0] != '{' {
		return nil, workleasev1.ErrInvalid
	}
	body := jsontext.Value(raw).Clone()
	if err := body.Canonicalize(); err != nil || len(body) > MaxOutputBytes {
		return nil, workleasev1.ErrInvalid
	}
	return body, nil
}

// Validate checks scope and body identity before candidate buffering.
func (c Candidate) Validate() error {
	body, err := c.CanonicalBody()
	if err != nil || !c.Execution.Valid() || c.Grant.V != wire.Version || c.Grant.Validate() != nil ||
		!fenceMatches(c.Execution, c.Grant.Fence) || workleasev1.Digest(body) != c.Grant.ArgsDigest {
		return workleasev1.ErrInvalid
	}
	return nil
}

// CandidateReceipt confirms one buffer commit in Orchestrator without recording a public position.
type CandidateReceipt struct {
	wire.Header
	Issuer     string `json:"issuer"`
	RunID      string `json:"runId"`
	AttemptID  string `json:"attemptId"`
	ActionKey  string `json:"actionKey"`
	BodyDigest string `json:"bodyDigest"`
	ReceiptID  string `json:"receiptId"`
}

// Validate checks the exact candidate identity.
func (r CandidateReceipt) Validate() error {
	if r.Issuer != wire.ServiceOrchestrator || !workleasev1.ValidIDs(r.RunID, r.AttemptID, r.ActionKey, r.ReceiptID) ||
		!workleasev1.ValidDigest(r.BodyDigest) {
		return workleasev1.ErrInvalid
	}
	return nil
}

// Matches checks the exact buffered candidate and its fenced action.
func (r CandidateReceipt) Matches(c Candidate) bool {
	return r.V == wire.Version && c.V == wire.Version && r.Validate() == nil && c.Validate() == nil &&
		r.RunID == c.Execution.RunID && r.AttemptID == c.Execution.AttemptID &&
		r.ActionKey == c.Grant.ActionKey && r.BodyDigest == c.Grant.ArgsDigest
}

const (
	// ListResources lists bounded metadata for the frozen round.
	ListResources = "list_resources"
	// ReadMessage reads an authorized revision of one message.
	ReadMessage = "read_message"
	// ReadAttachment reads one authorized attachment or its allowed original.
	ReadAttachment = "read_attachment"
)

// ReadGrant binds a signed Core read token to one frozen execution and its read catalogue.
type ReadGrant struct {
	Execution       Execution    `json:"execution"`
	Fence           orchv1.Fence `json:"fence"`
	Executor        string       `json:"executor"`
	ToolScopeDigest string       `json:"toolScopeDigest"`
	ExpiresAt       time.Time    `json:"expiresAt"`
	Token           string       `json:"token"`
}

// Valid checks shape; Core separately verifies the token and current permissions.
func (g ReadGrant) Valid() bool {
	return g.Execution.Valid() && fenceMatches(g.Execution, g.Fence) && workleasev1.ValidIDs(g.Executor) &&
		workleasev1.ValidDigest(g.ToolScopeDigest) && workleasev1.ValidTime(g.ExpiresAt) &&
		!g.ExpiresAt.After(g.Execution.DeadlineAt) && g.Token != "" && len(g.Token) <= workleasev1.MaxProofBytes
}

// ReadRequest carries only scoped resource identities, without arbitrary locators.
type ReadRequest struct {
	wire.Header
	Issuer   string    `json:"issuer"`
	Grant    ReadGrant `json:"grant"`
	Tool     string    `json:"tool"`
	SourceID string    `json:"sourceId,omitempty"`
	Revision int64     `json:"revision,omitempty"`
	MediaID  string    `json:"mediaId,omitempty"`
	Original bool      `json:"original,omitempty"`
	Offset   int64     `json:"offset,omitempty"`
	Limit    int       `json:"limit,omitempty"`
}

// Validate checks the allowed read catalogue and the operation-specific parameters.
func (r ReadRequest) Validate() error {
	if r.Issuer != wire.ServiceOrchestrator || !r.Grant.Valid() || r.Offset < 0 {
		return workleasev1.ErrInvalid
	}
	switch r.Tool {
	case ListResources:
		if r.SourceID == "" && r.Revision == 0 && r.MediaID == "" && !r.Original &&
			r.Limit > 0 && r.Limit <= workleasev1.MaxBatch {
			return nil
		}
	case ReadMessage:
		if workleasev1.ValidIDs(r.SourceID) && r.Revision > 0 && r.MediaID == "" && !r.Original &&
			r.Offset == 0 && r.Limit == 0 {
			return nil
		}
	case ReadAttachment:
		if workleasev1.ValidIDs(r.SourceID, r.MediaID) && r.Revision > 0 &&
			r.Limit > 0 && r.Limit <= workleasev1.MaxWireBytes {
			return nil
		}
	}
	return workleasev1.ErrInvalid
}
