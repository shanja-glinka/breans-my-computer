package instrumental

import "encoding/json"

// EffectState distinguishes authorization from a possibly performed operation.
type EffectState string

// Effect states are durable before and after the actual external call.
const (
	EffectProposed   EffectState = "proposed"
	EffectAuthorized EffectState = "authorized"
	EffectSent       EffectState = "sent"
	EffectCompleted  EffectState = "completed"
	EffectUnknown    EffectState = "unknown"
)

// Effect is one task-scoped logical mutation across workers and attempts.
type Effect struct {
	TaskID       string          `json:"taskId"`
	Key          string          `json:"key"`
	Tool         string          `json:"tool"`
	Destination  string          `json:"destination"`
	Args         json.RawMessage `json:"args"`
	ArgsDigest   string          `json:"argsDigest"`
	Precondition string          `json:"precondition"`
	State        EffectState     `json:"state"`
	Receipt      json.RawMessage `json:"receipt,omitempty"`
}

// Validate binds the operation to accepted tools and an explicit precondition.
func (e Effect) Validate(task Task) error {
	if e.TaskID != task.ID || e.Key == "" || len(e.Key) > 256 || e.Precondition == "" || len(e.Precondition) > 4096 || !json.Valid(e.Args) || int64(len(e.Args)) > task.Bounds.MaxOutputBytes || e.ArgsDigest != Digest(e.Args) {
		return ErrInvalid
	}
	tool, destination := false, e.Destination == ""
	for _, id := range task.Scope.Tools {
		if id == e.Tool {
			tool = true
		}
	}
	for _, id := range append(append([]string{}, task.Scope.Destinations...), task.Scope.EffectDestinations...) {
		if id == e.Destination {
			destination = true
		}
	}
	if !tool || !destination {
		return ErrDenied
	}
	return nil
}

// SameIntent prevents reuse of a key with another target or precondition.
func (e Effect) SameIntent(other Effect) bool {
	return e.TaskID == other.TaskID && e.Key == other.Key && e.Tool == other.Tool && e.Destination == other.Destination && e.ArgsDigest == other.ArgsDigest && e.Precondition == other.Precondition
}

// Transition permits only evidence-preserving changes; reconciliation can prove
// completion or prove no effect before reauthorizing the same operation.
func (e Effect) Transition(next EffectState, reconciled bool) error {
	if (e.State == EffectProposed && next == EffectAuthorized) || (e.State == EffectAuthorized && next == EffectSent) ||
		(e.State == EffectSent && (next == EffectCompleted || next == EffectUnknown)) ||
		(reconciled && (e.State == EffectSent || e.State == EffectUnknown) && (next == EffectCompleted || next == EffectAuthorized)) {
		return nil
	}
	return ErrConflict
}
