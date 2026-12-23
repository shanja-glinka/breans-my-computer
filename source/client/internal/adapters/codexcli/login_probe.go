package codexcli

import (
	"bufio"
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// loginInFlight holds one check at a time: a read stuck on a hung folder keeps its slot, and later checks answer unchecked
// at once instead of starting more reads behind it.
var loginInFlight = make(chan struct{}, 1) //nolint:gochecknoglobals // the one slot of the sign-in check of the process, never replaced

// loginCheckTimeout bounds the file reads of one sign-in check; a slower folder is unchecked, not «no sign-in».
const loginCheckTimeout = time.Second

// LoginState implements [ports.LoginChecker] by local files only (IMPL-077 G11, D-165 item 2): the CLI is never started, so
// no model is called and no secret store is touched. auth.json in CODEX_HOME (or ~/.codex) is a sign-in; without it the
// sign-in is missing only when config.toml keeps it in that file (cli_auth_credentials_store unset or "file"), and is
// unchecked when it may live in a keyring ("keyring", "auto"), when the folder cannot be read, or when the reads do not
// finish in time. A platform host (not OwnLogin) checks nothing.
func (e *Executor) LoginState(ctx context.Context) string {
	if !e.cfg.OwnLogin {
		return ""
	}
	home := codexHome(e.cfg.Env)
	if home == "" {
		return ports.LoginUnchecked
	}
	select {
	case loginInFlight <- struct{}{}:
	default:
		return ports.LoginUnchecked
	}
	ctx, cancel := context.WithTimeout(ctx, loginCheckTimeout)
	defer cancel()
	done := make(chan string, 1)
	go func() {
		defer func() { <-loginInFlight }()
		done <- codexLoginByFiles(home)
	}()
	select {
	case state := <-done:
		return state
	case <-ctx.Done():
		return ports.LoginUnchecked
	}
}

// codexHome is the folder the CLI keeps its sign-in in, from the adapter's environment only.
func codexHome(env []string) string {
	vars := map[string]string{}
	for _, kv := range env {
		if name, value, ok := strings.Cut(kv, "="); ok {
			vars[name] = value
		}
	}
	if vars["CODEX_HOME"] != "" {
		return vars["CODEX_HOME"]
	}
	if vars["HOME"] != "" {
		return filepath.Join(vars["HOME"], ".codex")
	}
	return ""
}

func codexLoginByFiles(home string) string {
	_, err := os.Stat(filepath.Join(home, "auth.json"))
	switch {
	case err == nil:
		return ports.LoginPresent
	case !os.IsNotExist(err):
		return ports.LoginUnchecked
	}
	switch store, ok := credentialStore(filepath.Join(home, "config.toml")); {
	case !ok:
		return ports.LoginUnchecked
	case store == "" || store == "file":
		return ports.LoginMissing
	default:
		return ports.LoginUnchecked
	}
}

// credentialStoreKey names the setting of config.toml that says where Codex keeps its sign-in.
const credentialStoreKey = "cli_auth_credentials_store" //nolint:gosec // the name of a setting of config.toml, not a credential

// credentialStore reads the top-level cli_auth_credentials_store of config.toml; ok is false when the store is not
// established for certain (review r2-computer R06): the file exists but cannot be read, or the key appears in any form
// other than a plain top-level assignment of a quoted string (a dotted key, a table, a profile, a repeated key, a value
// this reader does not parse). Such a sign-in is then unchecked, never «missing». A missing file is the default store (the
// file), as Codex reads it.
func credentialStore(path string) (string, bool) {
	f, err := os.Open(path) //nolint:gosec // the owner's own Codex configuration, read only
	if os.IsNotExist(err) {
		return "", true
	}
	if err != nil {
		return "", false
	}
	defer f.Close() //nolint:errcheck // read-only file
	scanner := bufio.NewScanner(f)
	store, found, topLevel := "", false, true
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if strings.HasPrefix(line, "[") {
			topLevel = false
		}
		if strings.HasPrefix(line, "#") {
			continue
		}
		if name, _, ok := strings.Cut(line, "="); ok && strings.Contains(name, "\\") {
			// A quoted key with an escape may spell the setting (review r3-computer T08): without a full TOML reader the
			// store is not certain.
			return "", false
		}
		if !strings.Contains(line, credentialStoreKey) {
			continue
		}
		if !topLevel || found {
			return "", false // a table or profile names the store too, or the key repeats: not certain
		}
		name, value, ok := strings.Cut(line, "=")
		if !ok || tomlKey(strings.TrimSpace(name)) != credentialStoreKey {
			return "", false
		}
		if value, ok = tomlString(strings.TrimSpace(value)); !ok {
			return "", false
		}
		store, found = value, true
	}
	if scanner.Err() != nil {
		return "", false
	}
	return store, true
}

// tomlKey unquotes a bare or quoted TOML key; a dotted or otherwise unusual key comes back as it is and matches nothing.
func tomlKey(name string) string {
	if len(name) >= 2 && (name[0] == '"' || name[0] == '\'') && name[len(name)-1] == name[0] {
		return name[1 : len(name)-1]
	}
	return name
}

// tomlString reads a basic or literal TOML string without escapes, followed only by a comment; ok is false otherwise.
func tomlString(value string) (string, bool) {
	if len(value) < 2 || (value[0] != '"' && value[0] != '\'') {
		return "", false
	}
	end := strings.IndexByte(value[1:], value[0])
	if end < 0 {
		return "", false
	}
	s, rest := value[1:1+end], strings.TrimSpace(value[2+end:])
	if strings.ContainsRune(s, '\\') || (rest != "" && !strings.HasPrefix(rest, "#")) {
		return "", false
	}
	return s, true
}
