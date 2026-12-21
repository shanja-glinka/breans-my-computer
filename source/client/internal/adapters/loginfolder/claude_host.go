package loginfolder

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/safefile"
)

// hostDirName is the folder of a Claude principal that holds its full login: the host is its only
// reader and writer (threads 0700, files 0600). No unit gets it, a quota probe included.
const hostDirName = "host"

// claudeAccountFile is the Claude account record beside the login in the host folder: the
// migrated .claude.json, from which a session's seeded config takes oauthAccount.
const claudeAccountFile = "claude.json"

// claudeConfigName is the name the account record has in a login's files.
const claudeConfigName = ".claude.json"

// hostFolder opens the host folder of the principal folder dir, making it 0700 when missing.
func (s *Store) hostFolder(ctx context.Context, dir *safefile.Dir) (*safefile.Dir, error) {
	if err := ensureDir(ctx, dir, hostDirName, 0o700); err != nil {
		return nil, err
	}
	return dir.Subdir(ctx, hostDirName)
}

// publishHostLogin writes the login of a host-refresher principal into its host folder. It is
// written as it is (no normalisation, threads 0600): temp, fsync and rename, so a reader sees the
// old or the new file whole. The account record is written when the login has one.
func (s *Store) publishHostLogin(ctx context.Context, dir *safefile.Dir, name string, files map[string][]byte) error {
	raw := files[name]
	if raw == nil {
		return errors.New("login lacks its credential file")
	}
	host, err := s.hostFolder(ctx, dir)
	if err != nil {
		return err
	}
	defer func() { _ = host.Close() }()
	// Only oauthAccount of the old .claude.json is kept: its projects, servers and the rest are the
	// old sessions' state and never reach a seed.
	if account := accountOnly(files[claudeConfigName]); account != nil {
		if err := host.Replace(ctx, claudeAccountFile, account, 0o600); err != nil {
			return err
		}
	} else if err := host.Remove(ctx, claudeAccountFile); err != nil {
		// A login that comes without an account record must not keep the previous login's record.
		return err
	}
	return host.Replace(ctx, name, raw, 0o600)
}

// accountOnly is the account record of an old .claude.json reduced to {"oauthAccount": …}; nil
// when raw has no oauthAccount (or is not JSON).
func accountOnly(raw []byte) []byte {
	var record map[string]json.RawMessage
	if json.Unmarshal(raw, &record) != nil {
		return nil
	}
	account := bytes.TrimSpace(record["oauthAccount"])
	if len(account) == 0 || string(account) == "null" {
		return nil
	}
	out, err := json.Marshal(map[string]json.RawMessage{"oauthAccount": account})
	if err != nil {
		return nil
	}
	return out
}

// claudeOAuth is the part of a Claude login file the import reads.
type claudeOAuth struct {
	Access  string      `json:"accessToken"`
	Refresh string      `json:"refreshToken"`
	Expires json.Number `json:"expiresAt"`
}

// parseClaudeOAuth reads claudeAiOauth of a login file; ok is false for a file that is not JSON.
func parseClaudeOAuth(raw []byte) (claudeOAuth, bool) {
	var file struct {
		OAuth claudeOAuth `json:"claudeAiOauth"`
	}
	if json.Unmarshal(raw, &file) != nil {
		return claudeOAuth{}, false
	}
	return file.OAuth, true
}

// expiresAt is the expiry of the access token in milliseconds, 0 when it cannot be read.
func (o claudeOAuth) expiresAt() int64 {
	if n, err := o.Expires.Int64(); err == nil {
		return n
	}
	if f, err := o.Expires.Float64(); err == nil {
		return int64(f)
	}
	return 0
}

// usable reports whether the login can be used and refreshed: an access and a refresh token.
func (o claudeOAuth) usable() bool { return o.Access != "" && o.Refresh != "" }

// freshestHostLogin picks, before the import publishes into host/, the login of a Claude principal
// with the latest expiry among the vault's choice (the sealed generation, or the newest unsealed
// lease of its account) and the folder's own .credentials.json of the B2 layout. The launcher's
// migration keeps a valid file already in host/ and quarantines the folder's, so the choice has to
// be made here: otherwise the fresher login would go to the quarantine and the older, possibly
// spent, refresh token would be used. The folder's file counts only when it can be refreshed and
// belongs to the same account as the vault's (accounts read from the two .claude.json); an unknown
// or different account keeps the vault's login. The folder is read through the handle and a file
// that cannot be read is no candidate. No value is logged.
func (s *Store) freshestHostLogin(ctx context.Context, dir *safefile.Dir, name string, files map[string][]byte) map[string][]byte {
	own, err := dir.Read(ctx, name, maxAuthFile)
	if err != nil {
		return files
	}
	ownLogin, ok := parseClaudeOAuth(own)
	if !ok || !ownLogin.usable() {
		return files
	}
	ownConfig, err := dir.Read(ctx, claudeConfigName, maxAuthFile)
	if err != nil {
		return files
	}
	account := ClaudeAccountOf(files[claudeConfigName])
	if account == "" || account != ClaudeAccountOf(ownConfig) {
		return files
	}
	if vault, ok := parseClaudeOAuth(files[name]); ok && vault.usable() && ownLogin.expiresAt() <= vault.expiresAt() {
		return files
	}
	out := maps.Clone(files)
	out[name] = own
	return out
}

// adoptHostLogin records the login that the launcher moved into host/ when the folder has no
// record at all: a Claude principal of the B2 layout with no vault generation to import. A
// version id is made, the account is read from host/claude.json, and the migration marker is
// written first, as for an import. A host/ without a usable login, a marker that exists (a record
// that was deleted is never replaced by what happens to lie in host/) and a record that exists
// record nothing. The caller holds the principal's exclusive lock.
func (s *Store) adoptHostLogin(ctx context.Context, principal string, dir *safefile.Dir, loginName string) (bool, error) {
	if present, err := dir.Exists(ctx, recordFile); err != nil || present {
		return false, err
	}
	marked, err := s.isMigrated(ctx, principal)
	if err != nil || marked {
		return false, err
	}
	host, err := dir.Subdir(ctx, hostDirName)
	if err != nil {
		return false, nil //nolint:nilerr // no host folder: no login was moved
	}
	defer func() { _ = host.Close() }()
	raw, err := host.Read(ctx, loginName, maxAuthFile)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if login, ok := parseClaudeOAuth(raw); !ok || !login.usable() {
		return false, nil
	}
	account, err := readAccountRecord(ctx, host)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	id, err := s.ids.NewID()
	if err != nil {
		return false, err
	}
	version := "login-" + strings.ReplaceAll(id, "-", "")
	if !candidatePattern.MatchString(version) {
		return false, errors.New("generated login id has an unexpected shape")
	}
	if err := s.markMigrated(ctx, principal); err != nil {
		return false, err
	}
	if err := writeRecordAccount(ctx, dir, version, ClaudeAccountOf(account)); err != nil {
		return false, err
	}
	return true, nil
}

// readAccountRecord reads host/claude.json and reduces it to {"oauthAccount": …} on disk when the
// launcher moved the whole old .claude.json there; fs.ErrNotExist when there is none. The caller
// holds the principal's exclusive lock.
func readAccountRecord(ctx context.Context, host *safefile.Dir) ([]byte, error) {
	raw, err := host.Read(ctx, claudeAccountFile, maxAuthFile)
	if err != nil {
		return nil, err
	}
	trimmed := accountOnly(raw)
	switch {
	case trimmed == nil:
		if err := host.Remove(ctx, claudeAccountFile); err != nil {
			return nil, err
		}
		return nil, fs.ErrNotExist
	case !bytes.Equal(trimmed, raw):
		if err := host.Replace(ctx, claudeAccountFile, trimmed, 0o600); err != nil {
			return nil, err
		}
	}
	return trimmed, nil
}

// ClaudeHostCredential returns the host-held login of a Claude principal. It holds the principal's
// shared lock, so an activation cannot replace the file mid-read. A principal without the host
// layout is an error; a missing file is fs.ErrNotExist.
func (s *Store) ClaudeHostCredential(ctx context.Context, principal string) ([]byte, error) {
	name, ok := s.hostLogin[principal]
	if !ok {
		return nil, errors.New("principal has no host login")
	}
	release, err := s.Share(ctx, principal)
	if err != nil {
		return nil, err
	}
	defer release()
	return s.readHost(ctx, principal, name)
}

func (s *Store) readHost(ctx context.Context, principal, name string) ([]byte, error) {
	dir, err := s.principalDir(ctx, principal)
	if err != nil {
		return nil, err
	}
	defer func() { _ = dir.Close() }()
	host, err := dir.Subdir(ctx, hostDirName)
	if err != nil {
		return nil, err
	}
	defer func() { _ = host.Close() }()
	return host.Read(ctx, name, maxAuthFile)
}

// ClaudeAccountRecord returns the migrated account record (.claude.json) kept in the host
// folder; fs.ErrNotExist when the login came without one.
func (s *Store) ClaudeAccountRecord(ctx context.Context, principal string) ([]byte, error) {
	if _, ok := s.hostLogin[principal]; !ok {
		return nil, errors.New("principal has no host login")
	}
	release, err := s.Share(ctx, principal)
	if err != nil {
		return nil, err
	}
	defer release()
	return s.readHost(ctx, principal, claudeAccountFile)
}

// establishClaudeAccount records the account of the migrated account record (oauthAccount of
// P/host/claude.json) in a record that has a version and no account. A login without an account
// record, or one with no account in it, records nothing and is not an error: the Claude
// substitution check does not exist (no unit reaches the host folder), the account only lets the
// vault import compare logins. The caller holds the principal's exclusive lock.
func (s *Store) establishClaudeAccount(ctx context.Context, dir *safefile.Dir, loginName string, rec record) (bool, error) {
	host, err := dir.Subdir(ctx, hostDirName)
	if err != nil {
		return false, nil //nolint:nilerr // no host folder: nothing was migrated yet
	}
	defer func() { _ = host.Close() }()
	if _, err := host.Read(ctx, loginName, maxAuthFile); err != nil {
		return false, err
	}
	raw, err := readAccountRecord(ctx, host)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	account := ClaudeAccountOf(raw)
	if account == "" {
		return false, nil
	}
	if err := writeRecordAccount(ctx, dir, rec.Version, account); err != nil {
		return false, err
	}
	return true, nil
}

// refusedLogin is the error of a refresh that ended with «нет входа»: it keeps the error of the
// callback (errors.Is and NoLogin still see it) and names the version of the login that was
// refused, which the cleared record no longer does.
type refusedLogin struct {
	version string
	err     error
}

func (e refusedLogin) Error() string { return e.err.Error() }
func (e refusedLogin) Unwrap() error { return e.err }

// RefusedVersion is the version of the login the provider refused.
func (e refusedLogin) RefusedVersion() string { return e.version }

// RefreshClaude is the single writer of a host-held Claude login. It takes the principal's
// exclusive lock and keeps it across fn, which may do the HTTP call of the refresh: an activation
// cannot interleave, and no other refresh runs. fn gets the current file and returns the next
// content, or nil for no change. A non-nil next is written before anything else happens (temp,
// fsync, rename). An error of fn that reports NoLogin() true records «нет входа» for the principal
// (the login file is never removed or wiped) and is returned with a RefusedVersion() method that
// names the version of that login; any error of fn is returned.
func (s *Store) RefreshClaude(ctx context.Context, principal string, fn func(ctx context.Context, current []byte) (next []byte, err error)) (changed bool, err error) {
	name, ok := s.hostLogin[principal]
	if !ok {
		return false, errors.New("principal has no host login")
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	rw := s.lock(principal)
	rw.Lock()
	defer rw.Unlock()
	if err := s.refuseIfHeld(ctx, principal); err != nil {
		return false, err
	}
	dir, err := s.principalDir(ctx, principal)
	if err != nil {
		return false, err
	}
	defer func() { _ = dir.Close() }()
	version, err := readRecord(ctx, dir)
	if err != nil || version == "" {
		return false, errors.Join(err, fs.ErrNotExist)
	}
	host, err := s.hostFolder(ctx, dir)
	if err != nil {
		return false, err
	}
	defer func() { _ = host.Close() }()
	current, err := host.Read(ctx, name, maxAuthFile)
	if err != nil {
		return false, err
	}
	next, ferr := fn(ctx, current)
	if ferr != nil {
		if gone, ok := errors.AsType[interface {
			error
			NoLogin() bool
		}](ferr); ok && gone.NoLogin() {
			// The error names the login that was refused, because the record about it is cleared
			// here and the next reader finds no version (IMPL-059 B12).
			ferr = refusedLogin{version: version, err: ferr}
			if werr := writeRecord(ctx, dir, ""); werr != nil {
				return false, errors.Join(ferr, werr)
			}
		}
		return false, ferr
	}
	if next == nil {
		return false, nil
	}
	if err := host.Replace(ctx, name, next, 0o600); err != nil {
		return false, err
	}
	return true, nil
}
