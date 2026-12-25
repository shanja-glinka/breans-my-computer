package hostworker

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/providerlogins"
)

// loginRegistryName is the file that keeps the provider logins of a personal computer under its state root (IMPL-084 D-192).
const loginRegistryName = "provider-logins.json"

// loginLockName is the lock that serializes the writes of the worker and of the program's local actions, which are separate
// processes.
const loginLockName = "provider-logins.lock"

// loginRegistryVersion is the layout version of the file; a file of another version is moved aside like a damaged one.
const loginRegistryVersion = 1

// loginSaltBytes is the size of the salt that derives candidate IDs from paths. The salt never leaves the host.
const loginSaltBytes = 32

// defaultLoginLabel is the label of the login that runs the command the program used before provider logins existed.
const defaultLoginLabel = "default"

// defaultVersionTimeout bounds the --version run of a snapshot of a login command (IMPL-084 D-192, decision r5).
const defaultVersionTimeout = 10 * time.Second

// errNoLogin reports an identifier that no login of the registry has.
var errNoLogin = errors.New("no provider login has that identifier")

// errNoOperation refuses to record an outcome for an operation without an identifier: nothing could match it.
var errNoOperation = errors.New("a provider logins outcome names its operation")

// errLoginFileDamaged reports a registry file that does not decode or does not satisfy the rules of the registry.
var errLoginFileDamaged = errors.New("provider logins file is damaged")

// LoginRegistryConfig configures [OpenLoginRegistry].
type LoginRegistryConfig struct {
	// Root is the state root of the computer (HOST_STATE_ROOT); the registry is Root/provider-logins.json.
	Root string
	// Executors are the executors the worker runs. Each gets its default login the first time it is seen; nil adds none.
	Executors []string
	// Programs name, per executor, the command its default login runs (the base name of its binary, such as claude or codex): the report
	// shows it as the name of the primary account, so the sign-in command the window builds is the real program (IMPL-087 F06). An
	// executor without one is shown by its own name.
	Programs map[string]string
	// ProgramPaths name, per executor, the path its default login is invoked by as the worker was configured (HOST_CLAUDE_BIN,
	// HOST_CODEX_BIN): an absolute path, or a bare name looked up in Path. A candidate invoked by the same path is the default login itself
	// (claude-work-2 started as the primary command) and is not offered again (IMPL-087 live r3); the link's target is never compared, since
	// a wrapper chooses its login by the name it is invoked by. An executor without one compares only its command logins.
	ProgramPaths map[string]string
	// Home is the owner's home directory; candidates and the directories they lie in must lie under it.
	Home string
	// Path lists the directories the program searches for commands; the ones under Home are scanned.
	Path []string
	// OutsidePath is a directory of Path the computer scans although the PATH its program was started with lacks it, ~/.local/bin (IMPL-087
	// r3 D03): a command login found there is reported as such, so the window names its sign-in command by that directory. Empty when the
	// PATH has it.
	OutsidePath string
	// UID is the user ID the files and directories of candidates must belong to.
	UID int
	// Version runs a snapshot of a login command with --version. It is needed only to add a command login.
	Version VersionProbe
	// VersionTimeout bounds one Version run; zero means ten seconds.
	VersionTimeout time.Duration
	// Log receives the warnings of the registry; nil discards them.
	Log *slog.Logger
	// Now is the clock; nil uses time.Now.
	Now func() time.Time
}

// providerLoginsFile is the on-disk form of the registry. Seeded names the executors whose default login was created once, so that a
// default the owner removed does not come back. Salt derives candidate IDs from paths.
type providerLoginsFile struct {
	Version  int                     `json:"version"`
	Salt     string                  `json:"salt"`
	Seeded   []string                `json:"seeded"`
	Registry providerlogins.Registry `json:"registry"`
}

// fileStamp identifies one version of the registry file, so that a change another process made is read again.
type fileStamp struct {
	ino   uint64
	size  int64
	mtime int64
}

// LoginRegistry is the provider logins of this computer. It keeps the registry in memory, writes every change to disk
// atomically (a temporary file with mode 0600, fsync, rename, fsync of the directory), and reads the file again when another
// process changed it. Changes go through [LoginRegistry.Update] under a lock on the file, so the worker and a local action
// never overwrite each other. It is safe for concurrent use.
type LoginRegistry struct {
	cfg      LoginRegistryConfig
	path     string
	lockPath string

	mu         sync.Mutex
	salt       string
	seeded     []string
	reg        providerlogins.Registry
	stamp      fileStamp
	candidates []Candidate
	turns      *LoginTurns
	// live is, per executor, the login its live loop runs on; it is kept in memory only.
	live map[string]string
}

// SetLive records the login the live loop of executor runs its conversations on. The report marks it with liveLoop.
func (r *LoginRegistry) SetLive(executor, loginID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.live == nil {
		r.live = map[string]string{}
	}
	r.live[executor] = loginID
}

// liveLogin returns the ID of the login the live loop of executor runs on, "" when it runs on none.
func (r *LoginRegistry) liveLogin(executor string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.live[executor]
}

// OpenLoginRegistry reads the registry under cfg.Root or creates it. A file that does not decode is moved aside as
// provider-logins.json.bad and the registry starts from the defaults; the warning names no path. Each executor in
// cfg.Executors that has not been seen before gets its default login, which runs the command the program uses now.
func OpenLoginRegistry(cfg LoginRegistryConfig) (*LoginRegistry, error) {
	if cfg.Root == "" {
		return nil, errors.New("provider logins: no state root")
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	if cfg.VersionTimeout <= 0 {
		cfg.VersionTimeout = defaultVersionTimeout
	}
	r := &LoginRegistry{cfg: cfg, path: filepath.Join(cfg.Root, loginRegistryName), lockPath: filepath.Join(cfg.Root, loginLockName), turns: NewLoginTurns()}
	f, stamp, found, err := readLoginFile(r.path)
	switch {
	case errors.Is(err, errLoginFileDamaged):
		cfg.Log.Warn("provider logins file is damaged; it is moved aside and the logins start from the defaults")
		if rerr := os.Rename(r.path, r.path+".bad"); rerr != nil {
			cfg.Log.Warn("provider logins file could not be moved aside; it is replaced on the next change")
		}
		found = false
	case err != nil:
		return nil, err
	}
	if !found {
		salt, serr := randomHex(loginSaltBytes)
		if serr != nil {
			return nil, serr
		}
		f = providerLoginsFile{Version: loginRegistryVersion, Salt: salt}
	}
	f.Registry = normalizeRegistry(f.Registry)
	seeded, err := seedDefaults(&f, cfg.Executors)
	if err != nil {
		return nil, err
	}
	r.salt, r.seeded, r.reg = f.Salt, f.Seeded, f.Registry
	if !found || seeded {
		if err := writeLoginFile(r.path, f); err != nil {
			return nil, err
		}
		stamp = stampOf(r.path)
	}
	r.stamp = stamp
	return r, nil
}

// Snapshot returns the registry as it stands on disk, read again when another process changed the file. The result shares no
// storage with the registry; a file that cannot be read leaves the last known registry in use and logs a warning.
func (r *LoginRegistry) Snapshot() providerlogins.Registry {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.reloadLocked(); err != nil {
		r.cfg.Log.Warn("provider logins file cannot be read; the last known logins are used")
	}
	return cloneRegistry(r.reg)
}

// Update applies fn to a copy of the registry and writes the copy to disk atomically under the lock on the file. When fn
// returns an error, or the file cannot be written, the registry and the file stay as they were. The registry is read again
// from disk first, so a change another process made is not overwritten.
func (r *LoginRegistry) Update(fn func(*providerlogins.Registry) error) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return withFileLock(r.lockPath, func() error {
		if err := r.reloadLocked(); err != nil {
			return err
		}
		next := cloneRegistry(r.reg)
		if err := fn(&next); err != nil {
			return err
		}
		f := providerLoginsFile{Version: loginRegistryVersion, Salt: r.salt, Seeded: r.seeded, Registry: next}
		if err := writeLoginFile(r.path, f); err != nil {
			return err
		}
		r.reg = next
		r.stamp = stampOf(r.path)
		return nil
	})
}

// Logins returns the logins of executor in priority order, enabled or not.
func (r *LoginRegistry) Logins(executor string) []providerlogins.Login {
	reg := r.Snapshot()
	var out []providerlogins.Login
	for _, l := range reg.Logins {
		if l.Executor == executor {
			out = append(out, l)
		}
	}
	return out
}

// Login returns the login with id; ok is false when there is none.
func (r *LoginRegistry) Login(id string) (providerlogins.Login, bool) {
	reg := r.Snapshot()
	i := indexLogin(reg.Logins, id)
	if i < 0 {
		return providerlogins.Login{}, false
	}
	return reg.Logins[i], true
}

// reloadLocked reads the file again when its stamp differs from the one this registry last wrote or read. A file that is
// gone keeps the registry in memory. The attempt IDs of the registry are not in the file, so a reload forgets them.
func (r *LoginRegistry) reloadLocked() error {
	if stampOf(r.path) == r.stamp {
		return nil
	}
	f, stamp, found, err := readLoginFile(r.path)
	if err != nil {
		return err
	}
	if !found {
		r.stamp = stamp
		return nil
	}
	r.salt, r.seeded = f.Salt, f.Seeded
	r.reg = normalizeRegistry(f.Registry)
	r.stamp = stamp
	return nil
}

// scanInputs returns what a scan of the candidates reads from the registry.
func (r *LoginRegistry) scanInputs() (home string, uid int, salt string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cfg.Home, r.cfg.UID, r.salt
}

// seedDefaults gives each executor that has not been seen before its default login, restores a missing default of an executor seen
// before as switched off, and reports whether it added any.
func seedDefaults(f *providerLoginsFile, executors []string) (bool, error) {
	changed := false
	for _, ex := range executors {
		seen := slices.Contains(f.Seeded, ex)
		if seen && hasPrimary(f.Registry, ex) {
			continue
		}
		if seen && countLogins(f.Registry, ex) >= providerlogins.MaxLogins {
			// A full list of an older release with no primary (IMPL-087 r2 F06): the primary is never lost, so the spare of the lowest
			// priority — the last switched-off one, or else the last one — gives up its place. Its command stays on the computer, and the
			// window offers it again as a found account the owner can add back.
			dropLastSpare(&f.Registry, ex)
		}
		id, err := randomHex(16)
		if err != nil {
			return changed, err
		}
		// A registry of an older release whose owner removed the primary login gets it back switched off (IMPL-087 F06): the primary
		// cannot be removed any more, and it does not run turns until the owner turns it on.
		f.Registry.Logins = append(f.Registry.Logins, providerlogins.Login{
			ID: id, Executor: ex, Kind: providerlogins.KindDefault, Label: defaultLoginLabel, Generation: 1, Enabled: !seen,
		})
		if !seen {
			f.Seeded = append(f.Seeded, ex)
		}
		changed = true
	}
	return changed, nil
}

// dropLastSpare removes from reg the spare login of executor with the lowest priority: the last switched-off one in the owner's order, or
// the last one when all are on, with its health. It is called only for an executor that has no primary.
func dropLastSpare(reg *providerlogins.Registry, executor string) {
	last, lastOff := -1, -1
	for i, l := range reg.Logins {
		if l.Executor != executor || l.Kind == providerlogins.KindDefault {
			continue
		}
		last = i
		if !l.Enabled {
			lastOff = i
		}
	}
	if lastOff >= 0 {
		last = lastOff
	}
	if last < 0 {
		return
	}
	delete(reg.Health, reg.Logins[last].ID)
	reg.Logins = slices.Delete(reg.Logins, last, last+1)
}

// hasPrimary reports whether reg holds the primary (default) login of executor.
func hasPrimary(reg providerlogins.Registry, executor string) bool {
	return slices.ContainsFunc(reg.Logins, func(l providerlogins.Login) bool {
		return l.Executor == executor && l.Kind == providerlogins.KindDefault
	})
}

// countLogins returns how many logins of executor reg holds.
func countLogins(reg providerlogins.Registry, executor string) int {
	n := 0
	for _, l := range reg.Logins {
		if l.Executor == executor {
			n++
		}
	}
	return n
}

// readLoginFile reads the registry file. A missing file is found false with no error; a file that does not satisfy the rules of
// the file is errLoginFileDamaged. The stamp is taken before the read, so a change made during the read is seen next time.
func readLoginFile(path string) (providerLoginsFile, fileStamp, bool, error) {
	stamp := stampOf(path)
	raw, err := os.ReadFile(path) //nolint:gosec // the registry file of this computer's state root
	if errors.Is(err, fs.ErrNotExist) {
		return providerLoginsFile{}, fileStamp{}, false, nil
	}
	if err != nil {
		return providerLoginsFile{}, fileStamp{}, false, err
	}
	var f providerLoginsFile
	if json.Unmarshal(raw, &f) != nil || !validLoginFile(f) {
		return providerLoginsFile{}, fileStamp{}, false, errLoginFileDamaged
	}
	return f, stamp, true, nil
}

// validLoginFile reports whether f satisfies the rules of the registry: the version, the salt, the login IDs, labels and kinds, and
// at most [providerlogins.MaxLogins] logins for each executor.
func validLoginFile(f providerLoginsFile) bool {
	if f.Version != loginRegistryVersion || !validHex(f.Salt, 2*loginSaltBytes) {
		return false
	}
	ids := map[string]bool{}
	count := map[string]int{}
	for _, l := range f.Registry.Logins {
		if !providerlogins.ValidID(l.ID) || ids[l.ID] || !providerlogins.ValidLabel(l.Label) || !l.Kind.Valid() || l.Executor == "" || l.Generation < 1 {
			return false
		}
		ids[l.ID] = true
		count[l.Executor]++
		if count[l.Executor] > providerlogins.MaxLogins {
			return false
		}
	}
	return true
}

// writeLoginFile writes f to path atomically: a temporary file in the same directory, fsync, rename, then fsync of the
// directory. The file gets mode 0600.
func writeLoginFile(path string, f providerLoginsFile) error {
	raw, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, loginRegistryName+".*.tmp")
	if err != nil {
		return err
	}
	renamed := false
	defer func() {
		if !renamed {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	renamed = true
	return syncDir(dir)
}

// syncDir makes the directory entries of dir durable.
func syncDir(dir string) error {
	d, err := os.Open(dir) //nolint:gosec // the state root of this computer
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}

// withFileLock runs fn while it holds an exclusive lock on the file at path, so that writers in other processes wait.
func withFileLock(path string, fn func() error) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600) //nolint:gosec // the lock file of this computer's state root
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }()
	return fn()
}

// stampOf returns the stamp of the file at path, or the zero stamp when there is no such file.
func stampOf(path string) fileStamp {
	fi, err := os.Stat(path)
	if err != nil {
		return fileStamp{}
	}
	st := fileStamp{size: fi.Size(), mtime: fi.ModTime().UnixNano()}
	if sys, ok := fi.Sys().(*syscall.Stat_t); ok {
		st.ino = uint64(sys.Ino)
	}
	return st
}

// cloneRegistry returns a registry that shares no mutable storage with reg.
func cloneRegistry(reg providerlogins.Registry) providerlogins.Registry {
	out := reg
	out.Logins = slices.Clone(reg.Logins)
	out.Health = maps.Clone(reg.Health)
	out.LastSwitch = maps.Clone(reg.LastSwitch)
	out.LastChosen = maps.Clone(reg.LastChosen)
	out.LastSucceeded = maps.Clone(reg.LastSucceeded)
	out.Ops = slices.Clone(reg.Ops)
	out.Circles = make(map[string]providerlogins.Circle, len(reg.Circles))
	for k, c := range reg.Circles {
		c.Visited = slices.Clone(c.Visited)
		out.Circles[k] = c
	}
	return normalizeRegistry(out)
}

// normalizeRegistry gives the maps of reg their storage, so that the registry can be written to.
func normalizeRegistry(reg providerlogins.Registry) providerlogins.Registry {
	if reg.Health == nil {
		reg.Health = map[string]providerlogins.Health{}
	}
	if reg.LastSwitch == nil {
		reg.LastSwitch = map[string]providerlogins.Switch{}
	}
	if reg.LastChosen == nil {
		reg.LastChosen = map[string]string{}
	}
	if reg.LastSucceeded == nil {
		reg.LastSucceeded = map[string]string{}
	}
	if reg.Circles == nil {
		reg.Circles = map[string]providerlogins.Circle{}
	}
	return reg
}

// indexLogin returns the position of the login with id in logins, or -1.
func indexLogin(logins []providerlogins.Login, id string) int {
	return slices.IndexFunc(logins, func(l providerlogins.Login) bool { return l.ID == id })
}

// storedOp returns the result recorded under operationID, when there is one.
func storedOp(reg providerlogins.Registry, operationID string) (providerlogins.OpResult, bool) {
	for _, prev := range reg.Ops {
		if prev.OperationID == operationID {
			return prev, true
		}
	}
	return providerlogins.OpResult{}, false
}

// recordOp appends res to the recorded operation results of reg and keeps the last [providerlogins.MaxOps].
func recordOp(reg *providerlogins.Registry, res providerlogins.OpResult) {
	reg.Ops = append(reg.Ops, res)
	if n := len(reg.Ops) - providerlogins.MaxOps; n > 0 {
		reg.Ops = slices.Clone(reg.Ops[n:])
	}
}

// NewOperationID returns a new operation identifier: 32 lowercase hexadecimal digits, drawn at random.
func NewOperationID() (string, error) {
	return randomHex(16)
}

// randomHex returns n random bytes as lowercase hexadecimal digits.
func randomHex(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// validHex reports whether s is exactly n lowercase hexadecimal digits.
func validHex(s string, n int) bool {
	if len(s) != n {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}
