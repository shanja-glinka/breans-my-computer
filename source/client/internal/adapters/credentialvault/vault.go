// Package credentialvault reads the sealed provider credentials that the
// encrypted vault kept before the per-principal login folders (IMPL-059,
// D-92 item 9). It is a read-only importer: it opens the state, authenticates and
// decrypts the active generation of one principal, and writes nothing. Nothing
// else in the host worker uses it; the one-time migration into the login folder
// is its only consumer.
package credentialvault

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	maxState    = 8 << 20
	maxMaterial = 1 << 20
)

// ErrUnavailable reports a safe importer failure without exposing material or keys.
var ErrUnavailable = errors.New("credential vault unavailable")

// ErrNoGeneration reports a principal whose vault holds no active generation.
var ErrNoGeneration = errors.New("credential vault has no active generation")

// Principal selects the required credential file and optional official auth files.
type Principal struct {
	// File is the required official credential basename.
	File string
	// Optional contains additional official auth basenames, never directories.
	Optional []string
}

// Config names the sealed state and the keyring that can open it. Keys holds
// the current key and any explicitly retained previous keys.
type Config struct {
	// Root is the vault state directory written by earlier releases.
	Root string
	// KeyID selects the current encryption key; it must be in Keys.
	KeyID string
	// Keys maps key ids to 32-byte AES keys.
	Keys map[string][]byte
	// Principals is the bounded registry of exact auth file names.
	Principals map[string]Principal
}

// File is one official auth file of a generation, decrypted in memory.
type File struct {
	Name string `json:"name"`
	Data []byte `json:"data"`
}

// Generation is the decrypted active generation of one principal.
type Generation struct {
	// Version is the semantic version the vault announced for it.
	Version string
	Files   []File
}

// Importer opens sealed state read-only. It holds no lock and never writes.
type Importer struct {
	cfg  Config
	root *os.Root
	aead map[string]cipher.AEAD
}

// sealed is the on-disk form of one encrypted slot.
type sealed struct {
	Version    string `json:"version"`
	KeyID      string `json:"keyId"`
	Nonce      []byte `json:"nonce"`
	Ciphertext []byte `json:"ciphertext"`
}

// stored is the part of a persisted state record the importer needs.
type stored struct {
	Principal string  `json:"principal"`
	Active    *sealed `json:"Active"`
}

// Present reports whether root holds sealed state: a directory with at least one
// principal state file. An empty directory, which provisioning creates on every
// host, has nothing to migrate and needs no key.
func Present(root string) bool {
	present, err := State(root)
	return err == nil && present
}

// State is [Present] with the difference between "nothing there" and "cannot be checked": a root
// that does not exist, or an empty directory, reports (false, nil); a root that is a link or not a
// directory, or that cannot be listed or inspected for any other reason, reports an error. A caller
// that deletes something on the strength of "no vault" must use State, not Present.
func State(root string) (bool, error) {
	info, err := os.Lstat(root)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, errors.New("legacy state cannot be inspected")
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return false, errors.New("legacy state root is not a directory")
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return false, errors.New("legacy state cannot be listed")
	}
	for _, e := range entries {
		if stateFile.MatchString(e.Name()) && e.Type().IsRegular() {
			return true, nil
		}
	}
	return false, nil
}

// Open validates the registry and keys and opens the state directory for reading.
func Open(cfg Config) (*Importer, error) {
	if cfg.KeyID == "" || len(cfg.Principals) == 0 || len(cfg.Principals) > 128 || len(cfg.Keys) > 9 || !filepath.IsAbs(cfg.Root) {
		return nil, ErrUnavailable
	}
	aeads := map[string]cipher.AEAD{}
	for id, key := range cfg.Keys {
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
		aeads[id] = aead
	}
	if aeads[cfg.KeyID] == nil {
		return nil, ErrUnavailable
	}
	for id, p := range cfg.Principals {
		if id == "" || len(id) > 200 || !validName(p.File) {
			return nil, ErrUnavailable
		}
		seen := map[string]bool{p.File: true}
		for _, name := range p.Optional {
			if !validName(name) || seen[name] {
				return nil, ErrUnavailable
			}
			seen[name] = true
		}
	}
	if info, err := os.Lstat(cfg.Root); err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, ErrUnavailable
	}
	root, err := os.OpenRoot(cfg.Root)
	if err != nil {
		return nil, ErrUnavailable
	}
	return &Importer{cfg: cfg, root: root, aead: aeads}, nil
}

// Close releases the state directory handle.
func (i *Importer) Close() error { return i.root.Close() }

// Active authenticates and decrypts the active generation of principal id.
// It returns [ErrNoGeneration] when the principal never had a sealed login.
// Pending or interrupted operations do not change the active slot, so they are ignored.
func (i *Importer) Active(id string) (Generation, error) {
	if _, ok := i.cfg.Principals[id]; !ok {
		return Generation{}, ErrUnavailable
	}
	info, err := i.root.Lstat(name(id))
	if errors.Is(err, os.ErrNotExist) {
		return Generation{}, ErrNoGeneration
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxState {
		return Generation{}, ErrUnavailable
	}
	raw, err := i.readBounded(name(id))
	if err != nil {
		return Generation{}, ErrUnavailable
	}
	var s stored
	if json.Unmarshal(raw, &s) != nil || s.Principal != id {
		return Generation{}, ErrUnavailable
	}
	if s.Active == nil || s.Active.Version == "" {
		return Generation{}, ErrNoGeneration
	}
	files, err := i.decrypt(id, s.Active)
	if err != nil {
		return Generation{}, err
	}
	return Generation{Version: s.Active.Version, Files: files}, nil
}

// readBounded reads one regular state file inside the root, never beyond maxState.
func (i *Importer) readBounded(file string) ([]byte, error) {
	f, err := i.root.Open(file)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(io.LimitReader(f, maxState+1))
	if err != nil || len(raw) > maxState {
		return nil, ErrUnavailable
	}
	return raw, nil
}

// decrypt authenticates one active slot and checks that it holds only the registered auth files.
func (i *Importer) decrypt(id string, s *sealed) ([]File, error) {
	a := i.aead[s.KeyID]
	if a == nil || len(s.Nonce) != a.NonceSize() {
		return nil, ErrUnavailable
	}
	raw, err := a.Open(nil, s.Nonce, s.Ciphertext, aad(id, "active", s.Version, s.KeyID))
	if err != nil {
		return nil, ErrUnavailable
	}
	defer clear(raw)
	var files []File
	if json.Unmarshal(raw, &files) != nil || !i.validFiles(id, files) {
		return nil, ErrUnavailable
	}
	return files, nil
}

// validFiles accepts exactly the registered names, each once, with the required file present.
func (i *Importer) validFiles(id string, files []File) bool {
	p := i.cfg.Principals[id]
	allowed := map[string]bool{p.File: true}
	for _, n := range p.Optional {
		allowed[n] = true
	}
	seen := map[string]bool{}
	total := 0
	for _, f := range files {
		if !allowed[f.Name] || seen[f.Name] || len(f.Data) == 0 {
			return false
		}
		seen[f.Name] = true
		total += len(f.Data)
	}
	return seen[p.File] && total <= maxMaterial
}

func validName(name string) bool {
	return name != "" && name != "." && name != ".." && len(name) < 128 && filepath.Base(name) == name && !strings.ContainsAny(name, "/\\\x00")
}

// stateFile matches the name of a principal state file: a hex SHA-256 of its id.
var stateFile = regexp.MustCompile(`^[0-9a-f]{64}\.json$`)

// name is the state file of a principal: the hash of its id.
func name(id string) string {
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:]) + ".json"
}

// aad binds a slot to its principal, slot, version and key, as the vault wrote it.
func aad(id, slot, version, key string) []byte {
	b, _ := json.Marshal([]string{"provider-vault-v1", id, slot, version, key})
	return b
}
