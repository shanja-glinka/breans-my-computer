package personalkey

import (
	"bytes"
	"context"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
)

const (
	envelopeFile = "device-v2.json"
	deviceFile   = "device-key.json"
	machine      = "machine"
	telegram     = "telegram"
	provider     = "provider"
)

type envelope struct {
	ID        string
	Backend   string
	Protected []byte
	Keys      map[string][]byte
}

type protector interface {
	create(*envelope, []byte) error
	read(envelope) ([]byte, error)
}

type operatingSystem struct{}

func systemInput(input []byte, program string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, program, args...) //nolint:gosec // absolute system executables only
	cmd.Stdin = bytes.NewReader(input)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LANG=C"}
	for _, name := range []string{"HOME", "USER", "LOGNAME", "XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS"} {
		if value := os.Getenv(name); value != "" {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
	}
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil || out.Len() > 16384 {
		return nil, ErrUnavailable
	}
	return out.Bytes(), nil
}

const service = "com.breans.my-computer.vault.v2"

func (operatingSystem) create(e *envelope, key []byte) error {
	password := hex.EncodeToString(key)
	switch runtime.GOOS {
	case "darwin":
		// Only random hex and constants enter the security interpreter. No secret in argv.
		e.Backend = "keychain"
		_, err := systemInput([]byte("add-generic-password -s "+service+" -a "+e.ID+" -w "+password+"\n"), "/usr/bin/security", "-i")
		return err
	case "linux":
		// A machine with a TPM must not silently downgrade if it is unavailable.
		option := "host"
		if _, err := os.Stat("/sys/class/tpm/tpm0"); !errors.Is(err, os.ErrNotExist) {
			option = "host+tpm2"
		}
		protected, err := systemInput([]byte(password), "/usr/bin/systemd-creds", "--user", "--no-ask-password", "--name=breans-"+e.ID, "--with-key="+option, "encrypt", "-", "-")
		if err == nil && len(protected) > 0 {
			e.Backend = systemdProtection(protected)
			if e.Backend == "" || (option == "host+tpm2" && e.Backend != "systemd-host+tpm2") {
				return ErrUnavailable
			}
			e.Protected = protected
			return nil
		}
		if option != "host" {
			return ErrUnavailable
		}
		e.Backend = "secret-service"
		_, err = systemInput([]byte(password), "/usr/bin/secret-tool", "store", "--label=Breans My Computer", "service", service, "account", e.ID)
		return err
	default:
		return ErrUnavailable
	}
}

// systemdProtection checks the user-scoped format actually returned by the
// credentials service. Unprivileged IPC may pick a different key from the
// command-line preference. Unknown and unscoped formats fail closed.
// Format IDs: systemd src/shared/creds-util.h, CRED_AES256_GCM_*_SCOPED.
func systemdProtection(protected []byte) string {
	decoded, err := base64.StdEncoding.DecodeString(string(bytes.TrimSpace(protected)))
	if err != nil || len(decoded) < 16 {
		return ""
	}
	switch hex.EncodeToString(decoded[:16]) {
	case "55b9ed1d38594d43a8319d2ebb332ac6":
		return "systemd-host"
	case "ef4ac13679a9480ea7db68897f9f165d", "adbc4ca3efb64201ba881b6f2e4095ea", "2a1f877a4275431ab3f9ed1f5d8f6601":
		return "systemd-host+tpm2"
	default:
		return ""
	}
}

func (operatingSystem) read(e envelope) ([]byte, error) {
	var raw []byte
	var err error
	switch e.Backend {
	case "keychain":
		raw, err = systemInput(nil, "/usr/bin/security", "find-generic-password", "-s", service, "-a", e.ID, "-w")
	case "secret-service":
		raw, err = systemInput(nil, "/usr/bin/secret-tool", "lookup", "service", service, "account", e.ID)
	case "systemd-host", "systemd-host+tpm2":
		if systemdProtection(e.Protected) != e.Backend {
			return nil, ErrUnavailable
		}
		raw, err = systemInput(e.Protected, "/usr/bin/systemd-creds", "--user", "--no-ask-password", "--name=breans-"+e.ID, "decrypt", "-", "-")
	default:
		return nil, ErrUnavailable
	}
	if err != nil {
		return nil, ErrUnavailable
	}
	defer clear(raw)
	key, err := hex.DecodeString(string(bytes.TrimSpace(raw)))
	if err != nil || len(key) != 32 {
		return nil, ErrUnavailable
	}
	return key, nil
}

func (e envelope) aad(purpose string) []byte {
	return []byte(service + ":" + e.ID + ":" + e.Backend + ":" + purpose)
}

func newEnvelope(p protector) (envelope, error) {
	secret := make([]byte, 32)
	defer clear(secret)
	rand.Read(secret)
	id := make([]byte, 24)
	rand.Read(id)
	e := envelope{ID: hex.EncodeToString(id), Keys: map[string][]byte{}}
	if p.create(&e, secret) != nil {
		return envelope{}, ErrUnavailable
	}
	actual, err := p.read(e)
	defer clear(actual)
	if err != nil || !bytes.Equal(actual, secret) {
		return envelope{}, ErrUnavailable
	}
	aead, err := aeadFor(secret)
	if err != nil {
		return envelope{}, err
	}
	for _, purpose := range []string{machine, telegram, provider, variablePurpose} {
		key, nonce := make([]byte, 32), make([]byte, aead.NonceSize())
		rand.Read(key)
		rand.Read(nonce)
		e.Keys[purpose] = aead.Seal(nonce, nonce, key, e.aad(purpose))
		clear(key)
	}
	return e, nil
}

func (e envelope) open(p protector, purpose string) ([]byte, error) {
	aead, err := e.wrapper(p)
	if err != nil {
		return nil, err
	}
	return e.unwrap(aead, purpose)
}

func (e envelope) wrapper(p protector) (cipher.AEAD, error) {
	if id, err := hex.DecodeString(e.ID); err != nil || len(id) != 24 {
		return nil, ErrUnavailable
	}
	secret, err := p.read(e)
	defer clear(secret)
	if err != nil || len(secret) != 32 {
		return nil, ErrUnavailable
	}
	return aeadFor(secret)
}

func (e envelope) unwrap(aead cipher.AEAD, purpose string) ([]byte, error) {
	sealed := e.Keys[purpose]
	if len(sealed) != aead.NonceSize()+aead.Overhead()+32 {
		return nil, ErrUnavailable
	}
	key, err := aead.Open(nil, sealed[:aead.NonceSize()], sealed[aead.NonceSize():], e.aad(purpose))
	if err != nil {
		return nil, ErrUnavailable
	}
	return key, nil
}

func readPrivate(path string, limit int64) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0) //nolint:gosec // private file with final link refused
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return nil, ErrUnavailable
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) != os.Getuid() || stat.Nlink != 1 {
		return nil, ErrUnavailable
	}
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(raw)) > limit {
		return nil, ErrUnavailable
	}
	return raw, nil
}

func deviceKey(root, purpose string, create bool, p protector) ([]byte, error) {
	if err := checkRoot(root, create); err != nil {
		return nil, err
	}
	path := filepath.Join(root, envelopeFile)
	raw, err := readPrivate(path, 32768)
	if errors.Is(err, os.ErrNotExist) && create {
		if _, err := os.Lstat(filepath.Join(root, deviceFile)); !errors.Is(err, os.ErrNotExist) {
			return nil, ErrUnavailable
		}
		e, err := newEnvelope(p)
		if err != nil {
			return nil, err
		}
		raw, err = json.Marshal(e)
		if err != nil || writePrivate(root, path, raw, false) != nil {
			return nil, ErrUnavailable
		}
	} else if err != nil {
		return nil, ErrUnavailable
	}
	var e envelope
	if json.Unmarshal(raw, &e) != nil {
		return nil, ErrUnavailable
	}
	return e.open(p, purpose)
}

// writePrivate syncs the private temporary file before publishing the complete entry.
func writePrivate(root, path string, raw []byte, replace bool) error {
	return writePrivateContext(context.Background(), root, path, raw, replace)
}

// Check the individual command after syncing its temporary file, under the
// vault lock. Once published, a cancellation must wait for the real outcome.
func writePrivateContext(ctx context.Context, root, path string, raw []byte, replace bool) error {
	f, err := os.CreateTemp(root, ".vault-*")
	if err != nil {
		return ErrUnavailable
	}
	defer func() { _ = os.Remove(f.Name()) }()
	_, err = f.Write(raw)
	if errors.Join(err, f.Sync(), f.Close()) != nil {
		return ErrUnavailable
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if replace {
		err = os.Rename(f.Name(), path)
	} else {
		err = os.Link(f.Name(), path)
	}
	if err != nil {
		return ErrUnavailable
	}
	if !replace && os.Remove(f.Name()) != nil {
		return ErrUnavailable
	}
	dir, err := os.Open(root) //nolint:gosec // private directory validated by caller
	if err != nil {
		return ErrUnavailable
	}
	if errors.Join(dir.Sync(), dir.Close()) != nil {
		return ErrUnavailable
	}
	return nil
}

// Open chooses only the configured vault. Creation is exclusive to explicit provisioning.
func Open(root, id string, managed func() (map[string][]byte, error), create bool) (*Store, error) {
	if id == config.DeviceVaultID {
		key, err := deviceKey(root, machine, create, operatingSystem{})
		if err != nil {
			return nil, err
		}
		return &Store{root: root, keyID: id, keys: map[string][]byte{id: key}, file: deviceFile}, nil
	}
	keys, err := managed()
	if err != nil {
		return nil, err
	}
	return New(root, id, keys)
}
