// Package personalkey seals owner machine signing keys outside provider homes and session workspaces.
package personalkey

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
)

// ErrUnavailable is a safe storage failure; it never contains key material.
var ErrUnavailable = errors.New("personal machine key unavailable")

// Identity is the public pairing projection. Generation is fixed at one for initial enrollment.
type Identity struct {
	HostID     string `json:"hostId"`
	PublicKey  []byte `json:"publicKey"`
	Generation int64  `json:"generation"`
}

type sealed struct {
	Identity
	KeyID      string `json:"keyId"`
	Nonce      []byte `json:"nonce"`
	Ciphertext []byte `json:"ciphertext"`
}

// Store uses a private host directory and separately configured AES-256 keyring.
// The keyring may reuse the provider vault environment references, not provider credentials.
// It has no mutable shared state; the private file is created once and never replaced.
type Store struct {
	root  string
	file  string
	keyID string
	keys  map[string][]byte
}

// New rejects public/symlink roots and missing managed encryption keys.
func New(root, keyID string, keys map[string][]byte) (*Store, error) {
	if !filepath.IsAbs(root) || keyID == "" || len(keys[keyID]) != 32 {
		return nil, ErrUnavailable
	}
	if err := checkRoot(root, true); err != nil {
		return nil, err
	}
	copyKeys := make(map[string][]byte, len(keys))
	for id, key := range keys {
		if len(key) != 32 {
			return nil, ErrUnavailable
		}
		copyKeys[id] = append([]byte(nil), key...)
	}
	return &Store{root: root, file: "machine-key.json", keyID: keyID, keys: copyKeys}, nil
}

func aeadFor(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, ErrUnavailable
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, ErrUnavailable
	}
	return aead, nil
}

func associated(s sealed) []byte {
	return []byte("breans-personal-key-v1:" + s.HostID + ":" + strconv.FormatInt(s.Generation, 10) + ":" + s.KeyID)
}

// Create generates a new machine credential once; an existing file is never overwritten.
// Only the public identity is returned, while the private key is fsynced as authenticated ciphertext.
func (s *Store) Create(hostID string) (Identity, error) {
	if hostID == "" || len(hostID) > 128 {
		return Identity{}, ErrUnavailable
	}
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return Identity{}, ErrUnavailable
	}
	aead, err := aeadFor(s.keys[s.keyID])
	if err != nil {
		return Identity{}, err
	}
	record := sealed{HostID: hostID, PublicKey: public, Generation: 1, KeyID: s.keyID}
	record.Nonce = make([]byte, aead.NonceSize())
	if _, err := rand.Read(record.Nonce); err != nil {
		return Identity{}, ErrUnavailable
	}
	record.Ciphertext = aead.Seal(nil, record.Nonce, private, associated(record))
	raw, err := json.Marshal(record)
	if err != nil {
		return Identity{}, ErrUnavailable
	}
	root, err := os.OpenRoot(s.root)
	if err != nil {
		return Identity{}, ErrUnavailable
	}
	defer root.Close() //nolint:errcheck // read-only directory descriptor
	file, err := root.OpenFile(s.file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return Identity{}, ErrUnavailable
	}
	if _, err := file.Write(raw); err != nil {
		_ = file.Close()
		return Identity{}, ErrUnavailable
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return Identity{}, ErrUnavailable
	}
	if err := file.Close(); err != nil {
		return Identity{}, ErrUnavailable
	}
	directory, err := os.Open(s.root)
	if err != nil {
		return Identity{}, ErrUnavailable
	}
	err = directory.Sync()
	closeErr := directory.Close()
	if err != nil || closeErr != nil {
		return Identity{}, ErrUnavailable
	}
	return record.Identity, nil
}

// Load opens only the selected machine identity under a managed key ID.
// Missing/corrupt state fails closed; it never creates another credential on reconnect.
func (s *Store) Load(hostID string) (Identity, ed25519.PrivateKey, error) {
	root, err := os.OpenRoot(s.root)
	if err != nil {
		return Identity{}, nil, ErrUnavailable
	}
	defer root.Close() //nolint:errcheck // read-only directory descriptor
	file, err := root.OpenFile(s.file, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return Identity{}, nil, ErrUnavailable
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		_ = file.Close()
		return Identity{}, nil, ErrUnavailable
	}
	raw, err := io.ReadAll(io.LimitReader(file, 8193))
	closeErr := file.Close()
	if err != nil || closeErr != nil || len(raw) > 8192 {
		return Identity{}, nil, ErrUnavailable
	}
	var record sealed
	if json.Unmarshal(raw, &record) != nil || record.HostID != hostID || record.Generation != 1 || len(record.PublicKey) != ed25519.PublicKeySize {
		return Identity{}, nil, ErrUnavailable
	}
	aead, err := aeadFor(s.keys[record.KeyID])
	if err != nil || len(record.Nonce) != aead.NonceSize() {
		return Identity{}, nil, ErrUnavailable
	}
	private, err := aead.Open(nil, record.Nonce, record.Ciphertext, associated(record))
	if err != nil || len(private) != ed25519.PrivateKeySize {
		return Identity{}, nil, ErrUnavailable
	}
	key := ed25519.PrivateKey(private)
	if !ed25519.PublicKey(record.PublicKey).Equal(key.Public()) {
		return Identity{}, nil, ErrUnavailable
	}
	return record.Identity, key, nil
}

func checkRoot(root string, create bool) error {
	if !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return ErrUnavailable
	}
	if create {
		if err := os.MkdirAll(root, 0o700); err != nil {
			return ErrUnavailable
		}
	}
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0o077 != 0 {
		return ErrUnavailable
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); !ok || int64(stat.Uid) != int64(os.Getuid()) {
		return ErrUnavailable
	}
	return nil
}

// FileName returns the expected identity file for this store.
func (s *Store) FileName() string { return s.file }
