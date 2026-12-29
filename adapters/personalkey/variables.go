package personalkey

import (
	"context"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"syscall"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/devicetrust"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/variables"
)

const (
	variablePurpose = "variables"
	variableFile    = "variables.sealed"
	maxVaultBytes   = 2 << 20
)

type variableVault struct {
	root, host string
	platform   protector
}

// NewVariableRegistry opens the pairing's registry lazily. Neither keys nor
// cleartext are cached by the running worker between operations.
func NewVariableRegistry(root, host string, book *devicetrust.Book) *variables.Registry {
	return variables.New(host, book, variableVault{root, host, operatingSystem{}})
}

// Access locks both the one-time upgrade and every read-modify-write across processes.
func (v variableVault) Access(ctx context.Context, apply func(*ecdh.PrivateKey, *variables.State) bool) error {
	if v.host == "" || checkRoot(v.root, false) != nil || migrationPending(v.root) {
		return ErrUnavailable
	}
	path := filepath.Join(v.root, variableFile)
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600) //nolint:gosec // validated private directory, constant name
	if err != nil {
		return ErrUnavailable
	}
	defer func() { _ = lock.Close() }()
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX) != nil {
		return ErrUnavailable
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	raw, err := readPrivate(path, maxVaultBytes)
	fresh := errors.Is(err, os.ErrNotExist)
	if err != nil && !fresh {
		return ErrUnavailable
	}
	aead, aad, err := v.cipher(fresh)
	if err != nil {
		return ErrUnavailable
	}
	var private *ecdh.PrivateKey
	var state variables.State
	if fresh {
		private, err = ecdh.P256().GenerateKey(rand.Reader)
		state.Entries = make(map[string]variables.Entry)
	} else {
		const size = 32
		if len(raw) < aead.NonceSize() {
			return ErrUnavailable
		}
		plain, openErr := aead.Open(nil, raw[:aead.NonceSize()], raw[aead.NonceSize():], aad)
		defer clear(plain)
		if openErr != nil || len(plain) <= size || json.Unmarshal(plain[size:], &state) != nil || state.Entries == nil {
			return ErrUnavailable
		}
		private, err = ecdh.P256().NewPrivateKey(plain[:size])
	}
	if err != nil {
		return ErrUnavailable
	}
	if !apply(private, &state) && !fresh {
		return nil
	}
	data, err := json.Marshal(state)
	if err != nil {
		return ErrUnavailable
	}
	plain := append(private.Bytes(), data...)
	defer clear(plain)
	nonce := make([]byte, aead.NonceSize())
	rand.Read(nonce)
	raw = aead.Seal(nonce, nonce, plain, aad)
	if len(raw) > maxVaultBytes {
		return ErrUnavailable
	}
	return writePrivateContext(ctx, v.root, path, raw, !fresh)
}

// cipher authenticates the current pairing before adding the independent
// data key to an older envelope. A missing key never replaces an existing vault.
func (v variableVault) cipher(fresh bool) (cipher.AEAD, []byte, error) {
	path := filepath.Join(v.root, envelopeFile)
	raw, err := readPrivate(path, 32768)
	var e envelope
	if err != nil || json.Unmarshal(raw, &e) != nil {
		return nil, nil, ErrUnavailable
	}
	wrapper, err := e.wrapper(v.platform)
	if err != nil {
		return nil, nil, ErrUnavailable
	}
	signing, err := e.unwrap(wrapper, machine)
	if err != nil {
		return nil, nil, ErrUnavailable
	}
	defer clear(signing)
	store := Store{root: v.root, keyID: config.DeviceVaultID, keys: map[string][]byte{config.DeviceVaultID: signing}, file: deviceFile}
	identity, private, err := store.Load(v.host)
	clear(private)
	if err != nil {
		return nil, nil, ErrUnavailable
	}
	if _, exists := e.Keys[variablePurpose]; !exists && fresh {
		key, nonce := make([]byte, 32), make([]byte, wrapper.NonceSize())
		rand.Read(key)
		rand.Read(nonce)
		e.Keys[variablePurpose] = wrapper.Seal(nonce, nonce, key, e.aad(variablePurpose))
		clear(key)
		updated, err := json.Marshal(e)
		if err != nil || writePrivate(v.root, path, updated, true) != nil {
			return nil, nil, ErrUnavailable
		}
	}
	key, err := e.unwrap(wrapper, variablePurpose)
	if err != nil {
		return nil, nil, ErrUnavailable
	}
	defer clear(key)
	aead, err := aeadFor(key)
	return aead, append([]byte("breans-variables/v1:"+v.host+":"), identity.PublicKey...), err
}
