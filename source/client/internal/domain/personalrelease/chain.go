package personalrelease

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"slices"
)

// Transition announces key n in the chain. Its document is keys/<n>.json and its signature, keys/<n>.json.sig,
// is made by key n-1 over the exact bytes of the document.
type Transition struct {
	// N is the index of the announced key; it is at least 2.
	N int
	// Key is the announced 32-byte ed25519 public key.
	Key ed25519.PublicKey
}

// SignedTransition is one transition as it is stored: the exact bytes of keys/<n>.json and the text of
// keys/<n>.json.sig. Walk checks the signature itself.
type SignedTransition struct {
	// Raw is the exact content of keys/<n>.json.
	Raw []byte
	// SigText is the exact content of keys/<n>.json.sig.
	SigText []byte
}

// transitionFileWire is the JSON form of keys/<n>.json.
type transitionFileWire struct {
	Schema int    `json:"schema"`
	N      int    `json:"n"`
	Key    string `json:"key"`
}

// ParseTransition decodes the exact bytes of keys/<n>.json without checking any signature. Walk is the only
// place that accepts a transition, because a transition is trusted only through its signer.
func ParseTransition(raw []byte) (Transition, error) {
	if len(raw) > MaxTransitionBytes {
		return Transition{}, fmt.Errorf("%w: transition is larger than %d bytes", ErrInvalid, MaxTransitionBytes)
	}
	var wire transitionFileWire
	if err := strictDecode(raw, &wire); err != nil {
		return Transition{}, err
	}
	if wire.Schema != SchemaVersion {
		return Transition{}, fmt.Errorf("%w: unsupported transition schema %d", ErrInvalid, wire.Schema)
	}
	pub, err := decodeKey(wire.Key)
	if err != nil {
		return Transition{}, err
	}
	t := Transition{N: wire.N, Key: pub}
	if err := t.validate(); err != nil {
		return Transition{}, err
	}
	return t, nil
}

// EncodeTransition returns the bytes of keys/<n>.json for t: compact JSON followed by a newline. The signer signs
// exactly these bytes, and the feed serves them unchanged.
func EncodeTransition(t Transition) ([]byte, error) {
	if err := t.validate(); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(transitionFileWire{Schema: SchemaVersion, N: t.N, Key: encodeKey(t.Key)})
	if err != nil {
		return nil, fmt.Errorf("encode transition: %w", err)
	}
	return append(raw, '\n'), nil
}

// retainedKeys is the number of newest keys that a walk keeps as its trusted set.
const retainedKeys = 2

// Walk extends the anchors along the chain and returns the trusted set after it: the newest key reached and the key
// before it, never more than two keys however long the chain is. The anchors are the keys the program was built with
// plus the keys it stored earlier. Each transition is checked in order:
//
//   - a transition at an index that the trusted set still holds must restate that key and is skipped; a different key
//     there is a replay and returns ErrChain;
//   - a transition at a retired index (below the trusted set) is skipped without being verified: it cannot be checked
//     against a key the client no longer holds and it grants no trust, so a feed that serves the whole chain still
//     works for a client that keeps only recent keys;
//   - a transition above the newest key must be exactly one higher (a gap returns ErrChain), must announce a key the
//     walk has not met before (ErrChain otherwise), and must be signed by the newest key, which is key n-1 (a wrong
//     signer returns ErrChain, a malformed signature returns ErrSignature).
//
// An empty anchor set returns ErrNoKeys. Walk does not change its inputs and does not do any I/O.
func Walk(anchors KeySet, chain []SignedTransition) (KeySet, error) {
	if len(anchors) == 0 {
		return nil, ErrNoKeys
	}
	if err := anchors.validate(); err != nil {
		return nil, err
	}
	trusted := slices.Clone(anchors)
	top := trusted.highest()
	// met holds every public key this walk has seen, so a key is never announced twice, even after it has left the
	// trusted set. It is a walk-local record and grants no trust.
	met := make(map[string]bool, len(anchors)+len(chain))
	for _, k := range anchors {
		met[string(k.Pub)] = true
	}
	for _, link := range chain {
		t, err := ParseTransition(link.Raw)
		if err != nil {
			return nil, err
		}
		if t.N <= top.N {
			if k, ok := trusted.keyAt(t.N); ok {
				if bytes.Equal(k.Pub, t.Key) {
					continue
				}
				return nil, fmt.Errorf("%w: transition %d disagrees with the trusted key at its index", ErrChain, t.N)
			}
			continue // a retired index: a historical link that grants no trust
		}
		if t.N != top.N+1 {
			return nil, fmt.Errorf("%w: transition %d follows key %d with a gap", ErrChain, t.N, top.N)
		}
		if met[string(t.Key)] {
			return nil, fmt.Errorf("%w: transition %d announces a key that was already met", ErrChain, t.N)
		}
		sig, err := ParseSignature(link.SigText)
		if err != nil {
			return nil, err
		}
		if !ed25519.Verify(top.Pub, link.Raw, sig) {
			return nil, fmt.Errorf("%w: transition %d is not signed by key %d", ErrChain, t.N, top.N)
		}
		top = Key{N: t.N, Pub: t.Key}
		met[string(top.Pub)] = true
		trusted = append(trusted, top).newest(retainedKeys)
	}
	return trusted.newest(retainedKeys), nil
}

// newest returns the n keys with the largest indexes, sorted by index. It does not change s.
func (s KeySet) newest(n int) KeySet {
	out := slices.Clone(s)
	slices.SortFunc(out, func(a, b Key) int { return a.N - b.N })
	if len(out) > n {
		out = out[len(out)-n:]
	}
	return out
}
