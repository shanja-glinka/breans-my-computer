package loginfolder

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/safefile"
)

// credentialDirName is the folder of a v3 principal that holds its one Codex login file
// (threads 0700: the agent never enters it; a unit sees only the file, bound by the launcher).
const credentialDirName = "credential"

// substitutionError is the substitution check's verdict that the login file is no longer the
// activated account's; unreadableError says the file could not be judged yet; noLoginError says
// the principal has no login to judge (the record is empty, or it never learned the account).
// A substitution carries what it was judged on, the record version and the file hash, so that
// the clearing of the login can be conditional on them (see [Store.ClearLogin]); no secret.
type (
	substitutionError struct{ version, hash string }
	unreadableError   struct{}
	noLoginError      struct{}
)

func (substitutionError) Error() string { return "login file belongs to another account" }

// Substituted marks the error for the host application, which recognises it by this method.
func (substitutionError) Substituted() bool { return true }

// Seen is the record version and the file hash the substitution was judged on.
func (e substitutionError) Seen() (version, hash string) { return e.version, e.hash }

func (unreadableError) Error() string { return "login file is unreadable or partial" }

// Unreadable marks the error for the host application, which recognises it by this method.
func (unreadableError) Unreadable() bool { return true }

func (noLoginError) Error() string { return "principal has no login or no recorded account" }

// NoLogin marks the error for the host application, which recognises it by this method.
func (noLoginError) NoLogin() bool { return true }

// publish writes the auth files of a login into the folder dir. A principal of the v3 layout
// has one file, in its credential folder: it is replaced by rename, so a unit that already
// runs keeps the old inode and the next launch binds the new one (N5). The others keep their
// files at the top of the folder; with remove set a file the login lacks is removed.
func (s *Store) publish(ctx context.Context, dir *safefile.Dir, principal string, names []string, files map[string][]byte, remove bool) error {
	if name, ok := s.credential[principal]; ok {
		raw := files[name]
		if raw == nil {
			return errors.New("login lacks its credential file")
		}
		cred, err := s.credentialFolder(ctx, dir)
		if err != nil {
			return err
		}
		defer func() { _ = cred.Close() }()
		if err := cred.Replace(ctx, name, raw, 0o660); err != nil {
			return err
		}
		if s.agentGID > 0 {
			// The host created the file; the launcher binds it only when it belongs to the agent group.
			return os.Lchown(filepath.Join(cred.Path(), name), -1, s.agentGID)
		}
		return nil
	}
	if name, ok := s.hostLogin[principal]; ok {
		return s.publishHostLogin(ctx, dir, name, files)
	}
	for _, n := range names {
		if raw, ok := files[n]; ok {
			if err := dir.Replace(ctx, n, raw, s.fileMode()); err != nil {
				return err
			}
			continue
		}
		if remove {
			if err := dir.Remove(ctx, n); err != nil {
				return err
			}
		}
	}
	return nil
}

// credentialFolder opens the credential folder of the principal folder dir, making it 0700 when
// it is missing. A link or a file at its place is refused by the handle.
func (s *Store) credentialFolder(ctx context.Context, dir *safefile.Dir) (*safefile.Dir, error) {
	if err := ensureDir(ctx, dir, credentialDirName, 0o700); err != nil {
		return nil, err
	}
	return dir.Subdir(ctx, credentialDirName)
}

// accountOf is the ChatGPT account of the credential file among files, or "" for a principal
// of the older layout or a file without one.
func (s *Store) accountOf(principal string, files map[string][]byte) string {
	if _, host := s.hostLogin[principal]; host {
		return ClaudeAccountOf(files[claudeConfigName])
	}
	name, ok := s.credential[principal]
	if !ok {
		return ""
	}
	id, err := ParseCodexAuth(files[name])
	if err != nil {
		return ""
	}
	return id.Account
}

func (s *Store) forgetChecked(principal string) {
	s.mu.Lock()
	delete(s.checked, principal)
	s.mu.Unlock()
}

// CodexIdentity is what the substitution check reads of a Codex auth.json: no secret leaves it.
type CodexIdentity struct {
	// Account is the chatgpt_account_id claim of the access token.
	Account string
	// HasAPIKey is set when the file carries a non-empty OPENAI_API_KEY.
	HasAPIKey bool
}

// ParseCodexAuth reads the account of a Codex auth.json from its access-token JWT payload,
// without checking the signature (IMPL-059 B2b N11: the file is the host's own, the check
// finds a swapped account, not a forged token). A partial or empty file (JSON that does not
// parse) is [unreadableError]: it is retried, never a mismatch. Once the JSON parsed, the
// forbidden key is read whatever the token is, so a complete file with an OPENAI_API_KEY and no
// access token is reported with HasAPIKey and no account, not retried for ever; a complete file
// without a key whose token is not a JWT, or whose payload has no account, is unreadable.
func ParseCodexAuth(raw []byte) (CodexIdentity, error) {
	var file struct {
		APIKey json.RawMessage `json:"OPENAI_API_KEY"`
		Tokens struct {
			Access string `json:"access_token"`
		} `json:"tokens"`
	}
	if json.Unmarshal(raw, &file) != nil {
		return CodexIdentity{}, unreadableError{}
	}
	key := strings.TrimSpace(string(file.APIKey))
	hasKey := key != "" && key != "null" && key != `""`
	account, ok := accountOfToken(file.Tokens.Access)
	if !ok {
		if hasKey {
			return CodexIdentity{HasAPIKey: true}, nil
		}
		return CodexIdentity{}, unreadableError{}
	}
	return CodexIdentity{Account: account, HasAPIKey: hasKey}, nil
}

// accountOfToken reads the chatgpt_account_id claim of an access-token JWT payload.
func accountOfToken(token string) (string, bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return "", false
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return "", false
	}
	var claims struct {
		Account string `json:"chatgpt_account_id"`
		Auth    struct {
			Account string `json:"chatgpt_account_id"`
		} `json:"https://api.openai.com/auth"`
	}
	if json.Unmarshal(payload, &claims) != nil {
		return "", false
	}
	account := claims.Auth.Account
	if account == "" {
		account = claims.Account
	}
	return account, account != ""
}

// CheckCredential is the substitution check of a principal's shared Codex login (IMPL-059
// B2b N11). It does nothing for a principal of the older layout and nothing while the file's
// hash is the one last proven. A new hash is read through the credential folder handle; the
// account in its access token must be the one recorded at activation and OPENAI_API_KEY must
// be empty. A file that cannot be judged yet is [unreadableError]; another account or a key is
// [substitutionError], with the record version and the file hash it was judged on.
//
// A record without a version (cleared by a concurrent confirmation of a substitution, or never
// written) and a record without an account (activated before the check and not yet established
// by [Store.EstablishAccount]) refuse the launch with [noLoginError]: with no trusted identity
// there is nothing to compare, and a file must never be accepted for lack of one.
//
// It takes the principal's shared lock itself: the caller must not hold [Store.Share] of the
// same principal (a nested read lock deadlocks with an activation that waits for the exclusive
// one), and the lock is released before the caller acts on a substitution, so that
// [Store.ClearLogin] can take the exclusive lock.
func (s *Store) CheckCredential(ctx context.Context, principal string) error {
	name, ok := s.credential[principal]
	if !ok {
		return nil
	}
	release, err := s.Share(ctx, principal)
	if err != nil {
		return err
	}
	defer release()
	dir, err := s.principalDir(ctx, principal)
	if errors.Is(err, fs.ErrNotExist) {
		return noLoginError{}
	}
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	recorded, err := readRecordFull(ctx, dir)
	if err != nil {
		return err
	}
	if recorded.Version == "" || recorded.Account == "" {
		return noLoginError{}
	}
	cred, err := dir.Subdir(ctx, credentialDirName)
	if err != nil {
		return unreadableError{}
	}
	defer func() { _ = cred.Close() }()
	raw, err := cred.Read(ctx, name, maxAuthFile)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || len(raw) == 0 {
			return unreadableError{}
		}
		return err
	}
	sum := sha256.Sum256(raw)
	hash := hex.EncodeToString(sum[:])
	s.mu.Lock()
	same := s.checked[principal] == hash
	s.mu.Unlock()
	if same {
		return nil
	}
	id, err := ParseCodexAuth(raw)
	if err != nil {
		return err
	}
	if id.HasAPIKey || id.Account != recorded.Account {
		return substitutionError{version: recorded.Version, hash: hash}
	}
	s.mu.Lock()
	s.checked[principal] = hash
	s.mu.Unlock()
	return nil
}

// readRecordFull is readRecord with the account.
func readRecordFull(ctx context.Context, dir *safefile.Dir) (record, error) {
	raw, err := dir.Read(ctx, recordFile, maxAuthFile)
	if errors.Is(err, fs.ErrNotExist) {
		return record{}, nil
	}
	var rec record
	if err != nil || json.Unmarshal(raw, &rec) != nil {
		return record{}, errors.New("login record is unreadable")
	}
	return rec, nil
}

// ClearLogin records «no login» for principal, but only for the login that was judged: version
// and hash are the record version and the file hash of the substitution ([substitutionError]).
// Under the principal's exclusive lock it reads the record and the login file again, and clears
// only if both are still the ones seen. An activation that finished after the last read
// recorded another login: that login is not touched, and ClearLogin reports false (the caller
// judges the new file again). Once cleared, every turn and session is refused until an admin
// logs in again; the login file stays where it is for the admin to inspect. The caller holds no
// lock of the principal.
func (s *Store) ClearLogin(ctx context.Context, principal, version, hash string) (cleared bool, err error) {
	if _, err := s.names(principal); err != nil {
		return false, err
	}
	name, ok := s.credential[principal]
	if !ok || version == "" || hash == "" {
		return false, nil
	}
	rw := s.lock(principal)
	rw.Lock()
	defer rw.Unlock()
	dir, err := s.principalDir(ctx, principal)
	if err != nil {
		return false, err
	}
	defer func() { _ = dir.Close() }()
	recorded, err := readRecordFull(ctx, dir)
	if err != nil {
		return false, err
	}
	if recorded.Version != version {
		return false, nil
	}
	cred, err := dir.Subdir(ctx, credentialDirName)
	if err != nil {
		return false, err
	}
	defer func() { _ = cred.Close() }()
	raw, err := cred.Read(ctx, name, maxAuthFile)
	if err != nil {
		return false, err
	}
	if sum := sha256.Sum256(raw); hex.EncodeToString(sum[:]) != hash {
		return false, nil
	}
	s.forgetChecked(principal)
	if err := writeRecord(ctx, dir, ""); err != nil {
		return false, err
	}
	return true, nil
}

// EstablishAccount records the ChatGPT account of principal's credential file in its login
// record when the record has a version and no account: the record of a folder activated in the
// B2 layout holds only the version, and without an account the substitution check has nothing
// to compare ([Store.CheckCredential] refuses such a principal). This is trust on migration: the
// host calls it once, in the startup stage, after the folder moved to the v3 layout, while no
// unit of the principal runs and nothing is admitted, so the agent cannot have reached the file
// in its new place. It runs under the principal's exclusive lock. It reports whether it wrote the
// account; a record that has one, a principal without a login and a principal of the older layout
// are left alone. A file that cannot be read, or that carries an API key, records nothing and
// returns the error: the principal stays refused. A Claude principal whose folder has no record
// file at all and no migration marker, with a usable login in host/ (the launcher moved it there
// and no vault generation was imported), gets an active record with a new version and the account
// of host/claude.json ([Store.adoptHostLogin]); without it the login there would never be used.
func (s *Store) EstablishAccount(ctx context.Context, principal string) (recorded bool, err error) {
	if _, err := s.names(principal); err != nil {
		return false, err
	}
	hostName, hostLogin := s.hostLogin[principal]
	name, ok := s.credential[principal]
	if !ok && !hostLogin {
		return false, nil
	}
	rw := s.lock(principal)
	rw.Lock()
	defer rw.Unlock()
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
	rec, err := readRecordFull(ctx, dir)
	if err == nil && hostLogin && rec.Version == "" {
		// A Claude folder the launcher moved to the host/ layout with no vault generation to import:
		// the login there is recorded as the active one, or the principal has no login for good.
		return s.adoptHostLogin(ctx, principal, dir, hostName)
	}
	if err != nil || rec.Version == "" || rec.Account != "" {
		return false, err
	}
	if hostLogin {
		return s.establishClaudeAccount(ctx, dir, hostName, rec)
	}
	cred, err := dir.Subdir(ctx, credentialDirName)
	if err != nil {
		return false, err
	}
	defer func() { _ = cred.Close() }()
	raw, err := cred.Read(ctx, name, maxAuthFile)
	if err != nil {
		return false, err
	}
	id, err := ParseCodexAuth(raw)
	if err != nil {
		return false, err
	}
	if id.HasAPIKey {
		return false, substitutionError{}
	}
	s.forgetChecked(principal)
	if err := writeRecordAccount(ctx, dir, rec.Version, id.Account); err != nil {
		return false, err
	}
	return true, nil
}
