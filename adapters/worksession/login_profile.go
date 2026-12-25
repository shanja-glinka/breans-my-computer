package worksession

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// profileProbeTimeout bounds one probe of a login command: claude auth status answers offline, and the stub of Codex exits at once.
const profileProbeTimeout = 5 * time.Second

// profileProbeOutput caps what a probe may print; the answer of claude auth status is a few hundred bytes.
const profileProbeOutput = 64 << 10

// LoginProfiles implements [ports.LoginProfileProber] with the login command itself (IMPL-087 sessions v1, D-192 item 13). Claude: the
// command runs "auth status", whose answer names configDirectory and projectsDirectory as the CLI chose them, whatever the wrapper did with
// CLAUDE_CONFIG_DIR (sample S7a). Codex has no offline probe: the command runs "--version" with a private stub named codex first on PATH,
// and the stub writes the CODEX_HOME and HOME the wrapper gives it and exits (S7b, S9b); a wrapper that runs Codex by an absolute path
// never reaches the stub, and its folders stay unproven (S9c).
type LoginProfiles struct{}

var _ ports.LoginProfileProber = LoginProfiles{}

// Prove implements [ports.LoginProfileProber].
func (LoginProfiles) Prove(ctx context.Context, executor, bin string, env []string) (ports.LoginProfile, error) {
	if !filepath.IsAbs(bin) {
		return ports.LoginProfile{}, ports.ErrProfileUnproven
	}
	ctx, cancel := context.WithTimeout(ctx, profileProbeTimeout)
	defer cancel()
	switch executor {
	case FormatClaude:
		return proveClaude(ctx, bin, env)
	case FormatCodex:
		return proveCodex(ctx, bin, env)
	}
	return ports.LoginProfile{}, ports.ErrProfileUnproven
}

// proveClaude reads the folders of a Claude login from "auth status". The command exits 1 when it is signed out, and still names its
// folders; only an answer that is not that JSON is no proof.
func proveClaude(ctx context.Context, bin string, env []string) (ports.LoginProfile, error) {
	cmd := exec.CommandContext(ctx, bin, "auth", "status")
	cmd.Env = env
	out := &cappedBuffer{limit: profileProbeOutput}
	cmd.Stdout = out
	cmd.WaitDelay = time.Second
	_ = cmd.Run() // a signed-out CLI exits 1 with its answer
	var status struct {
		LoggedIn          *bool  `json:"loggedIn"`
		ConfigDirectory   string `json:"configDirectory"`
		ProjectsDirectory string `json:"projectsDirectory"`
	}
	if json.Unmarshal(bytes.TrimSpace(out.b), &status) != nil || status.LoggedIn == nil {
		return ports.LoginProfile{}, ports.ErrProfileUnproven
	}
	if !existingDir(status.ConfigDirectory) || !filepath.IsAbs(status.ProjectsDirectory) {
		return ports.LoginProfile{}, ports.ErrProfileUnproven
	}
	return ports.LoginProfile{
		ConfigDir: filepath.Clean(status.ConfigDirectory), JournalRoot: filepath.Clean(status.ProjectsDirectory), LoggedOut: !*status.LoggedIn,
	}, nil
}

// codexStub is the codex a probe puts first on PATH: it writes the folders the wrapper gives it to the report and exits.
const codexStub = "#!/bin/sh\nprintf 'CODEX_HOME=%s\\nHOME=%s\\n' \"$CODEX_HOME\" \"$HOME\" > \"$BREANS_PROFILE_REPORT\"\nexit 0\n"

// proveCodex reads the folders of a Codex login through the stub. The journal root is CODEX_HOME/sessions, or HOME/.codex/sessions when
// the wrapper leaves CODEX_HOME empty, as Codex itself reads them.
func proveCodex(ctx context.Context, bin string, env []string) (ports.LoginProfile, error) {
	dir, err := os.MkdirTemp("", "breans-profile-")
	if err != nil {
		return ports.LoginProfile{}, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	stubs := filepath.Join(dir, "bin")
	if err := os.Mkdir(stubs, 0o700); err != nil {
		return ports.LoginProfile{}, err
	}
	if err := os.WriteFile(filepath.Join(stubs, "codex"), []byte(codexStub), 0o700); err != nil { //nolint:gosec // an executable stub in a private folder
		return ports.LoginProfile{}, err
	}
	report := filepath.Join(dir, "report")
	path := stubs
	if p := lastValue(env, "PATH"); p != "" {
		path += string(os.PathListSeparator) + p
	}
	cmd := exec.CommandContext(ctx, bin, "--version")
	cmd.Env = append(append([]string{}, env...), "PATH="+path, "BREANS_PROFILE_REPORT="+report)
	cmd.Stdout = &cappedBuffer{limit: profileProbeOutput}
	cmd.WaitDelay = time.Second
	_ = cmd.Run()                   // only the report counts: a wrapper that bypasses the stub runs the real --version, which proves nothing
	raw, err := os.ReadFile(report) //nolint:gosec // the report of the stub in the private folder of this probe
	if err != nil {
		return ports.LoginProfile{}, ports.ErrProfileUnproven
	}
	values := map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(raw))
	for sc.Scan() {
		if k, v, ok := strings.Cut(sc.Text(), "="); ok {
			values[k] = v
		}
	}
	home := values["CODEX_HOME"]
	if home == "" && filepath.IsAbs(values["HOME"]) {
		home = filepath.Join(values["HOME"], ".codex")
	}
	if !existingDir(home) {
		return ports.LoginProfile{}, ports.ErrProfileUnproven
	}
	home = filepath.Clean(home)
	return ports.LoginProfile{ConfigDir: home, JournalRoot: filepath.Join(home, JournalDir(FormatCodex))}, nil
}

// existingDir reports whether p is an absolute path of an existing directory.
func existingDir(p string) bool {
	if !filepath.IsAbs(p) {
		return false
	}
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

// lastValue is the last value of name in env, "" when it has none.
func lastValue(env []string, name string) string {
	for _, kv := range slices.Backward(env) {
		if v, ok := strings.CutPrefix(kv, name+"="); ok {
			return v
		}
	}
	return ""
}

// cappedBuffer keeps the start of what a probe prints and drops the rest, so a long answer never stops the process.
type cappedBuffer struct {
	b     []byte
	limit int
}

// Write implements io.Writer; it never fails.
func (c *cappedBuffer) Write(p []byte) (int, error) {
	if room := c.limit - len(c.b); room > 0 {
		c.b = append(c.b, p[:min(len(p), room)]...)
	}
	return len(p), nil
}
