package answerpassport

import (
	"encoding/json"
	"io"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
)

// NativeRuntime contains only values explicitly observed in a supported journal.
// JournalVersion is internal parse provenance, not a requested launch version.
type NativeRuntime struct {
	Model          string `json:"model,omitempty"`
	Effort         string `json:"effort,omitempty"`
	JournalVersion string `json:"journalVersion"`
}

// Valid reports whether the bounded values have a supported exact record shape.
func (r NativeRuntime) Valid(executor string) bool {
	for _, s := range []string{r.Model, r.Effort, r.JournalVersion} {
		if len(s) > 256 || strings.ContainsAny(s, "\r\n\x00") {
			return false
		}
	}
	if r.Model == "" && r.Effort == "" {
		return false
	}
	if executor != clisupport.Codex && executor != clisupport.Claude {
		return false
	}
	return clisupport.RuntimeEvidence(executor, r.JournalVersion) || r.Effort == "" && clisupport.ModelOnlyEvidence(executor, r.JournalVersion)
}

// NativeDelivery binds retained non-body evidence to one authenticated input.
// Its native identities and digest never belong to the browser projection.
type NativeDelivery struct {
	V               int      `json:"v"`
	TaskID          string   `json:"taskId"`
	HostCommandID   string   `json:"hostCommandId"`
	SessionID       string   `json:"sessionId"`
	NativeSessionID string   `json:"nativeSessionId,omitempty"`
	NativeTurnID    string   `json:"nativeTurnId,omitempty"`
	ScopeDigest     string   `json:"scopeDigest,omitempty"`
	Passport        Passport `json:"passport"`
}

// Validate rejects unsupported records and any claim of an unproved native profile.
func (r NativeDelivery) Validate() error {
	if r.V != 1 || r.TaskID == "" || r.HostCommandID == "" || r.SessionID == "" || r.Passport.Route != "session" || r.Passport.Validate() != nil {
		return ErrInvalid
	}
	for _, s := range []string{r.TaskID, r.HostCommandID, r.SessionID, r.NativeSessionID, r.NativeTurnID, r.ScopeDigest} {
		if len(s) > 128 || strings.ContainsAny(s, "\r\n\x00") {
			return ErrInvalid
		}
	}
	p := r.Passport
	if p.BehaviorVersion != nil || p.BehaviorEvidence != Unrecorded || p.PackageDelivery != "unrecorded" || p.ProfileID != "" || p.ProfileVersion != nil || p.SourceID != "" || p.SourceVersion != nil || p.ProfileMode != "" || p.Channel != "unrecorded" || p.ChannelEvidence != Unrecorded {
		return ErrInvalid
	}
	if p.ContextRevisionID != r.TaskID || p.ContextMode != "main_input" {
		return ErrInvalid
	}
	if p.RuntimeEvidence != Unrecorded && (p.RuntimeEvidence != NativeJournal || !p.RuntimeVerified || r.NativeSessionID == "" || r.NativeTurnID == "" || r.ScopeDigest == "") {
		return ErrInvalid
	}
	return nil
}

// EncodeNativeDelivery validates and bounds the complete retained input receipt.
func EncodeNativeDelivery(r NativeDelivery) ([]byte, error) {
	r.Passport.NormalizeRuntime()
	if r.Validate() != nil {
		return nil, ErrInvalid
	}
	b, err := json.Marshal(r)
	if err != nil || len(b) > MaxBytes {
		return nil, ErrInvalid
	}
	return b, nil
}

// DecodeNativeDelivery accepts strict bounded version1 evidence; absent is unknown.
func DecodeNativeDelivery(b []byte) (*NativeDelivery, error) {
	if len(b) == 0 {
		return nil, nil
	}
	if len(b) > MaxBytes {
		return nil, ErrInvalid
	}
	var r NativeDelivery
	d := json.NewDecoder(strings.NewReader(string(b)))
	d.DisallowUnknownFields()
	if d.Decode(&r) != nil {
		return nil, ErrInvalid
	}
	var extra any
	if d.Decode(&extra) != io.EOF {
		return nil, ErrInvalid
	}
	r.Passport.NormalizeRuntime()
	if r.Validate() != nil {
		return nil, ErrInvalid
	}
	return &r, nil
}
