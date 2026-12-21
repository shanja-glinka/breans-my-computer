package workruntime

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
)

// commandRefField is the JSON name of the command reference, which a fingerprint leaves out.
const commandRefField = "CommandRef"

// fingerprint returns the hex sha256 of the operation name and the canonical JSON of the
// command payload without its command reference. The same command retried under the same
// id keeps its fingerprint, and another payload gets another one. Struct fields are encoded
// in declaration order and map keys are sorted, so the value is stable across runs.
func fingerprint(op string, payload any) (string, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("encode %s payload: %w", op, err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return "", fmt.Errorf("decode %s payload: %w", op, err)
	}
	delete(fields, commandRefField)
	canonical, err := json.Marshal(fields)
	if err != nil {
		return "", fmt.Errorf("encode %s payload: %w", op, err)
	}
	sum := sha256.Sum256(append([]byte(op+"\x00"), canonical...))
	return hex.EncodeToString(sum[:]), nil
}
