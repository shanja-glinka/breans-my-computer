package codexcli

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// probeRunner answers only the version probe; any other command fails the test (the sign-in check starts no CLI).
type probeRunner struct {
	t     *testing.T
	calls int
}

func (r *probeRunner) Resolve(string) (ports.Binary, error) {
	return ports.Binary{Path: "/bin/codex", Digest: "sha256:x"}, nil
}

func (r *probeRunner) Run(_ context.Context, p ports.Process) ([]byte, error) {
	r.calls++
	if len(p.Argv) != 2 || p.Argv[1] != "--version" {
		r.t.Fatalf("the probe started %v", p.Argv)
	}
	return []byte("codex-cli " + clisupport.CodexChecked + "\n"), nil
}

func writeFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestOwnComputerSignInByLocalFilesOnly: the sign-in of Codex is read from CODEX_HOME without starting the CLI (review
// r1-computer F05, F06): auth.json is a sign-in; without it the file store is «missing», a keyring or auto store is
// «unchecked» (never read), a platform host checks nothing.
func TestOwnComputerSignInByLocalFilesOnly(t *testing.T) {
	cases := []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"signed in", map[string]string{"auth.json": "{}"}, ports.LoginPresent},
		{"no file, default store", nil, ports.LoginMissing},
		{"no file, file store", map[string]string{"config.toml": "cli_auth_credentials_store = \"file\"\n"}, ports.LoginMissing},
		{"keyring", map[string]string{"config.toml": "model = \"x\"\ncli_auth_credentials_store = \"keyring\" # mac\n"}, ports.LoginUnchecked},
		{"auto", map[string]string{"config.toml": "cli_auth_credentials_store = 'auto'\n"}, ports.LoginUnchecked},
		// Review r2-computer R06: a store not established for certain is unchecked, never «missing».
		{"a store named in a table is not certain", map[string]string{"config.toml": "[profiles.x]\ncli_auth_credentials_store = \"keyring\"\n"}, ports.LoginUnchecked},
		{"quoted key", map[string]string{"config.toml": "\"cli_auth_credentials_store\" = \"keyring\"\n"}, ports.LoginUnchecked},
		{"quoted key, file store", map[string]string{"config.toml": "'cli_auth_credentials_store' = 'file'\n"}, ports.LoginMissing},
		{"dotted key", map[string]string{"config.toml": "a.cli_auth_credentials_store = \"file\"\n"}, ports.LoginUnchecked},
		{"unquoted value", map[string]string{"config.toml": "cli_auth_credentials_store = keyring\n"}, ports.LoginUnchecked},
		{"repeated key", map[string]string{"config.toml": "cli_auth_credentials_store = \"file\"\ncli_auth_credentials_store = \"keyring\"\n"}, ports.LoginUnchecked},
		// Review r3-computer T08: an escape in a quoted key may spell the setting; the store is then not certain.
		{"escaped key", map[string]string{"config.toml": "\"\\u0063li_auth_credentials_store\" = \"keyring\"\n"}, ports.LoginUnchecked},
		{"tables without the key", map[string]string{"config.toml": "cli_auth_credentials_store = \"file\"\n[profiles.x]\nmodel = \"y\"\n"}, ports.LoginMissing},
	}
	for _, c := range cases {
		home := t.TempDir()
		for name, text := range c.files {
			writeFile(t, filepath.Join(home, name), text)
		}
		runner := &probeRunner{t: t}
		caps, err := New(Config{Bin: "codex", Runner: runner, OwnLogin: true, Env: []string{"CODEX_HOME=" + home}}).Probe(context.Background())
		if err != nil || caps.Login != c.want || runner.calls != 1 {
			t.Fatalf("%s: login %q, calls %d, err %v", c.name, caps.Login, runner.calls, err)
		}
	}
	runner := &probeRunner{t: t}
	if caps, _ := New(Config{Bin: "codex", Runner: runner, Isolated: true}).Probe(context.Background()); caps.Login != "" {
		t.Fatalf("a platform host checked the sign-in: %q", caps.Login)
	}
	if got := New(Config{OwnLogin: true}).LoginState(context.Background()); got != ports.LoginUnchecked {
		t.Fatalf("no home: %q", got)
	}
}
