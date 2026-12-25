package keycipher

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"

	pk "github.com/shanja-glinka/agent-threads/services/main/internal/domain/providerkey"
	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
)

// ErrUnavailable is the only failure: a missing key id, a wrong key or a
// forged/moved ciphertext are indistinguishable to the caller.
var ErrUnavailable = errors.New("provider key cipher unavailable")

// Cipher is safe for concurrent use; it holds immutable AEAD instances.
type Cipher struct {
	current string
	aead    map[string]cipher.AEAD
}

var _ ports.ProviderKeyCipher = (*Cipher)(nil)

// New builds the cipher from 32-byte keys; current must be one of them.
func New(current string, keys map[string][]byte) (*Cipher, error) {
	if current == "" || len(keys[current]) != 32 {
		return nil, ErrUnavailable
	}
	c := &Cipher{current: current, aead: make(map[string]cipher.AEAD, len(keys))}
	for id, key := range keys {
		if id == "" || len(key) != 32 {
			return nil, ErrUnavailable
		}
		block, err := aes.NewCipher(key)
		if err != nil {
			return nil, ErrUnavailable
		}
		aead, err := cipher.NewGCM(block)
		if err != nil {
			return nil, ErrUnavailable
		}
		c.aead[id] = aead
	}
	return c, nil
}

// Seal implements ports.ProviderKeyCipher with a fresh random nonce.
func (c *Cipher) Seal(plaintext, aad []byte) (pk.Sealed, error) {
	aead := c.aead[c.current]
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return pk.Sealed{}, ErrUnavailable
	}
	return pk.Sealed{KeyID: c.current, Nonce: nonce, Ciphertext: aead.Seal(nil, nonce, plaintext, aad)}, nil
}

// Open implements ports.ProviderKeyCipher. current reports whether the
// ciphertext is sealed with the current key (no rewrap needed).
func (c *Cipher) Open(s pk.Sealed, aad []byte) (plaintext []byte, current bool, err error) {
	aead, ok := c.aead[s.KeyID]
	if !ok || len(s.Nonce) != aead.NonceSize() || len(s.Ciphertext) < aead.Overhead() {
		return nil, false, ErrUnavailable
	}
	plain, err := aead.Open(nil, s.Nonce, s.Ciphertext, aad)
	if err != nil {
		return nil, false, ErrUnavailable
	}
	return plain, s.KeyID == c.current, nil
}
