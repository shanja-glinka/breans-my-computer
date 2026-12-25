package loginfolder

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/safefile"
)

// SeedCLIFolder writes the product's config.toml into the CLI folder of one login-bound Codex
// run (IMPL-059 B2b, item 4): the folder is the session's own (an attempt folder or the
// session home's .codex), made root:agent 2770 by the launcher, so the host writes only
// through a handle on it and never into the principal's folder. The file carries the product
// keys (the login in the bound file, no history) and the trust record of each folder in
// trusted. The launcher gives the seeded files to the agent when the run is assembled. A
// principal this store does not serve, a provider other than Codex or a path that is not
// absolute is refused.
func (s *Store) SeedCLIFolder(ctx context.Context, principal, executor, path string, trusted []string) error {
	if _, err := s.names(principal); err != nil {
		return err
	}
	if executor != "codex" && executor != "claude" {
		return errors.New("only a Codex or Claude CLI folder is seeded")
	}
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return errors.New("CLI folder path must be absolute and clean")
	}
	name, raw := "config.toml", []byte(nil)
	var err error
	if executor == "claude" {
		name = claudeConfigName
		var account []byte
		if _, ok := s.hostLogin[principal]; ok {
			// The account record sits in the host folder; a login that came without one seeds none.
			if account, err = s.ClaudeAccountRecord(ctx, principal); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
		raw, err = ClaudeSeed(trusted, account)
	} else {
		raw, err = CodexSeed(trusted)
	}
	if err != nil {
		return err
	}
	folder, err := safefile.Open(ctx, path)
	if err != nil {
		return err
	}
	defer func() { _ = folder.Close() }()
	return writeConfig(ctx, folder, name, raw)
}

// writeConfig replaces a CLI config file of the folder. The mode is 0660: the agent
// user that runs the CLI in an isolated folder must read and write it through the
// group, whatever the umask of this process.
func writeConfig(ctx context.Context, folder *safefile.Dir, name string, raw []byte) error {
	return folder.Replace(ctx, name, raw, 0o660)
}

// ClaudeSeed is the content of the seeded .claude.json of a Claude CLI folder: the onboarding
// is done, each folder in trusted is trusted (projects[dir].hasTrustDialogAccepted), and
// oauthAccount is taken from the migrated account record (account may be empty).
func ClaudeSeed(trusted []string, account []byte) ([]byte, error) {
	config := map[string]any{"hasCompletedOnboarding": true}
	projects := map[string]any{}
	for _, dir := range trusted {
		if dir == "" {
			return nil, errors.New("folder cannot be empty")
		}
		projects[dir] = map[string]any{"hasTrustDialogAccepted": true}
	}
	config["projects"] = projects
	if len(account) > 0 {
		var record map[string]json.RawMessage
		if json.Unmarshal(account, &record) == nil && len(record["oauthAccount"]) > 0 {
			config["oauthAccount"] = record["oauthAccount"]
		}
	}
	return json.MarshalIndent(config, "", "  ")
}

// ClaudeAccountOf is the account identity of a Claude account record (.claude.json): the
// oauthAccount's accountUuid, or its organizationUuid when there is none; "" if neither.
func ClaudeAccountOf(raw []byte) string {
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

// CodexSeed is the content of the seeded config.toml.
func CodexSeed(trusted []string) ([]byte, error) {
	var b strings.Builder
	b.WriteString("cli_auth_credentials_store = \"file\"\n\n[history]\npersistence = \"none\"\n")
	for _, dir := range trusted {
		if dir == "" || strings.ContainsAny(dir, "\"\\\n") {
			return nil, errors.New("folder cannot be a TOML key")
		}
		fmt.Fprintf(&b, "\n[projects.%q]\ntrust_level = \"trusted\"\n", dir)
	}
	return []byte(b.String()), nil
}
