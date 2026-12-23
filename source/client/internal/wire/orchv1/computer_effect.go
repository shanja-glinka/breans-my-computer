package orchv1

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workconvv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

// ComputerEffectPath accepts the [TaskResult] envelope for a Telegram effect of
// an ordinary Chat run or helper, including terminal tasks (IMPL-083 phase 1c §4).
// Its assertion route is [TaskRouteClass]. A 404, unsupported version, general
// task ACK or mismatched ACK leaves the report in the outbox for this same route.
const ComputerEffectPath = wire.MachinePathPrefix + "tasks:computer-effect"

// MaxWorkEffectBytes bounds a complete Work effect report.
const MaxWorkEffectBytes = workleasev1.MaxWireBytes

// ErrInvalidComputerEffect reports a computer effect report or ACK that breaks its bounds.
var ErrInvalidComputerEffect = errors.New("invalid computer effect")

// Statuses of a computer effect report on the wire (IMPL-083 phase 1c §4).
const (
	// EffectConfirmed reports a sent message proved by a matching receipt from readback.
	EffectConfirmed = "confirmed"
	// EffectUnknown reports that the effect may have been sent, and its outcome is not known.
	EffectUnknown = "unknown"
	// EffectNotClicked reports that the effect was never clicked and the grant was closed for any future click.
	EffectNotClicked = "not_clicked"
)

// Kinds of the stop proof that closes the possibility of a future click of a grant (IMPL-083 phase 1c §4).
const (
	// StopGrantNeverReleased proves that the grant was never released to a sender.
	StopGrantNeverReleased = "grant_never_released"
	// StopSenderClosed proves that the sender holding the grant ended, or that its local grant was closed under the same lock.
	StopSenderClosed = "sender_closed"
)

// ValidEffectStatus reports whether status is one of the statuses of a computer effect report.
func ValidEffectStatus(status string) bool {
	switch status {
	case EffectConfirmed, EffectUnknown, EffectNotClicked:
		return true
	}
	return false
}

// ComputerEffect is the report of one Telegram effect in a [TaskResult] envelope.
// Orchestrator deduplicates by (EffectGrantID, ReportRevision) and preserves
// UnknownSeen in every report after an unknown outcome.
type ComputerEffect struct {
	// EffectGrantID is the grant the effect was authorized under.
	EffectGrantID string `json:"effectGrantId"`
	// EffectKey is the logical key of the effect.
	EffectKey string `json:"effectKey"`
	// ReportRevision numbers the reports of one grant; it grows with every new report.
	ReportRevision int64 `json:"reportRevision"`
	// Status is EffectConfirmed, EffectUnknown or EffectNotClicked.
	Status string `json:"status"`
	// UnknownSeen reports that an unknown outcome was observed for the grant at some point.
	UnknownSeen bool `json:"unknownSeen"`
	// ReceiptID is the trusted receipt proved by readback of the same signed outgoing message.
	ReceiptID string `json:"receiptId,omitempty"`
	// StopProof is StopGrantNeverReleased or StopSenderClosed when the report closes the grant's future click; empty otherwise.
	StopProof string `json:"stopProof,omitempty"`
	// WorkProvenance is required for a Work helper; existing Chat reports omit it.
	WorkProvenance *workconvv1.EffectProvenance `json:"workProvenance,omitempty"`
}

// UnmarshalJSON requires the relay's explicit UnknownSeen value, including
// when a newer confirmed report arrives before the unknown report.
func (e *ComputerEffect) UnmarshalJSON(raw []byte) error {
	type report ComputerEffect
	var value report
	fields := struct {
		*report
		UnknownSeen *bool `json:"unknownSeen"`
	}{report: &value}
	if err := decodeWorkEffect(raw, &fields, &value.WorkProvenance); err != nil {
		return err
	}
	if fields.UnknownSeen == nil {
		return ErrInvalidComputerEffect
	}
	value.UnknownSeen = *fields.UnknownSeen
	*e = ComputerEffect(value)
	return nil
}

// Validate checks the report identity, positive revision and outcome-specific evidence.
func (e ComputerEffect) Validate() error {
	if e.EffectGrantID == "" || e.EffectKey == "" || e.ReportRevision < 1 || (e.Status == EffectUnknown && !e.UnknownSeen) ||
		(e.WorkProvenance != nil && !e.WorkProvenance.Valid()) {
		return ErrInvalidComputerEffect
	}
	return validateEffectEvidence(e.Status, e.ReceiptID, e.StopProof)
}

// ComputerEffectEvidence is the late host receipt body. Orchestrator checks it
// against the authenticated host, original attempt/fence and original effect
// fence even after terminal completion. Orchestrator alone assigns the report
// revision and can supply grant_never_released before a grant is issued.
type ComputerEffectEvidence struct {
	// EffectGrantID names the original Telegram grant under reconciliation.
	EffectGrantID string `json:"effectGrantId"`
	// EffectFence is the original fence of that grant, retained after revocation.
	EffectFence int64 `json:"effectFence"`
	// Status is the outcome the trusted sender observed.
	Status string `json:"status"`
	// ReceiptID is the matching readback receipt when the effect is confirmed.
	ReceiptID string `json:"receiptId,omitempty"`
	// StopProof is sender_closed when the sender proves future clicking is impossible.
	StopProof string `json:"stopProof,omitempty"`
	// WorkProvenance is required for a Work helper; existing Chat reports omit it.
	WorkProvenance *workconvv1.EffectProvenance `json:"workProvenance,omitempty"`
}

// UnmarshalJSON checks a strict host receipt even when embedded in another decoder.
func (e *ComputerEffectEvidence) UnmarshalJSON(raw []byte) error {
	type evidence ComputerEffectEvidence
	var value evidence
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	work := false
	for name := range fields {
		work = work || strings.EqualFold(name, "workProvenance")
	}
	if work {
		if err := workleasev1.StrictJSON(raw, &value); err != nil {
			return err
		}
		if value.WorkProvenance == nil || !value.WorkProvenance.Valid() {
			return ErrInvalidComputerEffect
		}
	} else {
		// Preserve the legacy field-name matching and its unknown-field guard.
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&value); err != nil {
			return err
		}
	}
	*e = ComputerEffectEvidence(value)
	return nil
}

// Validate checks the host evidence and rejects Orchestrator-only stop proof.
func (e ComputerEffectEvidence) Validate() error {
	if e.EffectGrantID == "" || e.EffectFence < 1 || e.StopProof == StopGrantNeverReleased ||
		(e.WorkProvenance != nil && !e.WorkProvenance.Valid()) {
		return ErrInvalidComputerEffect
	}
	return validateEffectEvidence(e.Status, e.ReceiptID, e.StopProof)
}

func validateEffectEvidence(status, receiptID, stopProof string) error {
	switch status {
	case EffectConfirmed:
		if receiptID != "" && (stopProof == "" || stopProof == StopSenderClosed) {
			return nil
		}
	case EffectUnknown:
		if receiptID == "" && (stopProof == "" || stopProof == StopSenderClosed) {
			return nil
		}
	case EffectNotClicked:
		if receiptID == "" && (stopProof == StopGrantNeverReleased || stopProof == StopSenderClosed) {
			return nil
		}
	}
	return ErrInvalidComputerEffect
}

// ComputerEffectReport is the dedicated HTTP envelope. TaskResult itself
// retains its ordinary decoder, including when embedded in stored deliveries.
type ComputerEffectReport TaskResult

// MachineBodyLimit selects the smaller bound only for Work reports.
func (r ComputerEffectReport) MachineBodyLimit() int64 {
	if r.ComputerEffect != nil && r.ComputerEffect.WorkProvenance != nil {
		return MaxWorkEffectBytes
	}
	return 0
}

// UnmarshalJSON selects strict Work validation from the raw envelope,
// including an earlier Work member that a duplicate could otherwise mask.
func (r *ComputerEffectReport) UnmarshalJSON(raw []byte) error {
	work, err := hasWorkEffect(raw)
	if err != nil {
		return err
	}
	if work {
		var report struct {
			wire.Header
			Source         string         `json:"source"`
			MessageID      string         `json:"messageId"`
			TaskID         string         `json:"taskId"`
			JobID          string         `json:"jobId"`
			State          string         `json:"state"`
			CompletedAt    time.Time      `json:"completedAt"`
			ComputerEffect ComputerEffect `json:"computerEffect"`
		}
		if err := workleasev1.StrictJSON(raw, &report); err != nil {
			return err
		}
		if report.ComputerEffect.WorkProvenance == nil || !workleasev1.ValidTime(report.CompletedAt) || !workleasev1.ValidIDs(report.State) {
			return ErrInvalidComputerEffect
		}
	}
	var out TaskResult
	if err := json.Unmarshal(raw, &out); err != nil {
		return err
	}
	*r = ComputerEffectReport(out)
	return nil
}

// ContractVersion exposes the machine version of the report.
func (r ComputerEffectReport) ContractVersion() int { return r.V }

func hasWorkEffect(raw []byte) (bool, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	token, err := dec.Token()
	if err != nil || token != json.Delim('{') {
		return false, ErrInvalidComputerEffect
	}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return false, err
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return false, err
		}
		if !strings.EqualFold(key.(string), "computerEffect") {
			continue
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(value, &fields); err != nil {
			return false, err
		}
		for field := range fields {
			if strings.EqualFold(field, "workProvenance") {
				return true, nil
			}
		}
	}
	return false, nil
}

// ComputerEffectAck answers a [ComputerEffect] once Messenger stored it (IMPL-083 phase 1c §4). Orchestrator takes a report out of its outbox
// only when the ACK names exactly that report, so an ACK without both fields, or with another revision, keeps the report queued.
type ComputerEffectAck struct {
	wire.Header
	// EffectGrantID is the grant of the report being acknowledged.
	EffectGrantID string `json:"effectGrantId"`
	// ReportRevision is the revision of the report being acknowledged.
	ReportRevision int64 `json:"reportRevision"`
	// WorkProvenance is required for a Work helper; existing Chat reports omit it.
	WorkProvenance *workconvv1.EffectProvenance `json:"workProvenance,omitempty"`
}

// UnmarshalJSON retains legacy decoding and checks provenance when present.
func (a *ComputerEffectAck) UnmarshalJSON(raw []byte) error {
	type ack ComputerEffectAck
	var value ack
	if err := decodeWorkEffect(raw, &value, &value.WorkProvenance); err != nil {
		return err
	}
	*a = ComputerEffectAck(value)
	return nil
}

func decodeWorkEffect(raw []byte, dst any, proof **workconvv1.EffectProvenance) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	for field := range fields {
		if !strings.EqualFold(field, "workProvenance") {
			continue
		}
		if err := workleasev1.StrictJSON(raw, dst); err != nil {
			return err
		}
		if *proof == nil || !(*proof).Valid() {
			return ErrInvalidComputerEffect
		}
		return nil
	}
	return json.Unmarshal(raw, dst)
}

// Matches reports whether the ACK names exactly the report sent: both fields are set, and the grant and the revision are equal to the
// report's own.
func (a ComputerEffectAck) Matches(sent ComputerEffect) bool {
	if a.EffectGrantID == "" || a.ReportRevision < 1 || a.EffectGrantID != sent.EffectGrantID || a.ReportRevision != sent.ReportRevision {
		return false
	}
	if sent.WorkProvenance == nil {
		return a.WorkProvenance == nil
	}
	return wire.CheckVersion(a.V) == nil && a.WorkProvenance != nil && a.WorkProvenance.Valid() && *a.WorkProvenance == *sent.WorkProvenance
}
