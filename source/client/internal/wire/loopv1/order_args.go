package loopv1

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

// StrictOrderKind reports whether a command kind carries the strict order of its session (IMPL-083 phase 5 R3-03): both input kinds
// do, and no other command kind does.
func StrictOrderKind(kind string) bool {
	return kind == CommandInputTools || kind == CommandInputAssignment
}

// ValidateStrictOrder checks the strict-order fields of the arguments of a command kind. Every input kind carries the strict order
// (IMPL-084 phase 4-ORD), so an input without StrictOrder is refused; a prior input is a valid identifier when it is set. The fields belong
// to the input kinds only: another command kind carries neither. ValidateFormat and ValidateClaim do not check these fields.
func (a InputArgs) ValidateStrictOrder(kind string) error {
	if !StrictOrderKind(kind) {
		if a.StrictOrder || a.PriorCommandID != "" {
			return ErrInvalid
		}
		return nil
	}
	if !a.StrictOrder || (a.PriorCommandID != "" && !workleasev1.ValidIDs(a.PriorCommandID)) {
		return ErrInvalid
	}
	return nil
}

// InboxReceipt is the host's durable confirmation that a strict input is held in its ordered inbox (IMPL-083 phase 5 R3-03). The
// Orchestrator accepts it only when ArgsDigest is the digest of the arguments it stored for that input.
type InboxReceipt struct {
	// ArgsDigest is the [ArgsDigest] of the arguments the host received.
	ArgsDigest string `json:"argsDigest"`
	// ReceiptID identifies the receipt; a repeated report of the same input carries the same ID.
	ReceiptID string `json:"receiptId"`
}

// ArgsDigest is the digest of the canonical form of command arguments: object keys sorted, insignificant spacing removed and
// numbers kept exactly as written. The Orchestrator stores arguments as JSONB, which reorders keys and spacing, so the host and the
// Orchestrator compare canonical forms and never the raw bytes.
func ArgsDigest(raw json.RawMessage) (string, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return "", ErrInvalid
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return "", ErrInvalid
	}
	canonical, err := json.Marshal(v)
	if err != nil {
		return "", ErrInvalid
	}
	return workleasev1.Digest(canonical), nil
}
