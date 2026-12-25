package agentlauncher

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"syscall"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/processenv"
)

// workSessionRSSKB bounds the memory of one interactive session unit.
const workSessionRSSKB = 2 << 20

// WorkSessions adapts the launcher to interactive work sessions: the tmux
// pane runs `sudo -n <launcher> run --turn <key> … --mode session -- <CLI>`,
// so the CLI lives in the transient unit threads-turn-<key> under the agent
// user (KillMode control-group), and Stop kills that unit's cgroup — a
// setsid descendant cannot survive (MT-T07/T10). New session units use a
// private PID/proc namespace (the pinned CLIs need proc) and run the CLI and
// then, in the same terminal, folder and unit, a shell until the person
// leaves it (owner decision, 5 Oct 2026). Exercised by the Linux/systemd
// smoke of the server repository, not by unit tests here.
type WorkSessions struct{ L *Launcher }

var _ ports.WorkSessionIsolation = WorkSessions{}

// Prepare implements [ports.WorkSessionIsolation].
func (w WorkSessions) Prepare(dir string) error { return w.L.Share(dir) }

// Wrap implements [ports.WorkSessionIsolation]. Each kept directory becomes
// `--journal <dir>`: the launcher accepts only a directory of the session
// journal tree beside the session tree and binds it over the same-named
// directory (sessions, projects, packages or .local) inside the credential
// home of the unit, so the journal and Codex's own packages never live in the
// login folder and the agent user reaches them only inside its own unit (owner
// decision, 5 Oct 2026). A Codex session with p.LoginBind runs in its own home with the CLI
// folder <home>/.codex and takes the principal's login as one bound file (IMPL-059 B2b): the
// kept directories sessions, projects and packages are then bound into that folder and .local
// into the home, and Command refuses a HOME or CODEX_HOME outside the session tree.
func (w WorkSessions) Wrap(key string, p ports.Process, kept []string) (argv, env []string, err error) {
	if err := w.L.NativeProductToolsReady(context.Background()); err != nil {
		return nil, nil, err
	}
	toolFile := p.ToolTokenFile
	if toolFile != "" && toolFile != filepath.Join(filepath.Dir(w.L.sessions), "tmux", "briefs", key+".mcp-token") {
		return nil, nil, errors.New("agent isolation: tool payload outside the private session launch tree")
	}
	p.ToolTokenFile = "" // Command never accepts private interactive payloads
	p.Env = processenv.Normalize(p.Env)
	argv, env, err = w.L.Command(p, key, workSessionRSSKB)
	if err != nil {
		return nil, nil, err
	}
	at := slices.Index(argv, "--rss-kb")
	if at < 0 || at+2 > len(argv) {
		return nil, nil, errors.New("agent isolation: launcher command shape changed")
	}
	argv = slices.Insert(argv, at+2, "--mode", "session")
	for i, dir := range kept {
		if !filepath.IsAbs(dir) || filepath.Dir(filepath.Dir(dir)) != w.journals() {
			return nil, nil, errors.New("agent isolation: kept directory outside the session journal tree")
		}
		argv = slices.Insert(argv, at+4+2*i, "--journal", dir)
	}
	if toolFile != "" {
		at = slices.Index(argv, "--")
		argv = slices.Insert(argv, at, "--session-tool-file", toolFile)
	}
	return argv, env, nil
}

// journals is HOST_STATE_ROOT/work-state/journals, the session journal tree
// beside the session tree (JOURNALS of the server's launcher).
func (w WorkSessions) journals() string {
	return filepath.Join(filepath.Dir(w.L.sessions), "work-state", "journals")
}

// Stop implements [ports.WorkSessionIsolation]: TERM, then KILL of the cgroup,
// then the root completion proof. The login folder stays where it is: the
// supervisor only proves the unit is gone, and the proof is consumed once. A failed
// proof is returned as a [ports.RecoveryError] naming the unit and can be asked for
// again. The proof is asked for whatever process started the unit: a session that
// outlived a restart of the host worker has its record too, and a key without a record
// (never dispatched, or proved already) is proven by the launcher's "no record" answer.
func (w WorkSessions) Stop(key string) error {
	w.L.Signal(syscall.SIGTERM, key)
	w.L.Signal(syscall.SIGKILL, key)
	return w.L.completeOrAbsent(key)
}
