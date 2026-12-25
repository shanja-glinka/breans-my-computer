// Package workids derives the ids that a Work command needs from its command reference (IMPL-067 B3b, F5, F6). The
// reference is the command id of the CLI, and "site:" plus the command id for a site command: the same reference
// keys the receipt of the command, so a command sent twice names the same message and item and gets the receipt of
// its first application, and a CLI command and a site command with the same raw id never share an id.
package workids

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
)

// MessageID returns the id of the message that a command with the reference cmdID creates.
func MessageID(cmdID string) string {
	return Derived("msg-", cmdID)
}

// ItemID returns the id of the item that a command with the reference cmdID creates.
func ItemID(cmdID string) string {
	return Derived("item-", cmdID)
}

// Derived returns an id derived from the command id in one of two disjoint spaces: prefix + "c-" + the command id
// while that fits workv1.MaxIDBytes, and prefix + "h-" + the first 32 hex digits of the SHA-256 of the command id
// otherwise. The marks keep the two spaces apart, so a short command id can never derive the id of a long one; the
// same command id always derives the same id, and no id exceeds workv1.MaxIDBytes.
func Derived(prefix, cmdID string) string {
	if len(prefix)+len("c-")+len(cmdID) <= workv1.MaxIDBytes {
		return prefix + "c-" + cmdID
	}
	sum := sha256.Sum256([]byte(cmdID))
	return prefix + "h-" + hex.EncodeToString(sum[:16])
}
