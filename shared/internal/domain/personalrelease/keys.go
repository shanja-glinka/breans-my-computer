package personalrelease

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
)

// MaxKeys caps the number of keys in one trusted set.
const MaxKeys = 16

// Key is a public key of the release chain together with its index n. Key 1 is the root of the
// chain; every later key is announced by a transition signed by the key before it.
type Key struct {
	// N is the index of the key in the chain; it is at least 1.
	N int
	// Pub is the 32-byte ed25519 public key.
	Pub ed25519.PublicKey
}

// KeySet is a set of trusted keys. Its indexes and its public keys are unique, and every key is 32 bytes.
type KeySet []Key

// keyFileWire is the JSON form of release-keys.json.
type keyFileWire struct {
	Schema int            `json:"schema"`
	Keys   []keyEntryWire `json:"keys"`
}

// keyEntryWire is the JSON form of one key of release-keys.json, and of the key list the tools print.
type keyEntryWire struct {
	N   int    `json:"n"`
	Key string `json:"key"`
}

// KeyID returns the key id of a public key: the first 16 lowercase hex digits of sha256 over its bytes.
// The id names a key in logs and in the owner's output; it is never trusted on its own.
func KeyID(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	return hex.EncodeToString(sum[:8])
}

// ParseKeySet decodes release-keys.json. An empty list ("keys":[]) is valid and yields an empty set,
// which keeps updates disabled. The result is sorted by index.
func ParseKeySet(raw []byte) (KeySet, error) {
	if len(raw) > MaxKeyFileBytes {
		return nil, fmt.Errorf("%w: release-keys.json is larger than %d bytes", ErrInvalid, MaxKeyFileBytes)
	}
	var wire keyFileWire
	if err := strictDecode(raw, &wire); err != nil {
		return nil, err
	}
	if wire.Schema != SchemaVersion {
		return nil, fmt.Errorf("%w: unsupported key file schema %d", ErrInvalid, wire.Schema)
	}
	if wire.Keys == nil {
		return nil, fmt.Errorf("%w: keys list is required", ErrInvalid)
	}
	set := make(KeySet, 0, len(wire.Keys))
	for _, entry := range wire.Keys {
		pub, err := decodeKey(entry.Key)
		if err != nil {
			return nil, err
		}
		set = append(set, Key{N: entry.N, Pub: pub})
	}
	if err := set.validate(); err != nil {
		return nil, err
	}
	slices.SortFunc(set, func(a, b Key) int { return a.N - b.N })
	return set, nil
}

// EncodeKeyEntry returns the compact JSON entry of a key, as it appears in the keys list of
// release-keys.json. The owner commits this entry; it holds public material only.
func EncodeKeyEntry(k Key) ([]byte, error) {
	if k.N < 1 || len(k.Pub) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("%w: key entry needs index >= 1 and a 32-byte public key", ErrInvalid)
	}
	return json.Marshal(keyEntryWire{N: k.N, Key: encodeKey(k.Pub)})
}

// validate checks that the set has at most MaxKeys keys, that indexes are at least 1 and unique,
// and that every public key is 32 bytes and unique.
func (s KeySet) validate() error {
	if len(s) > MaxKeys {
		return fmt.Errorf("%w: more than %d keys", ErrInvalid, MaxKeys)
	}
	indexes := make(map[int]bool, len(s))
	keys := make(map[string]bool, len(s))
	for _, k := range s {
		if k.N < 1 {
			return fmt.Errorf("%w: key index must be at least 1", ErrInvalid)
		}
		if len(k.Pub) != ed25519.PublicKeySize {
			return fmt.Errorf("%w: public key must be 32 bytes", ErrInvalid)
		}
		if indexes[k.N] {
			return fmt.Errorf("%w: duplicate key index %d", ErrInvalid, k.N)
		}
		if keys[string(k.Pub)] {
			return fmt.Errorf("%w: duplicate public key", ErrInvalid)
		}
		indexes[k.N] = true
		keys[string(k.Pub)] = true
	}
	return nil
}

// highest returns the key with the largest index. It is only called on a non-empty set.
func (s KeySet) highest() Key {
	best := s[0]
	for _, k := range s[1:] {
		if k.N > best.N {
			best = k
		}
	}
	return best
}

// keyAt returns the key with index n, if the set holds one.
func (s KeySet) keyAt(n int) (Key, bool) {
	for _, k := range s {
		if k.N == n {
			return k, true
		}
	}
	return Key{}, false
}
