package credentialvault

import (
	"context"
	"errors"
	"fmt"
	"sync"
)

// Legacy reads the retired vault's active logins for the one-time migration into
// the login folders (IMPL-059, D-92 item 9). It opens the sealed state and its keys
// lazily, on the first Active call, so a host with nothing to migrate needs no key.
// Its errors name no file and no key: they wrap the fixed causes of this package.
type Legacy struct {
	root       string
	keyID      string
	keys       func() (map[string][]byte, error)
	principals map[string]Principal
	// runtime is the vault's lease directory (see WithLeases); empty when not consulted.
	runtime string

	mu  sync.Mutex
	imp *Importer
}

// NewLegacy builds the reader of the sealed state at root. keys supplies the
// keyring on demand; principals is the registry of exact auth file names.
func NewLegacy(root, keyID string, keys func() (map[string][]byte, error), principals map[string]Principal) *Legacy {
	return &Legacy{root: root, keyID: keyID, keys: keys, principals: principals}
}

// Present reports whether sealed legacy state exists at the root. A cancelled start
// reports none, so no key is read for it.
func (l *Legacy) Present(ctx context.Context) bool {
	if ctx.Err() != nil {
		return false
	}
	return Present(l.root)
}

// Check reports whether sealed legacy state exists, and fails when that cannot be told: a cancelled
// context, a root that cannot be inspected or listed. A root that does not exist (or an empty one)
// is a definite "no vault": (false, nil). The lease sweep relies on the difference.
func (l *Legacy) Check(ctx context.Context) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	return State(l.root)
}

// Active returns the version and auth files of principal's active generation, or
// an empty version when the vault holds none for it. The state is opened, and the
// keys read, only on the first call.
func (l *Legacy) Active(ctx context.Context, principal string) (version string, files map[string][]byte, err error) {
	if cerr := ctx.Err(); cerr != nil {
		return "", nil, cerr
	}
	imp, err := l.open(ctx)
	if err != nil {
		return "", nil, err
	}
	gen, err := imp.Active(principal)
	if errors.Is(err, ErrNoGeneration) {
		return "", nil, nil
	}
	if err != nil {
		return "", nil, fmt.Errorf("legacy login: %w", ErrUnavailable)
	}
	files = make(map[string][]byte, len(gen.Files))
	for _, f := range gen.Files {
		files[f.Name] = f.Data
	}
	return gen.Version, l.freshest(l.principals[principal], files), nil
}

// open validates the keys and opens the state. A successful open is kept for the
// run; a failure is returned to each caller, so every principal that needs the
// vault reports the same fixed cause.
func (l *Legacy) open(ctx context.Context) (*Importer, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.imp != nil {
		return l.imp, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	keys, err := l.keys()
	if err != nil {
		return nil, fmt.Errorf("legacy keyring: %w", ErrUnavailable)
	}
	imp, err := Open(Config{Root: l.root, KeyID: l.keyID, Keys: keys, Principals: l.principals})
	if err != nil {
		return nil, fmt.Errorf("legacy state: %w", ErrUnavailable)
	}
	l.imp = imp
	return imp, nil
}

// Close releases the opened state, if any.
func (l *Legacy) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.imp == nil {
		return nil
	}
	err := l.imp.Close()
	l.imp = nil
	return err
}
