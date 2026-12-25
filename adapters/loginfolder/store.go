package loginfolder

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/safefile"
)

// recordFile is the login record of a folder: the version of its active login.
// It holds no secret; the auth files beside it do. An empty version means no login.
const recordFile = ".breans-login.json"

// candidatesDir is the subfolder of a principal folder that holds its candidate
// login homes. The launcher accepts it as a credential home only there.
const candidatesDir = "candidates"

// maxAuthFile bounds one auth file or the record of a login folder.
const maxAuthFile = 1 << 20

// candidatePattern is the shape of a login version: "login-" and the 32 hex
// characters of the candidate's generated id.
var candidatePattern = regexp.MustCompile(`^login-[0-9a-f]{32}$`)

// Store keeps one login folder per principal. A Claude turn or work session, and a Codex run
// on a host without the launcher's login bind, run their CLI with the folder as its home:
// nothing is copied or moved, so a refresh of the provider token lands in the folder itself. A
// Codex run with the bind (IMPL-059 B2b) never enters the folder: the launcher binds the one
// login file of its credential/ folder into the run's own CLI folder. A login runs in a
// candidate home inside the principal's folder and becomes active only by Activate, which
// replaces the provider's auth files (for the v3 layout, by renaming the credential/ file) and
// then records the candidate's id as the version.
type Store struct {
	// root holds one folder per principal (HOST_PRINCIPALS_ROOT, or the state
	// directory's principals on a host without isolation).
	root string
	// migrated is the host-only directory of the migration markers, one file per
	// principal. It lies outside the principal store, so the agent cannot delete a
	// marker (T-R1).
	migrated string
	// holds is the host-only directory of the recovery holds, one file per principal
	// (see hold.go). It lies outside the principal store and survives a restart.
	holds string
	// access normalises the ownership of files the login CLI created as the agent
	// user; nil on a host without isolation, where one user owns every file.
	access Access
	// log receives the store's warnings, each with a fixed reason.
	log *slog.Logger
	// files lists per principal its auth file names: the required one first,
	// then the optional ones.
	files map[string][]string
	// shared is set on an isolated host: files are group-shared with the agent
	// user (0660 in a folder the agent owns), so the CLI it runs can read and
	// refresh them.
	shared bool
	// ids generates the candidate ids that name each login version.
	ids ports.IDGenerator
	// holdMu orders the reads and writes of the recovery holds; pending is guarded by it.
	holdMu sync.Mutex
	// pending holds, per principal, the hold obligations that are not in the hold file yet
	// (the write failed): they block the principal in memory until they are written or proven.
	pending map[string][]string
	// credential maps a Codex principal of the v3 layout to the name of its login file, which
	// lives in the principal's credential folder and is the one file bound into a run
	// (IMPL-059 B2b). A principal not in it keeps its files at the top of its folder.
	credential map[string]string
	// hostLogin maps a Claude principal of the host-refresher layout to the name of its login
	// file, which lives in the principal's host/ folder (threads 0700, file 0600) and is read and
	// refreshed by the host alone: no unit ever sees it (IMPL-059 B2b-2, redaction 5).
	hostLogin map[string]string
	// agentGID is the group of the agent user; the credential file is given to it. Zero where
	// the host has no isolation.
	agentGID int
	// checked holds, per principal, the hash of the credential file last proven to be the
	// activated account's (guarded by mu).
	checked map[string]string
	// mu guards locks and checked.
	mu sync.Mutex
	// locks orders, per principal, the activation and migration of a login
	// (exclusive) against the reads that run its CLI or rewrite its config (shared).
	locks map[string]*sync.RWMutex
}

// record is the content of the login record file.
type record struct {
	Version string `json:"version"`
	// Account is the ChatGPT account id of a shared Codex login at its activation (no secret): the
	// substitution check compares the login file's account with it (IMPL-059 B2b N11).
	Account string `json:"account,omitempty"`
}

// Config configures the store.
type Config struct {
	// Root is the absolute principal store: one folder per principal.
	Root string
	// Migrated is the absolute host-only directory of the migration markers. It must lie
	// outside Root. It is created 0700 when missing.
	Migrated string
	// Holds is the absolute host-only directory of the recovery holds. It must lie outside
	// Root and is created 0700 when missing. It defaults to login-holds beside Migrated.
	Holds string
	// Access normalises the ownership of the files that the login CLI wrote as the agent
	// user. Set on an isolated host; nil elsewhere.
	Access Access
	// Files maps each principal to its auth file names, the required one first.
	Files map[string][]string
	// Shared is set on an isolated host: login files are group-shared with the agent.
	Shared bool
	// IDs names the login versions.
	IDs ports.IDGenerator
	// Credential maps a Codex principal to its login file name; the file lives in the
	// principal's credential/ folder (threads 0700) instead of its top level (IMPL-059 B2b).
	Credential map[string]string
	// HostLogin maps a Claude principal to its login file name; the file lives in the principal's
	// host/ folder, which only the host reads (IMPL-059 B2b-2).
	HostLogin map[string]string
	// AgentGID is the agent group the credential file is given to; zero without isolation.
	AgentGID int
	// Log receives the warnings of the store; nil discards them.
	Log *slog.Logger
}

// New validates cfg and builds the store. It performs no I/O: the principal store, a
// principal's folder and the marker directory are created by the first operation that
// needs them.
func New(ctx context.Context, cfg Config) (*Store, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !filepath.IsAbs(cfg.Root) || !filepath.IsAbs(cfg.Migrated) || len(cfg.Files) == 0 || cfg.IDs == nil {
		return nil, errors.New("login folders need absolute roots, at least one principal and an id generator")
	}
	if cfg.Holds == "" {
		cfg.Holds = filepath.Join(filepath.Dir(cfg.Migrated), "login-holds")
	}
	for _, dir := range []string{cfg.Migrated, cfg.Holds} {
		if !filepath.IsAbs(dir) || strings.HasPrefix(dir, filepath.Clean(cfg.Root)+string(filepath.Separator)) {
			return nil, errors.New("host-only login state must lie outside the principal store")
		}
	}
	for principal, names := range cfg.Files {
		if !localName(principal) || len(names) == 0 {
			return nil, errors.New("login folder principal or auth file list is invalid")
		}
		for _, n := range names {
			if !localName(n) {
				return nil, errors.New("login folder auth file name is invalid")
			}
		}
	}
	log := cfg.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Store{root: cfg.Root, migrated: cfg.Migrated, holds: cfg.Holds, access: cfg.Access, log: log, files: cfg.Files, shared: cfg.Shared, ids: cfg.IDs, locks: map[string]*sync.RWMutex{}, pending: map[string][]string{}, credential: maps.Clone(cfg.Credential), hostLogin: maps.Clone(cfg.HostLogin), agentGID: cfg.AgentGID, checked: map[string]string{}}, nil
}

// localName reports whether name is one plain path element.
func localName(name string) bool {
	return name != "" && name != "." && name != ".." && filepath.Base(name) == name && !strings.ContainsAny(name, "/\\\x00")
}

// names returns the auth file names of principal, or an error for an unknown one.
func (s *Store) names(principal string) ([]string, error) {
	names, ok := s.files[principal]
	if !ok {
		return nil, errors.New("login folder principal unknown")
	}
	return names, nil
}

// Principals returns the principal ids this store serves, sorted.
func (s *Store) Principals() []string {
	out := make([]string, 0, len(s.files))
	for p := range s.files {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// fileMode is the mode of login files: group-shared with the agent on an isolated host.
func (s *Store) fileMode() fs.FileMode {
	if s.shared {
		return 0o660
	}
	return 0o600
}

// recordMode is the mode of the login record. Only the host reads it, so the agent
// gets no access to it even through its group.
const recordMode fs.FileMode = 0o600

// folderMode is the mode of a folder that holds other folders of the store: a principal
// folder and its candidates folder. On an isolated host it is 3770, the mode that
// provisioning gives them: the group of the store flows into new entries (setgid), and
// with the sticky bit the agent, a group member, can neither rename nor remove an entry
// it does not own, so a path of the store cannot be swapped under a check (D-92 item 9).
func (s *Store) folderMode() fs.FileMode {
	if s.shared {
		return 0o770 | fs.ModeSetgid | fs.ModeSticky
	}
	return 0o700
}

// candidateMode is the mode of a candidate home the host creates for a login: setgid so
// that it carries the agent's group, and group-writable so that the login CLI the agent
// runs can write its files. Chmod without the setgid bit would clear it for the folders
// made later (F1), so the bit is part of every mode that is set here.
func (s *Store) candidateMode() fs.FileMode {
	if s.shared {
		return 0o770 | fs.ModeSetgid
	}
	return 0o700
}

// lock returns the per-principal lock; the map itself is guarded by mu.
func (s *Store) lock(principal string) *sync.RWMutex {
	s.mu.Lock()
	defer s.mu.Unlock()
	rw := s.locks[principal]
	if rw == nil {
		rw = &sync.RWMutex{}
		s.locks[principal] = rw
	}
	return rw
}

// openRoot opens the principal store, creating it when the host has none yet.
func (s *Store) openRoot(ctx context.Context) (*safefile.Dir, error) {
	if err := os.MkdirAll(s.root, s.folderMode().Perm()); err != nil {
		return nil, err
	}
	return safefile.Open(ctx, s.root)
}

// principalDir opens the existing folder of principal through a handle on the
// principal store. A missing folder is fs.ErrNotExist.
func (s *Store) principalDir(ctx context.Context, principal string) (*safefile.Dir, error) {
	root, err := s.openRoot(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	return root.Subdir(ctx, principal)
}

// ensureDir creates name inside parent when it is missing and reports whether it did.
func ensureDir(ctx context.Context, parent *safefile.Dir, name string, mode fs.FileMode) error {
	exists, err := parent.Exists(ctx, name)
	if err != nil || exists {
		return err
	}
	return parent.Mkdir(ctx, name, mode)
}

// Home returns the login folder of principal and creates it when it is missing.
// The folder is the CLI home of the remaining users: a Claude turn or session, and a Codex run on
// a host without the launcher's login bind. A Codex run with the bind runs in its session's own
// home and receives the credential/ file only. A link at its place is refused.
func (s *Store) Home(ctx context.Context, principal string) (string, error) {
	if _, err := s.names(principal); err != nil {
		return "", err
	}
	root, err := s.openRoot(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()
	if err := ensureDir(ctx, root, principal, s.folderMode()); err != nil {
		return "", err
	}
	dir, err := root.Subdir(ctx, principal)
	if err != nil {
		return "", errors.New("login folder is not a plain directory")
	}
	defer func() { _ = dir.Close() }()
	return dir.Path(), nil
}

// Version reports the active login version of principal: the id of the candidate
// that was activated, or the retired vault's version after a migration. "" means no
// login, and turns are refused until one is recorded.
func (s *Store) Version(ctx context.Context, principal string) (string, error) {
	if _, err := s.names(principal); err != nil {
		return "", err
	}
	dir, err := s.principalDir(ctx, principal)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer func() { _ = dir.Close() }()
	return readRecord(ctx, dir)
}

// readRecord returns the version recorded in an open folder; no record means no login.
func readRecord(ctx context.Context, dir *safefile.Dir) (string, error) {
	raw, err := dir.Read(ctx, recordFile, maxAuthFile)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", errors.New("login record is unreadable")
	}
	var rec record
	if err := json.Unmarshal(raw, &rec); err != nil {
		return "", errors.New("login record is unreadable")
	}
	return rec.Version, nil
}

// NeedsMigration reports whether principal's login has never been recorded: it has no
// host-owned migration marker and its folder has no login record file. An activation and a
// migration both write the marker before they change any auth file, so neither a failed
// activation nor a failed migration is ever overwritten by the older vault login.
func (s *Store) NeedsMigration(ctx context.Context, principal string) (bool, error) {
	if _, err := s.names(principal); err != nil {
		return false, err
	}
	marked, err := s.isMigrated(ctx, principal)
	if err != nil || marked {
		return false, err
	}
	dir, err := s.principalDir(ctx, principal)
	if errors.Is(err, fs.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = dir.Close() }()
	present, err := dir.Exists(ctx, recordFile)
	return !present, err
}

// markers opens the host-only marker directory, creating it 0700 when missing.
func (s *Store) markers(ctx context.Context) (*safefile.Dir, error) {
	if err := mkdirPrivate(s.migrated); err != nil {
		return nil, err
	}
	return safefile.Open(ctx, s.migrated)
}

// mkdirPrivate creates a host-only directory 0700 when it is missing.
func mkdirPrivate(path string) error { return os.MkdirAll(path, 0o700) }

// isMigrated reports whether principal has its migration marker. A marker is written before
// the first auth file of a login and never removed, so a folder whose record was deleted is
// never migrated again: the vault cannot overwrite a login the host wrote (T-R1).
func (s *Store) isMigrated(ctx context.Context, principal string) (bool, error) {
	dir, err := s.markers(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = dir.Close() }()
	return dir.Exists(ctx, principal)
}

// markMigrated writes the migration marker of principal. It runs before the first auth file.
func (s *Store) markMigrated(ctx context.Context, principal string) error {
	dir, err := s.markers(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	return dir.Replace(ctx, principal, []byte("migrated\n"), 0o600)
}

// NewCandidate opens a fresh candidate home for a login of principal inside the
// principal's candidates subfolder, through handles on the principal store. Entries
// left by earlier logins are removed first, without following any of them. The version
// is "login-" and the generated id; the returned home is the candidate's path. The
// candidates folder keeps the mode that provisioning gave it: it is never chmod'ed here,
// so its setgid and sticky bits stay (F1).
func (s *Store) NewCandidate(ctx context.Context, principal string) (home, version string, err error) {
	if _, err := s.names(principal); err != nil {
		return "", "", err
	}
	if _, err := s.Home(ctx, principal); err != nil {
		return "", "", err
	}
	dir, err := s.principalDir(ctx, principal)
	if err != nil {
		return "", "", err
	}
	defer func() { _ = dir.Close() }()
	if err := ensureDir(ctx, dir, candidatesDir, s.folderMode()); err != nil {
		return "", "", err
	}
	cands, err := dir.Subdir(ctx, candidatesDir)
	if err != nil {
		return "", "", err
	}
	defer func() { _ = cands.Close() }()
	names, err := cands.Names(ctx)
	if err != nil {
		return "", "", err
	}
	for _, n := range names {
		// A stale candidate the host cannot remove (an entry the CLI left with its own
		// permissions) must not block this login: it is logged and skipped, and this
		// candidate gets a fresh id.
		s.removeCandidate(ctx, principal, cands, n, "stale login candidate not removed", true)
		if cerr := ctx.Err(); cerr != nil {
			return "", "", cerr
		}
	}
	id, err := s.ids.NewID()
	if err != nil {
		return "", "", err
	}
	version = "login-" + strings.ReplaceAll(id, "-", "")
	if !candidatePattern.MatchString(version) {
		return "", "", errors.New("generated login id has an unexpected shape")
	}
	if err := cands.Mkdir(ctx, version, s.candidateMode()); err != nil {
		return "", "", err
	}
	return filepath.Join(cands.Path(), version), version, nil
}

// removeCandidate removes the entry name of the candidates folder cands. With normalize
// set, a candidate the login CLI wrote is first normalised so that the host may remove
// what the agent made (an activated one already was); a failure is logged with message
// and skipped, never returned.
func (s *Store) removeCandidate(ctx context.Context, principal string, cands *safefile.Dir, name, message string, normalize bool) {
	if normalize && candidatePattern.MatchString(name) {
		// Best effort: a candidate that is already gone or half made has nothing to normalise.
		_ = s.normalize(ctx, principal, name)
	}
	if err := cands.RemoveAll(ctx, name); err != nil && ctx.Err() == nil {
		s.log.WarnContext(ctx, message, slog.String("principal", principal), slog.String("reason", "candidate_cleanup_failed"))
	}
}

// normalize asks the launcher to give the files that the login CLI created in
// candidate (or, with an empty candidate, the auth and config files at the top of the
// principal's folder) the owner, group and mode that the host and the agent share. Without
// isolation there is nothing to do.
func (s *Store) normalize(ctx context.Context, principal, candidate string) error {
	if _, host := s.hostLogin[principal]; s.access == nil || (host && candidate == "") {
		// A host-refresher login is the host's own file (threads 0600): nothing hands it to the agent.
		return nil
	}
	return s.access.Normalize(ctx, principal, candidate)
}

// Activate makes the candidate version the active login of principal. It runs under the
// principal's exclusive lock. found is false when no complete candidate of that version
// exists for the principal, and then nothing changes. Otherwise every auth file of the
// candidate is read before the folder changes; the record is cleared first, so from
// that moment the folder has no login and turns are refused; the auth files are
// replaced; and the new version is recorded last. A failure before the record is cleared
// leaves the previous login unchanged; after it, the folder reads «no login» (no login),
// never a mixed login.
func (s *Store) Activate(ctx context.Context, principal, version string) (found bool, err error) {
	names, nerr := s.names(principal)
	if nerr != nil || !candidatePattern.MatchString(version) {
		return false, nil
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	rw := s.lock(principal)
	rw.Lock()
	defer rw.Unlock()
	// Inside the exclusive boundary: a probe that held the folder shared while this waited may
	// have recorded an unproven stop, and the login must not be replaced under a CLI that may
	// still run (G3).
	if err := s.refuseIfHeld(ctx, principal); err != nil {
		return false, err
	}
	dir, err := s.principalDir(ctx, principal)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = dir.Close() }()
	// The login CLI wrote the candidate as the agent user, often 0600: the launcher gives
	// those files the group access the host reads them with (F2). The caller has proven the
	// login CLI stopped, so the files no longer change.
	if present, err := s.candidatePresent(ctx, dir, version); err != nil || !present {
		return false, err
	}
	if err := s.normalize(ctx, principal, version); err != nil {
		return true, err
	}
	fresh, err := readCandidate(ctx, dir, version, names)
	if err != nil {
		return false, err
	}
	if fresh == nil {
		return false, nil
	}
	if err := writeRecord(ctx, dir, ""); err != nil {
		return true, err
	}
	// The marker follows the record and comes before any auth file changes, so a record
	// deleted later never lets the vault overwrite this folder (T-R1).
	if err := s.markMigrated(ctx, principal); err != nil {
		return true, err
	}
	if err := s.publish(ctx, dir, principal, names, fresh, true); err != nil {
		return true, err
	}
	// The files were written by the host: they go to the agent, so that the CLI can later
	// replace them itself in the sticky folder.
	if err := s.normalize(ctx, principal, ""); err != nil {
		return true, err
	}
	if err := writeRecordAccount(ctx, dir, version, s.accountOf(principal, fresh)); err != nil {
		return true, err
	}
	s.forgetChecked(principal)
	// The candidate is spent; a cleanup failure does not undo the activation.
	if cands, err := dir.Subdir(ctx, candidatesDir); err == nil {
		s.removeCandidate(ctx, principal, cands, version, "activated login candidate not removed", false)
		_ = cands.Close()
	}
	return true, nil
}

// candidatePresent reports whether the candidate version is a plain folder in the
// candidates folder of dir; it opens nothing the CLI could swap.
func (s *Store) candidatePresent(ctx context.Context, dir *safefile.Dir, version string) (bool, error) {
	cands, err := dir.Subdir(ctx, candidatesDir)
	if err != nil {
		return false, nil //nolint:nilerr // no candidates folder means no candidate
	}
	defer func() { _ = cands.Close() }()
	src, err := cands.Subdir(ctx, version)
	if err != nil {
		return false, nil //nolint:nilerr // a missing or planted candidate is not found
	}
	_ = src.Close()
	return true, nil
}

// readCandidate reads the auth files of a candidate through handles on the principal
// folder: the required one must exist, an optional one may be absent. A candidate that
// is missing, incomplete or not a plain directory reads as nil with no error.
func readCandidate(ctx context.Context, dir *safefile.Dir, version string, names []string) (map[string][]byte, error) {
	cands, err := dir.Subdir(ctx, candidatesDir)
	if err != nil {
		return nil, nil
	}
	defer func() { _ = cands.Close() }()
	src, err := cands.Subdir(ctx, version)
	if err != nil {
		return nil, nil
	}
	defer func() { _ = src.Close() }()
	fresh := map[string][]byte{}
	for i, n := range names {
		raw, err := src.Read(ctx, n, maxAuthFile)
		switch {
		case err == nil:
			fresh[n] = raw
		case errors.Is(err, fs.ErrNotExist) && i > 0:
			// An optional auth file the login did not write.
		default:
			return nil, nil
		}
	}
	return fresh, nil
}

// writeRecord replaces the login record of an open folder with version ("" clears it).
// The record is host-only: its mode gives the agent no access.
func writeRecord(ctx context.Context, dir *safefile.Dir, version string) error {
	return writeRecordAccount(ctx, dir, version, "")
}

// writeRecordAccount is writeRecord with the account id of a shared Codex login.
func writeRecordAccount(ctx context.Context, dir *safefile.Dir, version, account string) error {
	raw, err := json.Marshal(record{Version: version, Account: account})
	if err != nil {
		return err
	}
	return dir.Replace(ctx, recordFile, raw, recordMode)
}

// Discard removes the candidate version of principal; an unknown one is a no-op.
func (s *Store) Discard(ctx context.Context, principal, version string) error {
	if _, err := s.names(principal); err != nil || !candidatePattern.MatchString(version) {
		return nil
	}
	dir, err := s.principalDir(ctx, principal)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	cands, err := dir.Subdir(ctx, candidatesDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = cands.Close() }()
	// A candidate the host cannot remove is logged and skipped, like NewCandidate's stale
	// candidates: it never blocks the principal's next login (round 7).
	s.removeCandidate(ctx, principal, cands, version, "login candidate not removed", true)
	return ctx.Err()
}

// Migrate moves the active login of a retired vault into the folder of principal, once:
// it runs only while the folder has no login record and no migration marker. The version
// is the vault's own, so no binding changes at the Orchestrator. It reports whether it
// wrote anything. It runs under the principal's exclusive lock.
//
// The host-owned marker is written first, then the auth files, then the record (F7): a
// marker that cannot be written aborts the migration before anything is published, and a
// later failure leaves the principal without a login (the folder shows no record) rather
// than letting the next start import the retired login over a newer one. A principal in
// that state logs in again; the retired vault stays untouched for a manual recovery.
func (s *Store) Migrate(ctx context.Context, principal, version string, files map[string][]byte) (bool, error) {
	names, err := s.names(principal)
	if err != nil {
		return false, err
	}
	if version == "" || files[names[0]] == nil {
		return false, errors.New("migrated login lacks its required auth file")
	}
	rw := s.lock(principal)
	rw.Lock()
	defer rw.Unlock()
	if err := s.refuseIfHeld(ctx, principal); err != nil {
		return false, err
	}
	need, err := s.NeedsMigration(ctx, principal)
	if err != nil || !need {
		return false, err
	}
	if _, err := s.Home(ctx, principal); err != nil {
		return false, err
	}
	dir, err := s.principalDir(ctx, principal)
	if err != nil {
		return false, err
	}
	defer func() { _ = dir.Close() }()
	if err := s.markMigrated(ctx, principal); err != nil {
		return false, err
	}
	if name, host := s.hostLogin[principal]; host {
		// The folder's own login of the B2 layout may be fresher than the vault's: publish the
		// freshest of the same account, because the launcher keeps what host/ holds.
		files = s.freshestHostLogin(ctx, dir, name, files)
	}
	if err := s.publish(ctx, dir, principal, names, files, false); err != nil {
		return true, err
	}
	// The files were written by the host: they go to the agent, so that the CLI can later
	// replace them itself in the sticky folder.
	if err := s.normalize(ctx, principal, ""); err != nil {
		return true, err
	}
	if err := writeRecordAccount(ctx, dir, version, s.accountOf(principal, files)); err != nil {
		return true, err
	}
	s.forgetChecked(principal)
	return true, nil
}

// Share holds the principal's login folder for a read that runs a probe on its login (a quota
// probe, whose CLI folder is its own and which is given the principal's login file) or rewrites the
// CLI config in the folder (the folder trust record of a Claude session): an activation or a
// migration of the principal waits until the returned release is called, and other shared holders do
// not block each other. A holder must not take Share (or call [Store.CheckCredential], which does)
// again, and must release it before it calls [Store.ClearLogin]: a nested read lock deadlocks with
// a waiting activation, and the exclusive lock waits for every reader.
func (s *Store) Share(ctx context.Context, principal string) (release func(), err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, err := s.names(principal); err != nil {
		return nil, err
	}
	rw := s.lock(principal)
	rw.RLock()
	return rw.RUnlock, nil
}
