package agentlauncher

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// syncSudo writes a launcher stand-in that records argv and stdin and exits with code.
func syncSudo(t *testing.T, code string) (sudo, out string) {
	t.Helper()
	dir := t.TempDir()
	out = filepath.Join(dir, "out")
	sudo = filepath.Join(dir, "sudo")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + out + ".argv\ncat > " + out + ".stdin\nexit " + code + "\n"
	if err := os.WriteFile(sudo, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return sudo, out
}

func TestCredentialSyncArgvStdinAndExitCodes(t *testing.T) {
	sessions := t.TempDir()
	root := filepath.Join(sessions, "r1")
	cli := filepath.Join(root, "home", ".claude")
	payload := []byte(`{"claudeAiOauth":{"accessToken":"a","expiresAt":1}}`)
	sudo, out := syncSudo(t, "0")
	l := New(Config{Sudo: sudo, Launcher: "/launch", Sessions: sessions})
	if err := l.CredentialSync(context.Background(), root, cli, "h-claude", payload); err != nil {
		t.Fatal(err)
	}
	argv, _ := os.ReadFile(out + ".argv")
	if want := "-n\n/launch\ncredential-sync\n--session-root\n" + root + "\n--cli\n" + cli + "\n--principal\nh-claude\n"; string(argv) != want {
		t.Fatalf("argv: %q", argv)
	}
	if stdin, _ := os.ReadFile(out + ".stdin"); string(stdin) != string(payload) {
		t.Fatalf("stdin: %q", stdin)
	}
	for code, check := range map[string]func(error) bool{
		"75":  func(err error) bool { b, ok := errors.AsType[SyncBusyError](err); return ok && b.Busy() },
		"126": func(err error) bool { return err != nil && !errors.As(err, new(SyncBusyError)) },
	} {
		sudo, _ := syncSudo(t, code)
		l := New(Config{Sudo: sudo, Launcher: "/launch", Sessions: sessions})
		if err := l.CredentialSync(context.Background(), root, cli, "h-claude", payload); !check(err) {
			t.Fatalf("exit %s: %v", code, err)
		}
	}
}

func TestCredentialSyncRefusesWhatTheLauncherWould(t *testing.T) {
	sessions := t.TempDir()
	root := filepath.Join(sessions, "r1")
	cli := filepath.Join(root, "home", ".claude")
	sudo, _ := syncSudo(t, "0")
	l := New(Config{Sudo: sudo, Launcher: "/launch", Sessions: sessions})
	for name, c := range map[string]struct {
		root, cli, principal string
		payload              string
	}{
		"refresh token": {root, cli, "p", `{"claudeAiOauth":{"accessToken":"a","refreshToken":"r"}}`},
		"expiry of it":  {root, cli, "p", `{"claudeAiOauth":{"refreshTokenExpiresAt":1}}`},
		"extra key":     {root, cli, "p", `{"claudeAiOauth":{},"mcpOAuth":{}}`},
		"not an object": {root, cli, "p", `[]`},
		"outside":       {root, "/etc/x", "p", `{"claudeAiOauth":{}}`},
		"other root":    {root, filepath.Join(sessions, "r2", ".claude"), "p", `{"claudeAiOauth":{}}`},
		"no principal":  {root, cli, "", `{"claudeAiOauth":{}}`},
		"too large":     {root, cli, "p", `{"claudeAiOauth":{"x":"` + string(make([]byte, maxSyncPayload)) + `"}}`},
	} {
		if err := l.CredentialSync(context.Background(), c.root, c.cli, c.principal, []byte(c.payload)); err == nil {
			t.Fatalf("%s must be refused", name)
		}
	}
}

// A Claude run takes --login-bind claude with HOME and CLAUDE_CONFIG_DIR inside the session tree;
// a config dir outside it and the OAuth token variables are refused.
func TestCommandLoginBindClaude(t *testing.T) {
	sessions := t.TempDir()
	l := New(Config{Sudo: "/sudo", Launcher: "/launch", Sessions: sessions})
	root := filepath.Join(sessions, "r1")
	p := ports.Process{
		Principal: "h-claude", LoginBind: "claude", Argv: []string{"/bin/claude", "-p"},
		Env: []string{"HOME=" + filepath.Join(root, "home"), "CLAUDE_CONFIG_DIR=" + filepath.Join(root, "attempts", "t", "cli"), "CLAUDE_CODE_SUBPROCESS_ENV_SCRUB=1"},
	}
	argv, _, err := l.Command(p, "turn", 1)
	if err != nil {
		t.Fatal(err)
	}
	if i := slices.Index(argv, "--login-bind"); i < 0 || argv[i+1] != "claude" || !slices.Contains(argv, "CLAUDE_CODE_SUBPROCESS_ENV_SCRUB=1") {
		t.Fatalf("argv: %v", argv)
	}
	p.Env = []string{"HOME=" + filepath.Join(root, "home"), "CLAUDE_CONFIG_DIR=/var/lib/principals/h-claude"}
	if _, _, err := l.Command(p, "turn", 1); err == nil {
		t.Fatal("a config dir outside the session tree must be refused")
	}
	p.Env = []string{"HOME=" + filepath.Join(root, "home"), "CLAUDE_CODE_OAUTH_TOKEN=x"}
	if _, _, err := l.Command(p, "turn", 1); err == nil {
		t.Fatal("the OAuth token variable must be refused")
	}
}
