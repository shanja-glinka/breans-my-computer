package worklocalbroker

import (
	"crypto/rand"
	"fmt"
	"io"
)

// NewSecret returns SecretBytes random bytes that authenticate Workcore to the Host socket (IMPL-083 phase 4 §4.2).
func NewSecret() ([]byte, error) {
	secret := make([]byte, SecretBytes)
	if _, err := rand.Read(secret); err != nil {
		return nil, fmt.Errorf("worklocalbroker: random secret: %w", err)
	}
	return secret, nil
}

// WriteSecret writes exactly SecretBytes bytes of secret to w, the protected descriptor that the Host passes to Workcore.
func WriteSecret(w io.Writer, secret []byte) error {
	if len(secret) != SecretBytes {
		return ErrSecret
	}
	if _, err := w.Write(secret); err != nil {
		return fmt.Errorf("worklocalbroker: write secret: %w", err)
	}
	return nil
}

// ReadSecret reads the secret from the inherited descriptor r. It reads exactly SecretBytes bytes and fails with
// ErrSecret when the writer ends earlier. It does not wait for EOF, because a pipe may stay open; so the writer
// writes the secret and closes its end, and bytes after the secret are not detected.
func ReadSecret(r io.Reader) ([]byte, error) {
	secret := make([]byte, SecretBytes)
	if _, err := io.ReadFull(r, secret); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrSecret, err)
	}
	return secret, nil
}
