package personalrelease

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"fmt"
)

// ParseSignature decodes the text of a signature file: standard base64 of a 64-byte ed25519 signature,
// with surrounding whitespace ignored. It returns ErrSignature for any other text.
func ParseSignature(text []byte) ([]byte, error) {
	text = bytes.TrimSpace(text)
	if len(text) == 0 || len(text) > MaxSignatureBytes {
		return nil, fmt.Errorf("%w: malformed signature text", ErrSignature)
	}
	sig, err := decodeCanonical(string(text), ed25519.SignatureSize)
	if err != nil {
		return nil, fmt.Errorf("%w: malformed signature text", ErrSignature)
	}
	return sig, nil
}

// EncodeSignature returns the text of a signature file: standard base64 of sig followed by a newline.
// It is the inverse of ParseSignature.
func EncodeSignature(sig []byte) []byte {
	return []byte(base64.StdEncoding.EncodeToString(sig) + "\n")
}

// Verify accepts a manifest when raw is signed by one of the trusted keys and decodes as a valid
// manifest. raw is the exact content of release.json and sigText the content of release.json.sig. Verify
// returns the key id of the key that verified. The signature is checked before the JSON is decoded, so
// unauthenticated bytes are never parsed by the decoder. The trusted set should be the result of Walk, so
// that every key in it is reachable from the anchors. Verify returns ErrNoKeys for an empty set and
// ErrSignature when no trusted key verifies the bytes.
func Verify(raw, sigText []byte, trusted KeySet) (Manifest, string, error) {
	if len(raw) > MaxManifestBytes {
		return Manifest{}, "", fmt.Errorf("%w: release.json is larger than %d bytes", ErrInvalid, MaxManifestBytes)
	}
	if len(trusted) == 0 {
		return Manifest{}, "", ErrNoKeys
	}
	if err := trusted.validate(); err != nil {
		return Manifest{}, "", err
	}
	sig, err := ParseSignature(sigText)
	if err != nil {
		return Manifest{}, "", err
	}
	signer := ""
	for _, k := range trusted {
		if ed25519.Verify(k.Pub, raw, sig) {
			signer = KeyID(k.Pub)
			break
		}
	}
	if signer == "" {
		return Manifest{}, "", fmt.Errorf("%w: no trusted key verifies release.json", ErrSignature)
	}
	m, err := ParseManifest(raw)
	if err != nil {
		return Manifest{}, "", err
	}
	return m, signer, nil
}
