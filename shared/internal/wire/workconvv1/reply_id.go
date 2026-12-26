package workconvv1

import (
	"crypto/sha1" //nolint:gosec // UUIDv5 (RFC 9562 §5.5) is defined over SHA-1; it names a message, it protects nothing.
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// MaxReplyKeyBytes is the longest dedup key of a reply stored as it is; a longer one is hashed, so no key is longer. It is the
// bound of conversation.MaxWorkReplyKeyBytes of Messenger.
const MaxReplyKeyBytes = 128

// ReplyKey is the dedup key of a reply of the representative: "work:", the kind (ReplyQuestion or ReplyResult) and the
// Core text id, hashed (sha-256, hex) when the plain key would be longer than the bound. It is the rule of
// conversation.WorkReplyKey of Messenger, which Core may not import: the two are kept equal by a test of Messenger.
func ReplyKey(kind, textID string) string {
	key := "work:" + kind + ":" + textID
	if len(key) <= MaxReplyKeyBytes {
		return key
	}
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

// ReplyMessageID is the id of the message that Messenger writes for a reply (key = ReplyKey of its kind and text id) in a
// conversation: a UUIDv5 of the lower-case conversation id and the key in the fixed namespace, in the canonical lower-case
// 8-4-4-4-12 form. It does not depend on chance, so Core, which receives the id of the message with the file of the reply,
// recomputes it and refuses an id that is not the reply it has just proven publishable.
func ReplyMessageID(conversationID, replyKey string) string {
	// The fixed namespace of the ids of the reply messages (UUIDv5): the ids of the replies of one conversation are a function of
	// the conversation and of the reply, so Messenger and Core derive the same id without asking each other.
	namespace := [16]byte{0x7a, 0x52, 0x1d, 0x0e, 0x4b, 0x63, 0x4c, 0x9a, 0x8f, 0x2e, 0xb1, 0x30, 0x5d, 0x94, 0xc6, 0x71}
	h := sha1.New() //nolint:gosec // see the import
	h.Write(namespace[:])
	h.Write([]byte(strings.ToLower(conversationID) + "\n" + replyKey))
	var b [16]byte
	copy(b[:], h.Sum(nil))
	b[6] = b[6]&0x0f | 0x50
	b[8] = b[8]&0x3f | 0x80
	var out [32]byte
	hex.Encode(out[:], b[:])
	s := string(out[:])
	return s[:8] + "-" + s[8:12] + "-" + s[12:16] + "-" + s[16:20] + "-" + s[20:]
}
