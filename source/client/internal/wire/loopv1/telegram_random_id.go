package loopv1

import (
	"crypto/sha256"
	"encoding/binary"
)

// TelegramRandomID derives the Telegram random_id of a write from its grant id: the first eight bytes of the SHA-256 digest of the grant id, as a
// non-negative, non-zero int64. A retry after an unknown outcome sends the same id, so Telegram drops the duplicate. Messenger (the grants of the
// live loop) and the work core (the grants of a Work) both derive the id here, so there is one derivation.
func TelegramRandomID(grantID string) int64 {
	sum := sha256.Sum256([]byte(grantID))
	id := int64(binary.BigEndian.Uint64(sum[:8]) >> 1)
	if id == 0 {
		id = 1
	}
	return id
}
