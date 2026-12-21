package keycipher

import (
	"encoding/json"

	pk "github.com/shanja-glinka/agent-threads/services/main/internal/domain/providerkey"
)

// telegramSealedJSON is the stored form of a value sealed for the Telegram session: the key id, the nonce and the ciphertext.
type telegramSealedJSON struct {
	KeyID      string `json:"keyId"`
	Nonce      []byte `json:"nonce"`
	Ciphertext []byte `json:"ciphertext"`
}

// TelegramSealer seals the Telegram session under the keyring of this computer (AES-256-GCM, the current key). Its stored form is the
// JSON of the sealed value. The aad the Telegram client passes binds each value to its purpose, so a value sealed for another purpose
// does not open. It lives here, not in a command, because the keyring types belong to the provider key domain.
type TelegramSealer struct{ c *Cipher }

// NewTelegramSealer returns the sealer of the Telegram session over the keyring c.
func NewTelegramSealer(c *Cipher) TelegramSealer { return TelegramSealer{c: c} }

// Seal encrypts plain under the current key of the keyring and returns its stored form.
func (s TelegramSealer) Seal(plain, aad []byte) ([]byte, error) {
	sealed, err := s.c.Seal(plain, aad)
	if err != nil {
		return nil, err
	}
	return json.Marshal(telegramSealedJSON{KeyID: sealed.KeyID, Nonce: sealed.Nonce, Ciphertext: sealed.Ciphertext})
}

// Open decrypts the stored form of a value sealed under aad; a changed value or another purpose fails.
func (s TelegramSealer) Open(stored, aad []byte) ([]byte, error) {
	var in telegramSealedJSON
	if err := json.Unmarshal(stored, &in); err != nil {
		return nil, err
	}
	plain, _, err := s.c.Open(pk.Sealed{KeyID: in.KeyID, Nonce: in.Nonce, Ciphertext: in.Ciphertext}, aad)
	return plain, err
}
