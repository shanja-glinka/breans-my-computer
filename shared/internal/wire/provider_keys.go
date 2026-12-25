package wire

import "strings"

// OwnKeyConnectionPrefix marks a route whose credential is a user's own
// provider API key (IMPL-050 D-B) rather than a principal's sealed CLI login.
// Such a route keeps the platform principal that runs the CLI, while
// ConnectionID, CredentialOwnerID and CredentialGeneration name the key. A
// consumer that does not know this namespace fails closed: it is not a UUID
// of any provider connection, grant or policy.
const OwnKeyConnectionPrefix = "own-key:"

// OwnKeyConnectionID returns the route connection identity of key id.
func OwnKeyConnectionID(keyID string) string { return OwnKeyConnectionPrefix + keyID }

// OwnKeyID reports the key id of an own-key route connection identity.
func OwnKeyID(connectionID string) (string, bool) {
	id, ok := strings.CutPrefix(connectionID, OwnKeyConnectionPrefix)
	return id, ok && id != ""
}
