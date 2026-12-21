package plannerv1

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// MaxIDBytes bounds each scope ID, PlanID component, task ID and lease token.
	MaxIDBytes = 256
	// MaxPlanIDBytes bounds the complete encoded PlanID.
	MaxPlanIDBytes = 1024
	// MaxSlotIDBytes bounds the slot identifier.
	MaxSlotIDBytes = 256
	// MaxTraceparentBytes bounds a version-00 W3C trace header.
	MaxTraceparentBytes = 55
	// MaxReasonBytes bounds the lowercase reason code on a rejected wake.
	MaxReasonBytes = 64
	// MaxPageSize bounds the count of intents on a page.
	MaxPageSize = 100
)

// ErrPlanID reports a malformed, noncanonical or mismatched PlanID.
var ErrPlanID = errors.New("invalid planner plan ID")

// ValidID reports whether an identifier is nonempty, bounded UTF-8 without a NUL.
func ValidID(id string, maxBytes int) bool {
	return id != "" && len(id) <= maxBytes && utf8.ValidString(id) && !strings.ContainsRune(id, 0)
}

// EncodePlanID encodes the canonical ID of kind using the ordered keys of its source.
func EncodePlanID(kind string, keys ...string) (string, error) {
	want := 1
	if kind == KindLoopReaction || kind == KindInitiative {
		want = 2
	}
	if !KnownKind(kind) || len(keys) != want {
		return "", ErrPlanID
	}
	for _, key := range keys {
		if !ValidID(key, MaxIDBytes) {
			return "", ErrPlanID
		}
	}
	// A slice of valid strings is always JSON-encodable.
	data, _ := json.Marshal(keys)
	id := PlanIDPrefix(kind) + base64.RawURLEncoding.EncodeToString(data)
	if len(id) > MaxPlanIDBytes {
		return "", ErrPlanID
	}
	return id, nil
}

// DecodePlanID verifies the kind and exact encoding and returns the ordered source keys.
func DecodePlanID(kind, id string) ([]string, error) {
	suffix, ok := strings.CutPrefix(id, PlanIDPrefix(kind))
	if !ok || len(id) > MaxPlanIDBytes {
		return nil, ErrPlanID
	}
	data, err := base64.RawURLEncoding.Strict().DecodeString(suffix)
	if err != nil {
		return nil, ErrPlanID
	}
	var keys []string
	if err := json.Unmarshal(data, &keys); err != nil {
		return nil, ErrPlanID
	}
	canonical, err := EncodePlanID(kind, keys...)
	if err != nil || canonical != id {
		return nil, ErrPlanID
	}
	return keys, nil
}

// InitiativeSlot returns the nominal time and stable slot ID of an enabled initiative.
// A deferral or feedback revision leaves the ID alone when the nominal time stays the same.
func InitiativeSlot(in Intent) (due time.Time, slot string, ok bool) {
	due, ok = InitiativeDue(in)
	if !ok || in.BehaviorVersion < 1 {
		return time.Time{}, "", false
	}
	keys, err := DecodePlanID(KindInitiative, in.PlanID)
	if err != nil || keys[0] != in.ConversationID || keys[1] != in.AgentID {
		return time.Time{}, "", false
	}
	// The encoding is shared with Messenger. UTC makes equivalent instants hash alike.
	identity, _ := json.Marshal([]any{in.PlanID, in.BehaviorVersion, due.UTC().Format(time.RFC3339Nano)})
	sum := sha256.Sum256(identity)
	return due, "v1:" + hex.EncodeToString(sum[:]), true
}
