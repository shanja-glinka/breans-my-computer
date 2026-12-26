package config

import (
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

const maxPersonalProviderAPIKeyBytes = 4096

var (
	errPersonalProviderAPIKey      = errors.New("personal provider key storage is unavailable or unsafe")
	errPersonalProviderAPIKeyValue = errors.New("personal provider key must be one nonempty line of printable ASCII without spaces")
)

// PersonalProviderAPIKey reads the local key for an SDK provider, or returns an empty key when none is saved.
func PersonalProviderAPIKey(keyRoot, provider string) (string, error) {
	return readProviderKey(keyRoot, provider, nil)
}

// ProviderKeyCipher protects a local SDK credential for exactly one provider.
type ProviderKeyCipher interface {
	Seal(plain, aad []byte) ([]byte, error)
	Open(sealed, aad []byte) ([]byte, error)
}

// SealedProviderAPIKey refuses plaintext and foreign credentials in device mode.
func SealedProviderAPIKey(keyRoot, provider string, c ProviderKeyCipher) (string, error) {
	if c == nil {
		return "", errPersonalProviderAPIKey
	}
	return readProviderKey(keyRoot, provider, c)
}

func readProviderKey(keyRoot, provider string, c ProviderKeyCipher) (string, error) {
	name, err := personalProviderAPIKeyName(provider)
	if err != nil {
		return "", err
	}
	dir, err := openPersonalProviderKeyRoot(keyRoot)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", errPersonalProviderAPIKey
	}
	defer func() { _ = dir.Close() }()
	file, err := openPersonalProviderKeyFile(dir, name)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", errPersonalProviderAPIKey
	}
	defer func() { _ = file.Close() }()
	raw, err := io.ReadAll(io.LimitReader(file, 8193))
	if err != nil {
		return "", errPersonalProviderAPIKey
	}
	if c != nil {
		raw, err = c.Open(raw, []byte("breans-sdk-v2:"+provider))
		if err != nil {
			return "", errPersonalProviderAPIKey
		}
	}
	key := string(raw)
	if !validPersonalProviderAPIKey(key) {
		return "", errPersonalProviderAPIKeyValue
	}
	return key, nil
}

// StorePersonalProviderAPIKey replaces one SDK key with a credential read from the given input.
func StorePersonalProviderAPIKey(keyRoot, provider string, input io.Reader) error {
	return storeProviderKey(keyRoot, provider, input, nil)
}

// StoreSealedProviderAPIKey validates the input before replacing the file with ciphertext.
func StoreSealedProviderAPIKey(keyRoot, provider string, input io.Reader, c ProviderKeyCipher) error {
	if c == nil {
		return errPersonalProviderAPIKey
	}
	return storeProviderKey(keyRoot, provider, input, c)
}

func storeProviderKey(keyRoot, provider string, input io.Reader, c ProviderKeyCipher) error {
	if _, err := personalProviderAPIKeyName(provider); err != nil {
		return err
	}
	raw, err := io.ReadAll(io.LimitReader(input, maxPersonalProviderAPIKeyBytes+3))
	if err != nil {
		return errPersonalProviderAPIKeyValue
	}
	key := strings.TrimSuffix(strings.TrimSuffix(string(raw), "\n"), "\r")
	if !validPersonalProviderAPIKey(key) {
		return errPersonalProviderAPIKeyValue
	}
	if c != nil {
		sealed, err := c.Seal([]byte(key), []byte("breans-sdk-v2:"+provider))
		if err != nil || len(sealed) == 0 || len(sealed) > 8192 {
			return errPersonalProviderAPIKey
		}
		key = string(sealed)
	}
	return updatePersonalProviderAPIKey(keyRoot, provider, key)
}

// RemovePersonalProviderAPIKey deletes the saved key for one SDK provider if present.
func RemovePersonalProviderAPIKey(keyRoot, provider string) error {
	return updatePersonalProviderAPIKey(keyRoot, provider, "")
}

func personalProviderAPIKeyName(provider string) (string, error) {
	switch provider {
	case "gemini", "deepseek":
		return provider + "-api-key", nil
	default:
		return "", errors.New("unknown personal SDK provider")
	}
}

// openPersonalProviderKeyRoot pins ownership and mode of the machine key root and rejects symlinks in every component.
func openPersonalProviderKeyRoot(path string) (*os.File, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" {
		return nil, errPersonalProviderAPIKey
	}
	const flags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
	fd, err := unix.Open("/", flags, 0)
	if err != nil {
		return nil, err
	}
	for component := range strings.SplitSeq(strings.TrimPrefix(path, "/"), "/") {
		next, err := unix.Openat(fd, component, flags, 0)
		_ = unix.Close(fd)
		if err != nil {
			return nil, err
		}
		fd = next
	}
	var info unix.Stat_t
	if err := unix.Fstat(fd, &info); err != nil || int(info.Uid) != os.Geteuid() || info.Mode&0o7777 != 0o700 {
		_ = unix.Close(fd)
		return nil, errPersonalProviderAPIKey
	}
	return os.NewFile(uintptr(fd), "personal provider key directory"), nil
}

func openPersonalProviderKeyFile(dir *os.File, name string) (*os.File, error) {
	fd, err := unix.Openat(int(dir.Fd()), name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	var info unix.Stat_t
	if err := unix.Fstat(fd, &info); err != nil || info.Mode&unix.S_IFMT != unix.S_IFREG ||
		info.Mode&0o7777 != 0o600 || int(info.Uid) != os.Geteuid() || info.Nlink > 1 {
		_ = unix.Close(fd)
		return nil, errPersonalProviderAPIKey
	}
	return os.NewFile(uintptr(fd), "personal provider key"), nil
}

func validPersonalProviderAPIKey(key string) bool {
	return key != "" && len(key) <= maxPersonalProviderAPIKeyBytes &&
		!strings.ContainsFunc(key, func(c rune) bool { return c < '!' || c > '~' })
}

func updatePersonalProviderAPIKey(keyRoot, provider, key string) error {
	name, err := personalProviderAPIKeyName(provider)
	if err != nil {
		return err
	}
	dir, err := openPersonalProviderKeyRoot(keyRoot)
	if key == "" && errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return errPersonalProviderAPIKey
	}
	defer func() { _ = dir.Close() }()
	if err := unix.Flock(int(dir.Fd()), unix.LOCK_EX); err != nil {
		return errPersonalProviderAPIKey
	}

	// Loading uses an atomic snapshot. Writers serialize on the same pinned
	// directory and never follow or replace a suspicious existing entry.
	file, err := openPersonalProviderKeyFile(dir, name)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return errPersonalProviderAPIKey
	}
	if file != nil {
		_ = file.Close()
	}
	if key == "" {
		if file == nil {
			return nil
		}
		if err := unix.Unlinkat(int(dir.Fd()), name, 0); err != nil {
			return errPersonalProviderAPIKey
		}
	} else if err := replacePersonalProviderKeyFile(dir, name, key); err != nil {
		return errPersonalProviderAPIKey
	}
	if err := dir.Sync(); err != nil {
		return errPersonalProviderAPIKey
	}
	return nil
}

func replacePersonalProviderKeyFile(dir *os.File, name, key string) error {
	tmp := "." + name + "." + rand.Text()
	fd, err := unix.Openat(int(dir.Fd()), tmp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Unlinkat(int(dir.Fd()), tmp, 0) }()
	file := os.NewFile(uintptr(fd), "temporary personal provider key")
	_, err = file.WriteString(key)
	if err == nil {
		err = file.Chmod(0o600)
	}
	if err == nil {
		err = file.Sync()
	}
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	return unix.Renameat(int(dir.Fd()), tmp, int(dir.Fd()), name)
}
