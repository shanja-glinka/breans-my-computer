package config

import (
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"strings"
)

// WorkLeasePublicKey decodes HOST_WORK_LEASE_PUBLIC_KEY, Core's public lease key on a personal computer.
func WorkLeasePublicKey(value string) (ed25519.PublicKey, error) {
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(value))
	if err != nil || len(key) != ed25519.PublicKeySize {
		return nil, errors.New("work lease public key must be base64 of a 32-byte Ed25519 public key")
	}
	return ed25519.PublicKey(key), nil
}
