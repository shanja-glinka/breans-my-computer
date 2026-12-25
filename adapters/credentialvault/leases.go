package credentialvault

import (
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"strings"
	"syscall"
)

// Names of the Claude login in a sealed generation and in an unsealed lease copy.
const (
	claudeLoginFile  = ".credentials.json"
	claudeConfigFile = ".claude.json"
	// maxLeases bounds the lease directories one import looks at.
	maxLeases = 256
)

// WithLeases lets the importer also consider the unsealed copies that a vault-era Claude run
// left under runtimeRoot (lease-<hex>/, each a private home with the auth files at its top level),
// when a unit could not seal its copy back before the migration (IMPL-059 B2b, item 5): the CLI
// refreshes the login inside its copy, so the copy can hold a newer login than the sealed
// generation. Only a Claude principal is concerned; a copy is taken only when it belongs to the
// same account as the sealed generation, and the sealed generation otherwise. An empty root
// switches the lookup off.
func (l *Legacy) WithLeases(runtimeRoot string) *Legacy {
	l.runtime = runtimeRoot
	return l
}

// freshest returns the login file of the newest unsealed copy of the same account as sealed, or
// sealed itself. It never fails: a copy that cannot be read, has no refresh token, belongs to
// another account or is not newer is not taken.
func (l *Legacy) freshest(p Principal, files map[string][]byte) map[string][]byte {
	if l.runtime == "" || p.File != claudeLoginFile {
		return files
	}
	sealed := files[claudeLoginFile]
	account := claudeAccount(files[claudeConfigFile])
	if account == "" {
		return files
	}
	best, bestAt := []byte(nil), loginExpiry(sealed)
	for _, raw := range l.leaseLogins(account) {
		if at := loginExpiry(raw); at > bestAt {
			best, bestAt = raw, at
		}
	}
	if best == nil {
		return files
	}
	out := maps.Clone(files)
	out[claudeLoginFile] = best
	return out
}

// leaseLogins reads the full login (with a refresh token) of every lease copy whose account
// record names account. A lease without an account record is not attributable and is skipped.
func (l *Legacy) leaseLogins(account string) [][]byte {
	if info, err := os.Lstat(l.runtime); err != nil || !info.IsDir() || info.Mode()&fs.ModeSymlink != 0 {
		return nil
	}
	root, err := os.OpenRoot(l.runtime)
	if err != nil {
		return nil
	}
	defer func() { _ = root.Close() }()
	dir, err := root.Open(".")
	if err != nil {
		return nil
	}
	entries, err := dir.ReadDir(maxLeases + 1)
	_ = dir.Close()
	if err != nil && !errors.Is(err, io.EOF) || len(entries) > maxLeases {
		return nil
	}
	var out [][]byte
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), "lease-") || !e.IsDir() || e.Type()&fs.ModeSymlink != 0 {
			continue
		}
		lease, err := root.OpenRoot(e.Name())
		if err != nil {
			continue
		}
		cfg, cfgOK := readLeaseFile(lease, claudeConfigFile)
		login, loginOK := readLeaseFile(lease, claudeLoginFile)
		_ = lease.Close()
		if !cfgOK || !loginOK || claudeAccount(cfg) != account || !hasRefreshToken(login) {
			continue
		}
		out = append(out, login)
	}
	return out
}

// readLeaseFile reads one top-level regular file of a lease copy: a link, a hard link or a file
// over the material bound is refused.
func readLeaseFile(root *os.Root, name string) ([]byte, bool) {
	info, err := root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxMaterial {
		return nil, false
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); !ok || stat.Nlink != 1 {
		return nil, false
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, false
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(io.LimitReader(f, maxMaterial+1))
	if err != nil || len(raw) > maxMaterial || len(raw) == 0 {
		return nil, false
	}
	return raw, true
}

// claudeAccount is the account of a .claude.json: the oauthAccount's accountUuid, or its
// organizationUuid when there is none; "" when the record cannot be read.
func claudeAccount(raw []byte) string {
	var record struct {
		Account struct {
			Account      string `json:"accountUuid"`
			Organization string `json:"organizationUuid"`
		} `json:"oauthAccount"`
	}
	if json.Unmarshal(raw, &record) != nil {
		return ""
	}
	return cmp.Or(record.Account.Account, record.Account.Organization)
}

// oauthPart is the part of a Claude login the lease choice reads.
type oauthPart struct {
	OAuth struct {
		Refresh string      `json:"refreshToken"`
		Expires json.Number `json:"expiresAt"`
	} `json:"claudeAiOauth"`
}

// loginExpiry is the expiresAt (milliseconds) of a Claude login, 0 when it cannot be read.
func loginExpiry(raw []byte) int64 {
	var p oauthPart
	if json.Unmarshal(raw, &p) != nil {
		return 0
	}
	if n, err := p.OAuth.Expires.Int64(); err == nil {
		return n
	}
	if f, err := p.OAuth.Expires.Float64(); err == nil {
		return int64(f)
	}
	return 0
}

// hasRefreshToken reports whether a Claude login can still refresh itself.
func hasRefreshToken(raw []byte) bool {
	var p oauthPart
	return json.Unmarshal(raw, &p) == nil && p.OAuth.Refresh != ""
}
