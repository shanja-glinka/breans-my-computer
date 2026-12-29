package variables

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"math/big"
	"strconv"
	"strings"
	"unicode/utf8"

	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

// MaxValueBytes bounds the UTF-8 bytes accepted from the terminal and the device.
const MaxValueBytes = 8192

const (
	pointSize = 65
	nonceSize = 12
	overhead  = pointSize + nonceSize + 16
)

func validValue(value []byte) bool {
	return len(value) <= MaxValueBytes && utf8.Valid(value) && utf8.RuneCount(value) >= 8 && !bytes.ContainsAny(value, "\x00\r\n")
}

func digest(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

// aad is also the prefix of the device statement. Valid metadata cannot
// contain line breaks and DNS names cannot contain the list separator.
func aad(host, op, keyID string, v ws1.Variable) string {
	return strings.Join([]string{"breans-computer-variable/v1", host, op, v.Name, strconv.Itoa(v.Revision), keyID, v.Kind, v.Purpose, strings.Join(v.Addresses, ",")}, "\n")
}

func statement(info, device, challenge string, sealed []byte) []byte {
	return []byte(strings.Join([]string{info, device, digest(sealed), challenge}, "\n"))
}

func decode(s string, maxBytes int) ([]byte, bool) {
	if len(s) > base64.RawURLEncoding.EncodedLen(maxBytes) {
		return nil, false
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(s)
	return raw, err == nil && base64.RawURLEncoding.EncodedLen(len(raw)) == len(s)
}

func verify(public, signature, device string, text []byte) bool {
	raw, ok := decode(public, pointSize)
	if !ok || digest(raw) != device {
		return false
	}
	key, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), raw)
	sig, ok := decode(signature, 64)
	if err != nil || !ok || len(sig) != 64 {
		return false
	}
	sum := sha256.Sum256(text)
	return ecdsa.Verify(key, sum[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:]))
}

func box(key *ecdh.PrivateKey, peer *ecdh.PublicKey, nonce []byte, info string) (cipher.AEAD, error) {
	secret, err := key.ECDH(peer)
	if err != nil {
		return nil, err
	}
	defer clear(secret)
	derived, err := hkdf.Key(sha256.New, secret, nonce, info, 32)
	if err != nil {
		return nil, err
	}
	defer clear(derived)
	block, err := aes.NewCipher(derived)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// seal is the local terminal's equivalent of the browser and phone seal.
func seal(public *ecdh.PublicKey, info string, value []byte) ([]byte, error) {
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, nonceSize)
	rand.Read(nonce)
	aead, err := box(key, public, nonce, info)
	if err != nil {
		return nil, err
	}
	return aead.Seal(append(key.PublicKey().Bytes(), nonce...), nonce, value, []byte(info)), nil
}

func open(key *ecdh.PrivateKey, info string, sealed []byte) ([]byte, bool) {
	if len(sealed) <= overhead || len(sealed) > overhead+MaxValueBytes {
		return nil, false
	}
	peer, err := ecdh.P256().NewPublicKey(sealed[:pointSize])
	if err != nil {
		return nil, false
	}
	nonce := sealed[pointSize : pointSize+nonceSize]
	aead, err := box(key, peer, nonce, info)
	if err != nil {
		return nil, false
	}
	value, err := aead.Open(nil, nonce, sealed[pointSize+nonceSize:], []byte(info))
	if err != nil || !validValue(value) {
		clear(value)
		return nil, false
	}
	return value, true
}
