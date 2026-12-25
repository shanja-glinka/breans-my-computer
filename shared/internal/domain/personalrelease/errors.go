package personalrelease

import "errors"

// Errors of the release domain. Callers match them with errors.Is; the wrapped
// message adds the detail of the rejected document and never repeats key material.
var (
	// ErrInvalid reports a document that does not match its format: bad JSON, an unknown or
	// duplicate field, a wrong schema number, a value out of range or a malformed name.
	ErrInvalid = errors.New("personal release: invalid document")
	// ErrSignature reports a signature that is malformed, does not verify, or was made by a key
	// that is not trusted.
	ErrSignature = errors.New("personal release: signature does not verify")
	// ErrNoKeys reports an empty trusted key set; updates are disabled while the set is empty.
	ErrNoKeys = errors.New("personal release: no trusted keys")
	// ErrChain reports a key transition that breaks the chain: a gap, a signer other than the
	// previous key, a replay that disagrees with a trusted key, or a key that is already trusted.
	ErrChain = errors.New("personal release: key chain rejected")
	// ErrStale reports a candidate whose serial is not above the highest installed serial of its feed origin.
	ErrStale = errors.New("personal release: serial is not above the installed one")
	// ErrRejected reports a candidate whose serial was rejected after failed confirmations.
	ErrRejected = errors.New("personal release: serial was rejected")
)
