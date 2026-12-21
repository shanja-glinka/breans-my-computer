package workrole

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
)

// The key of an own role of an owner (IMPL-070 B4, D-128) is made from the owner and the role: "u" + the token of the owner
// + "-" + the token of the role. A key of this form is never a built-in one (installing one is refused, and the table forbids
// it for the template scope), two owners never share one, and the token of the owner tells every reader that resolves a key
// whose role it names, without asking the database, so a role of another owner is never taken for a built-in one.
const ownerTokenLen = 12

var ownerKeyPattern = regexp.MustCompile(`^u([0-9a-f]{12})-[0-9a-f]{12}$`)

// OwnerToken is the short token of an identifier inside an own role key: 12 hex digits of its digest.
func OwnerToken(id string) string {
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:])[:ownerTokenLen]
}

// OwnerKey is the key of the own role roleID of the owner ownerID.
func OwnerKey(ownerID, roleID string) string {
	return "u" + OwnerToken(ownerID) + "-" + OwnerToken(roleID)
}

// IsOwnerKey reports whether key has the form of the key of an own role; a built-in role never does.
func IsOwnerKey(key string) bool { return ownerKeyPattern.MatchString(key) }

// KeyVisibleTo reports whether the owner may use the role named by key: a built-in role is open to everyone, an own role only
// to its owner. An own key of another owner, and any own key when the owner is unknown, is not visible (fail closed).
func KeyVisibleTo(key, ownerID string) bool {
	m := ownerKeyPattern.FindStringSubmatch(key)
	if m == nil {
		return true
	}
	return ownerID != "" && m[1] == OwnerToken(ownerID)
}

// VisibleTo reports whether the owner may use this revision of a role; see [KeyVisibleTo].
func (r Revision) VisibleTo(ownerID string) bool { return KeyVisibleTo(r.Key, ownerID) }

// Own reports whether this revision belongs to an own role of the owner ownerID, as opposed to a built-in role.
func (r Revision) Own(ownerID string) bool { return IsOwnerKey(r.Key) && r.VisibleTo(ownerID) }
