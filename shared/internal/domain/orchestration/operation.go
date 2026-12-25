package orchestration

import (
	"bytes"
	"errors"
)

// OperationState is the outcome of a logical external operation (MSA-A03).
type OperationState string

// Operation states.
const (
	OperationPending  OperationState = "pending"
	OperationApplied  OperationState = "applied"
	OperationNoEffect OperationState = "no_effect"
	OperationConflict OperationState = "conflict"
	OperationUnknown  OperationState = "unknown"
)

// ErrOperationConflict reports a reused logical key with different arguments.
var ErrOperationConflict = errors.New("operation key reused with different arguments")

// ErrOperationUnknown blocks a dependent mutation until the unknown effect of
// the same key is reconciled.
var ErrOperationUnknown = errors.New("operation effect unknown")

// Operation is the durable record of one logical external mutation. Its key
// survives attempts and hosts, so a new attempt never repeats an effect.
type Operation struct {
	Key          string
	JobID        string
	Target       string
	ArgsDigest   []byte
	Precondition string
	State        OperationState
	Receipt      []byte
}

// Begin decides whether a new attempt may perform the operation described by
// args. perform is true only for a new or still pending record; an applied or
// no-effect record returns its receipt without performing it again.
func (o Operation) Begin(args []byte) (perform bool, err error) {
	if !bytes.Equal(o.ArgsDigest, args) {
		return false, ErrOperationConflict
	}
	switch o.State {
	case OperationPending:
		return true, nil
	case OperationUnknown:
		return false, ErrOperationUnknown
	case OperationConflict:
		return false, ErrOperationConflict
	default:
		return false, nil
	}
}
