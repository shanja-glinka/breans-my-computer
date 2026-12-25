package hostworker

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports/providerwire"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/answerpassport"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/personalv1"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

// The chat route into a main session (owner decision, 5 Oct 2026; concept
// 09 §18): a chat message of the personal conversation is typed into the
// running agent CLI only between turns — the CLI's journal shows no open
// turn, its screen shows the prompt and the person has not typed into the
// terminal for a moment — at most once (by command id), one message at a
// time per session. The agent's final answer to exactly that message is
// read from the journal and reported as the command's result; turns the
// person typed in the terminal are never reported.

// Executors with session journals.
const (
	executorCodex  = "codex"
	executorClaude = "claude"
)

// Bounds of the chat route.
const (
	// inputStartGrace is how long a message may wait for its session to
	// appear on this host (its start command may still be queued).
	inputStartGrace = 2 * time.Minute
	// inputAcceptGrace is how long a typed message may take to appear in
	// the journal as the person's message of a turn.
	inputAcceptGrace = 2 * time.Minute
	// openingGrace is how long a chat message waits for a new session's first prompt to finish; after it the message
	// is given up before it is typed, so an ordinary chat turn answers it.
	openingGrace = 2 * time.Minute
	// resumeGrace is how soon after a resume an exit of the CLI means that
	// it could not resume (a new session then takes the message).
	resumeGrace = 90 * time.Second
	// claudeStale is how long Claude Code may sit idle at its prompt with an
	// open turn before the turn counts as interrupted (Esc before its first
	// answer records no end).
	claudeStale = 5 * time.Second
	// idleTail is how much of a long journal is read to learn whether a turn runs.
	idleTail = 4 << 20
)

// keyState is what this host knows of one session it started; it survives
// a restart of the host worker (Root/keys/<key>.json).
type keyState struct {
	// ProductTools records configured launch, not proof of restart reconnection.
	ProductTools bool   `json:"productTools,omitempty"`
	Key          string `json:"key"`
	// ConversationID is the conversation the session belongs to; a personal computer asks for its access by it (IMPL-125).
	ConversationID string `json:"conversationId,omitempty"`
	Workspace      string `json:"workspace"`
	Executor       string `json:"executor"`
	NativeID       string `json:"nativeId,omitempty"`
	Dir            string `json:"dir"`
	// Started is when this host started the session (unix milliseconds).
	Started int64 `json:"startedMs"`
	// CLIVersion is the version of the CLI that was started for this session: its journal format is read by it until the journal
	// names the version itself (the first message of a new session can come before that).
	CLIVersion string `json:"cliVersion,omitempty"`
	// Resume is true while a resumed session has not shown that it resumed:
	// an early exit of its CLI starts a new session instead.
	Resume bool `json:"resume,omitempty"`
	// Note is session_restarted when the resume failed.
	Note string `json:"note,omitempty"`
	// Typed is true once a chat message was typed into the session.
	Typed bool `json:"typed,omitempty"`
	// Opening is true while a new session's first prompt (its task or the open-session greeting) has not shown as a
	// finished turn of its journal. A chat message typed meanwhile joins that prompt in the CLI's input and is never
	// answered as itself (stage, 1 Nov 2026: Codex 0.161 took "Reply with one word: Ready." and the message as one turn).
	Opening bool `json:"opening,omitempty"`
	// Journal is true when this host can read the session's journal: the
	// owner's own CLI home, or a session journal directory of the session tree.
	// A session without one never gets a chat message.
	Journal bool `json:"journal,omitempty"`
	// Principal names the principal whose login folder the session runs in.
	Principal string `json:"principal,omitempty"`
	// Lease is the credential lease home of a session that an earlier version of this
	// worker started on a copy of the login (before D-92 item 9). It is read only: a
	// session with a lease is stopped at the next start, never adopted (retireLegacy).
	Lease string `json:"lease,omitempty"`
	// Profile is the worker profile snapshot the session started with, when it installed external routes (IMPL-059 B8d3).
	// Restart recovery reads the snapshot again from it; it holds no value.
	Profile *workerSnapshot `json:"workerProfile,omitempty"`
	// ExternalUnavailable is true once the external routes of the profile could not be installed: the session then runs
	// without them for the rest of its life, and the mark survives a restart (IMPL-059 B8d3).
	ExternalUnavailable bool `json:"externalToolsUnavailable,omitempty"`
	// LoginID and LoginGeneration are the provider login of the computer the pane runs on from its start to its stop, and TrialOwner the
	// owner of the trial it holds there (IMPL-087 sessions v1); empty without one.
	LoginID         string `json:"loginId,omitempty"`
	LoginGeneration int64  `json:"loginGeneration,omitempty"`
	TrialOwner      string `json:"trialOwner,omitempty"`
	// JournalRoot is the journal folder the CLI of a command login named for this pane (CommandLogin); empty reads journalRoot.
	JournalRoot  string `json:"journalRoot,omitempty"`
	CommandLogin bool   `json:"commandLogin,omitempty"`
	// Resumed is true for a pane that resumed a native session; BindingProven once the native session is proven to be this pane's: found
	// in the login's folder for a resume, or holding a turn of a message typed into this pane (Sol r4 B4).
	Resumed       bool `json:"resumed,omitempty"`
	BindingProven bool `json:"bindingProven,omitempty"`
	// NativeOwned is true when the native session is this pane's own: an id the start gave the CLI (Claude) or resumed, or the one Codex
	// rollout created after the start while no other pane of the same folders is without a proven one of its own. Without it the binding
	// stays unknown: the journal is read as before IMPL-087, but the login is never reported with the native session, no refusal in it marks
	// the login, and the next session starts new (code review R3, round 4).
	NativeOwned bool `json:"nativeOwned,omitempty"`
	// Refused is the reason the provider refused the login of the pane (login_refused:<cause> or provider_limit:<moment>); the pane stops
	// once RefusedReported says the Orchestrator was told. PendingOutcome is a refusal not yet written to the registry.
	Refused         string          `json:"refused,omitempty"`
	RefusedReported bool            `json:"refusedReported,omitempty"`
	PendingOutcome  *pendingOutcome `json:"pendingOutcome,omitempty"`
}

// startArgs is how a session started, kept to start it anew.
type startArgs struct {
	args      ws1.StartArgs
	principal string
}

// hostInput is one chat message for a main session (Root/inputs/<id>.json).
type hostInput struct {
	// HelpSignals persists one signal outcome per need of this exact input.
	HelpSignals map[string]personalv1.HelpRaiseResponse `json:"helpSignals,omitempty"`
	// ticket is the admission of this message while its result is pending (IMPL-059 B15c); nil once it has a result.
	ticket *Ticket
	// Runtime is exact journal evidence retained for terminal-report recovery.
	Runtime       *answerpassport.NativeRuntime `json:"runtime,omitempty"`
	ToolTraces    []producttools.Trace          `json:"toolTraces,omitempty"`
	ToolRemaining int64                         `json:"toolRemaining,omitempty"`
	// Invalidated prevents a late result from being presented as a current answer.
	Invalidated bool `json:"invalidated,omitempty"`
	// ResumeAttempted keeps one recovery per input even if the worker restarts again.
	ResumeAttempted bool            `json:"resumeAttempted,omitempty"`
	CommandID       string          `json:"commandId"`
	Args            ws1.InputArgs   `json:"args"`
	Status          string          `json:"status"`
	Reason          string          `json:"reason,omitempty"`
	Reply           string          `json:"reply,omitempty"`
	Usage           *ws1.InputUsage `json:"usage,omitempty"`
	Path            string          `json:"path,omitempty"`
	Offset          int64           `json:"offset"`
	TurnID          string          `json:"turnId,omitempty"`
	// NativeID is the session linked to this input's journal turn, not current config.
	NativeID string    `json:"nativeId,omitempty"`
	Created  time.Time `json:"created"`
	Typed    time.Time `json:"typed"`
	// Reported is the last status Orchestrator stored.
	Reported string `json:"reported,omitempty"`

	// canInterrupt is never persisted: an adopted input has no proof of
	// manual byte writes before this worker restarted.
	canInterrupt bool
	tracker      ports.JournalTracker
	changed      time.Time
	report       func(ports.HostCommandUpdate)
}

// idleJournal follows the journal of a session to know whether a turn runs.
type idleJournal struct {
	path    string
	tracker ports.JournalTracker
	changed time.Time
}

func terminalInput(status string) bool {
	return status == ws1.InputAnswered || status == ws1.InputUndelivered
}

// newSessionID is a random UUID (version 4): a new Claude session id.
func newSessionID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// stateDir holds what the host keeps of its sessions outside every session
// tree and login folder: Root/work-state (0700; provisioned on a shared host, whose
// Root the host worker cannot write).
func (m *WorkSessions) stateDir() string  { return filepath.Join(m.cfg.Root, "work-state") }
func (m *WorkSessions) keysDir() string   { return filepath.Join(m.stateDir(), "keys") }
func (m *WorkSessions) inputsDir() string { return filepath.Join(m.stateDir(), "inputs") }

// journalsDir holds the session journals, one directory per session tree.
func (m *WorkSessions) journalsDir() string { return filepath.Join(m.stateDir(), "journals") }

// writeState writes v as a private JSON file atomically.
func writeState(path string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return writePrivate(path, raw)
}

// writePrivate writes raw bytes to a 0600 file atomically (IMPL-059 B8d2c; see [writePrivateGroup]).
func writePrivate(path string, raw []byte) error {
	return writePrivateGroup(path, raw, 0)
}

// writePrivateGroup writes raw bytes to the file at path atomically. The bytes go to a temporary file of the same folder
// whose name is random and which is created exclusively without following a link (O_CREAT|O_EXCL|O_NOFOLLOW), so an
// agent-planted link at a predictable name is never written through. The file is fsynced and renamed over path. When
// group is positive the file gets that group and mode 0640, set on the open descriptor, never by path. A path that is a
// symlink or another non-regular file is refused and nothing is written through it.
func writePrivateGroup(path string, raw []byte, group int) error {
	info, err := os.Lstat(path)
	switch {
	case err == nil && !info.Mode().IsRegular():
		return errors.New("private file is not a regular file")
	case err != nil && !errors.Is(err, os.ErrNotExist):
		return err
	}
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return err
	}
	tmp := path + "." + fmt.Sprintf("%x", suffix[:]) + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600) //nolint:gosec // G304: tmp is a random name beside path, created exclusively without following a link
	if err != nil {
		return err
	}
	done := false
	defer func() {
		if !done {
			_ = f.Close()
			_ = os.Remove(tmp)
		}
	}()
	if group > 0 {
		if err := f.Chown(-1, group); err != nil {
			return err
		}
		if err := f.Chmod(0o640); err != nil {
			return err
		}
	}
	if _, err := f.Write(raw); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	done = true
	return nil
}

// load reads the sessions and chat messages a previous run left. Without
// its state directory the host runs on (logged): sessions start without a
// separate journal and nothing survives a restart.
func (m *WorkSessions) load() error {
	for _, dir := range []string{m.keysDir(), m.inputsDir(), m.journalsDir()} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			m.log.Warn("work session state directory unavailable", slog.String("dir", m.stateDir()), slog.Any("error", err))
			return nil
		}
	}
	keys, _ := filepath.Glob(filepath.Join(m.keysDir(), "*.json"))
	for _, f := range keys {
		var k keyState
		raw, err := os.ReadFile(f) //nolint:gosec // this host's own state directory
		if err == nil && json.Unmarshal(raw, &k) == nil && orch.ValidWorkKey(k.Key) && filepath.Base(f) == k.Key+".json" {
			m.keys[k.Key] = &k
		}
	}
	m.adoptClaudeSessions()
	inputs, _ := filepath.Glob(filepath.Join(m.inputsDir(), "*.json"))
	for _, f := range inputs {
		var in hostInput
		raw, err := os.ReadFile(f) //nolint:gosec // this host's own state directory
		if err == nil && json.Unmarshal(raw, &in) == nil && in.CommandID != "" && filepath.Base(f) == in.CommandID+".json" {
			if in.Status == ws1.InputQueued {
				in.Status = ws1.InputUndelivered
				in.Reason = "input_outcome_unknown"
				in.Reported = ""
			}
			if !terminalInput(in.Status) {
				// A message without a result is accepted work again; the gate is open at start (IMPL-059 B15c).
				in.ticket, _ = m.cfg.Gate.Enter("input")
			}
			m.inputs[in.CommandID] = &in
		}
	}
	return nil
}

// remember records a started session.
func (m *WorkSessions) remember(k *keyState, start startArgs) {
	m.mu.Lock()
	m.keys[k.Key] = k
	m.starts[k.Key] = start
	delete(m.idle, k.Key)
	// A new pane of the key answers its own messages: a refusal of an earlier start no longer does.
	delete(m.refusals, k.Key)
	m.mu.Unlock()
	m.persistKey(k.Key)
}

// saveKey persists a changed session state.
func (m *WorkSessions) saveKey(k *keyState) {
	m.persistKey(k.Key)
}

// persistKey writes the latest state of key to its state file. The state is copied and written under stateMu together, so a write
// never lands after a newer state of the same key: a save that copied the state before a mark cannot write it back without the mark
// (IMPL-059 B8d3). A key that is no longer remembered writes nothing.
func (m *WorkSessions) persistKey(key string) {
	m.stateMu.Lock()
	defer m.stateMu.Unlock()
	m.persistKeyLocked(key)
}

// persistKeyLocked is persistKey for a caller that holds stateMu.
func (m *WorkSessions) persistKeyLocked(key string) {
	m.mu.Lock()
	k := m.keys[key]
	var state keyState
	if k != nil {
		state = *k
	}
	m.mu.Unlock()
	if k == nil {
		return
	}
	if err := writeState(filepath.Join(m.keysDir(), key+".json"), &state); err != nil {
		m.log.Warn("work session state not saved", slog.Any("error", err))
	}
}

// forget drops a stopped session's state.
func (m *WorkSessions) forget(key string) {
	m.closeWorkTool(key)
	m.untrackCopy(key)
	// The state file goes under stateMu with the entry: no save that copied the state before can write it back afterwards.
	m.stateMu.Lock()
	defer m.stateMu.Unlock()
	m.mu.Lock()
	delete(m.keys, key)
	m.mu.Unlock()
	_ = os.Remove(filepath.Join(m.keysDir(), key+".json"))
}

func (m *WorkSessions) key(key string) *keyState {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.keys[key]
}

// envValue is the value of name in env, or "".
func envValue(env []string, name string) string {
	for _, kv := range slices.Backward(env) {
		if v, ok := strings.CutPrefix(kv, name+"="); ok {
			return v
		}
	}
	return ""
}

// journalRoot is where the journals of a session tree's CLI are: the
// session journal directory of the session tree, or on the owner's own
// computer the CLI's own home (~/.codex/sessions, ~/.claude/projects).
func (m *WorkSessions) journalRoot(executor, ws string) string {
	if m.cfg.Journals == nil {
		return ""
	}
	sub := m.cfg.Journals.Dir(executor)
	if sub == "" {
		return ""
	}
	if m.cfg.OwnLogin {
		home := envValue(m.cfg.Env, "HOME")
		base := envValue(m.cfg.Env, "CODEX_HOME")
		if executor == executorClaude {
			base = envValue(m.cfg.Env, "CLAUDE_CONFIG_DIR")
		}
		if base == "" && home != "" {
			base = filepath.Join(home, "."+executor)
		}
		if base == "" {
			return ""
		}
		return filepath.Join(base, sub)
	}
	return filepath.Join(m.journalsDir(), ws, sub)
}

// keyJournalRoot is the journal folder of the pane of k: the one the CLI of its login named, else journalRoot.
func (m *WorkSessions) keyJournalRoot(k *keyState) string {
	if k.JournalRoot != "" {
		return k.JournalRoot
	}
	return m.journalRoot(k.Executor, k.Workspace)
}

// journalDir creates the session journal directory of a session tree and
// returns it; "" on the owner's computer (the CLI keeps its own) or for an
// executor without journals. With agent isolation the directory belongs to
// the agent's group (2770) so the CLI writes there inside its unit; its
// parents stay 0700, so no other unit or user reaches it.
func (m *WorkSessions) journalDir(executor, ws string) (string, error) {
	if m.cfg.OwnLogin {
		return "", nil
	}
	dir := m.journalRoot(executor, ws)
	if dir == "" {
		return "", nil
	}
	if err := os.Mkdir(filepath.Dir(dir), 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	if err := m.shareDir(dir); err != nil {
		return "", err
	}
	return dir, nil
}

// shareDir creates a kept directory of a session tree; with agent isolation
// it belongs to the agent's group (2770) so the CLI writes there inside its
// unit, while its parents stay 0700.
func (m *WorkSessions) shareDir(dir string) error {
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() {
		return errors.New("kept session directory is not a directory")
	}
	if m.cfg.JournalGroup > 0 {
		if err := os.Chown(dir, -1, m.cfg.JournalGroup); err != nil {
			return err
		}
		if err := os.Chmod(dir, 0o2770); err != nil { //nolint:gosec // the agent's CLI writes here inside its unit; the parents stay 0700
			return err
		}
	}
	return nil
}

// codexOwnDirs is where Codex installs for itself in its homes when the
// person updates it inside a session (install.sh, the app-server daemon):
// releases under $CODEX_HOME/packages and the visible command under
// ~/.local/bin (HOME is the session home on a shared host). They are kept with
// the session tree and bound into the unit only: packages into the session's
// CLI folder, .local into its home, so a session's update stays with its
// session tree (09 §18).
func codexOwnDirs() []string { return []string{"packages", ".local"} }

// keptDirs are the session tree's directories bound into a unit with a
// login folder: its journal and, for Codex, its own packages.
func (m *WorkSessions) keptDirs(executor, ws, journal string) ([]string, error) {
	if journal == "" {
		return nil, nil
	}
	kept := []string{journal}
	if executor != executorCodex {
		return kept, nil
	}
	for _, name := range codexOwnDirs() {
		dir := filepath.Join(m.journalsDir(), ws, name)
		if err := m.shareDir(dir); err != nil {
			return nil, err
		}
		kept = append(kept, dir)
	}
	return kept, nil
}

// claudeSessionMargin is how long a new Claude session's access token must still live, in total:
// the host refreshes it and rewrites the session's copy, so only the CLI's own refresh window
// ([ClaudeSelfRefreshWindow], 5 minutes) and one cycle of the refresher (5 minutes) are needed.
// The seed counts it once and adds nothing.
const claudeSessionMargin = 2 * ClaudeSelfRefreshWindow

// claudeLogin gives a Claude session its home and CLI folder (IMPL-059 B2b-2): HOME is the
// session home, CLAUDE_CONFIG_DIR is <home>/.claude, made by the root launcher, seeded with the
// product config, the trust record of the session's work folder and the account of the login,
// and kept for the life of the session. Its .credentials.json is the host's copy without the
// refresh token, rewritten after every refresh while the session lives (the returned untrack
// ends that). The principal's folder is never the session's home. A principal under a recovery
// hold, without a login or whose access token is too short takes no session.
func (m *WorkSessions) claudeLogin(ctx context.Context, principalID string, p ports.PrincipalInfo, home, dir string) (cli string, untrack func(), reason string) {
	none := func() {}
	if p.AuthMode != "cli_login" {
		return "", none, "credential_home_unavailable"
	}
	if gate, ok := m.cfg.Credentials.(RecoveryGate); ok && gate.Gate(ctx, principalID) != nil {
		return "", none, "credential_recovery_hold"
	}
	if version, err := m.cfg.Credentials.Version(ctx, principalID); err != nil || version == "" {
		return "", none, "credential_missing"
	}
	bound, ok := m.cfg.Credentials.(boundCredentials)
	seeder, seeds := m.cfg.Credentials.(ClaudeSeeder)
	if !ok || !seeds || !bound.LoginBound() {
		return "", none, "credential_home_unavailable"
	}
	cli = filepath.Join(home, ".claude")
	if err := bound.PrepareCLIFolder(ctx, principalID, executorClaude, cli, []string{dir}); err != nil {
		if errors.Is(err, ErrRecoveryHold) {
			return "", none, "credential_recovery_hold"
		}
		return "", none, "credential_home_unavailable"
	}
	untrack, err := seeder.SeedClaudeCopy(ctx, principalID, filepath.Dir(home), cli, claudeSessionMargin, true)
	if err != nil {
		return "", none, claudeSeedRefusal(err)
	}
	return cli, untrack, ""
}

// trackCopy remembers what ends the live copy registration of key's Claude session.
func (m *WorkSessions) trackCopy(key string, untrack func()) {
	m.mu.Lock()
	prev := m.copies[key]
	if m.copies == nil {
		m.copies = map[string]func(){}
	}
	m.copies[key] = untrack
	m.mu.Unlock()
	if prev != nil {
		prev()
	}
}

// untrackCopy ends the live copy registration of key's session, if any.
func (m *WorkSessions) untrackCopy(key string) {
	m.mu.Lock()
	untrack := m.copies[key]
	delete(m.copies, key)
	m.mu.Unlock()
	if untrack != nil {
		untrack()
	}
}

// adoptClaudeSessions registers the Claude sessions a previous process started, so the next
// refresh cycle rewrites their copies. A session that is no longer alive is dropped by forget.
func (m *WorkSessions) adoptClaudeSessions() {
	adopter, ok := m.cfg.Credentials.(ClaudeAdopter)
	if !ok {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for key, k := range m.keys {
		if k.Executor != executorClaude || k.Principal == "" {
			continue
		}
		if m.copies == nil {
			m.copies = map[string]func(){}
		}
		home := m.sessionHome(workspace(key, k.Workspace))
		m.copies[key] = adopter.AdoptClaudeCopy(k.Principal, filepath.Dir(home), filepath.Join(home, ".claude"))
	}
}

// codexLogin gives a Codex session its home and CLI folder (IMPL-059 B2b): HOME is the session
// home, CODEX_HOME is <home>/.codex, made by the root launcher, seeded here with the product
// config and the trust record of the session's work folder, and kept for the life of the
// session. The principal's folder is never the session's home. A principal under a recovery
// hold, without a login or whose login file belongs to another account takes no session. It
// returns the CLI folder, or a refusal reason.
func (m *WorkSessions) codexLogin(ctx context.Context, principalID string, p ports.PrincipalInfo, home, dir string) (cli, reason string) {
	if p.AuthMode != "cli_login" {
		return "", "credential_home_unavailable"
	}
	// A principal whose last CLI was not proven stopped takes no new session (D-92 item 9).
	if gate, ok := m.cfg.Credentials.(RecoveryGate); ok && gate.Gate(ctx, principalID) != nil {
		return "", "credential_recovery_hold"
	}
	if version, err := m.cfg.Credentials.Version(ctx, principalID); err != nil || version == "" {
		return "", "credential_missing"
	}
	bound, ok := m.cfg.Credentials.(boundCredentials)
	if !ok || !bound.LoginBound() {
		return "", "credential_home_unavailable"
	}
	if err := bound.VerifyLogin(ctx, principalID); err != nil {
		return "", loginRefusal(err)
	}
	cli = filepath.Join(home, ".codex")
	if err := bound.PrepareCLIFolder(ctx, principalID, executorCodex, cli, []string{dir}); err != nil {
		if errors.Is(err, ErrRecoveryHold) {
			return "", "credential_recovery_hold"
		}
		return "", "credential_home_unavailable"
	}
	return cli, ""
}

// nativeID is the CLI's own session id of key, learned from Codex's journal
// when Codex chose it. The native id is chosen as before IMPL-087 (the first rollout no other pane holds), so answers are read as they
// were. On a pane of a provider login that rollout is also the pane's own (NativeOwned) only when it is the one candidate created after
// the pane's start among the rollouts no other pane holds as proven its own (NativeOwned), and no other pane of the same folders is without
// such a proven one — a pane started before the announcement, without a login, counts too: its guess is no proof and may be this pane's
// rollout. A message text proves nothing: the person may type the same text into another pane by hand. An unowned rollout binds no login
// and no refusal in it marks one (code review R3, rounds 4 and 5).
func (m *WorkSessions) nativeID(key string) string {
	k := m.key(key)
	if k == nil {
		return ""
	}
	m.mu.Lock()
	native, executor, root, login := k.NativeID, k.Executor, k.JournalRoot, k.LoginID
	// taken are the rollouts other panes hold, which no reading of this pane takes again; owned are the ones proven theirs, the only ones a
	// proof of ownership may leave out.
	taken, owned := map[string]bool{}, map[string]bool{}
	for other, s := range m.keys {
		if other != key && s.NativeID != "" {
			taken[s.NativeID] = true
			if s.NativeOwned {
				owned[s.NativeID] = true
			}
		}
	}
	m.mu.Unlock()
	if native != "" || m.cfg.Journals == nil {
		return native
	}
	if root == "" {
		root = m.journalRoot(executor, k.Workspace)
	}
	since := time.UnixMilli(k.Started)
	if login == "" {
		found, _ := m.cfg.Journals.Discover(executor, root, k.Dir, since, taken)
		if found == "" {
			return ""
		}
		m.mu.Lock()
		if k.NativeID == "" {
			k.NativeID = found
		}
		found = k.NativeID
		m.mu.Unlock()
		m.saveKey(k)
		return found
	}
	found, _ := m.cfg.Journals.Discover(executor, root, k.Dir, since, taken)
	if found == "" {
		return ""
	}
	candidates := m.rollouts(executor, root, k.Dir, since, owned)
	m.mu.Lock()
	if k.NativeID == "" {
		k.NativeID = found
		k.NativeOwned = len(candidates) == 1 && candidates[0] == found && !m.hasRivalLocked(key, executor, root, k.Dir)
	}
	native = k.NativeID
	m.mu.Unlock()
	m.saveKey(k)
	return native
}

// maxRollouts bounds the candidates one search reads.
const maxRollouts = 8

// rollouts are the candidate rollouts of a pane of dir started at since: every one Discover finds outside taken (the rollouts other panes
// hold as proven their own).
func (m *WorkSessions) rollouts(executor, root, dir string, since time.Time, taken map[string]bool) []string {
	seen := maps.Clone(taken)
	var out []string
	for range maxRollouts {
		id, _ := m.cfg.Journals.Discover(executor, root, dir, since, seen)
		if id == "" {
			break
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

// ownsNative reports whether the native session of key is the pane's own (keyState.NativeOwned); a pane on no provider login has nothing
// to mark and counts as its own, as before.
func (m *WorkSessions) ownsNative(key string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := m.keys[key]
	return k != nil && (k.LoginID == "" || k.NativeOwned)
}

// hasRivalLocked reports whether another pane of executor in the same journal folder and working folder has no native session of its own
// proven yet — none at all, or one only guessed, on a provider login or without one (a pane started before the announcement) — so a
// rollout found there may be its. m.mu is held.
func (m *WorkSessions) hasRivalLocked(key, executor, root, dir string) bool {
	for other, s := range m.keys {
		if other == key || s.Executor != executor || filepath.Clean(s.Dir) != filepath.Clean(dir) {
			continue
		}
		if s.NativeID != "" && s.NativeOwned {
			continue
		}
		sroot := s.JournalRoot
		if sroot == "" {
			sroot = m.journalRoot(s.Executor, s.Workspace)
		}
		if filepath.Clean(sroot) == filepath.Clean(root) {
			return true
		}
	}
	return false
}

// journalVersion is the CLI version whose journal format a session's
// messages are read by: the version its journal records (the owner may run
// a newer CLI than the host's pinned one), or, before the journal exists,
// the version of the CLI that was started for the session, read when it started (the probe of the host's start only when the
// session predates that record).
func (m *WorkSessions) journalVersion(key, executor string) string {
	if path := m.journalPath(key); path != "" {
		if version := m.cfg.Journals.Version(executor, path); version != "" {
			return version
		}
	}
	if k := m.key(key); k != nil && k.CLIVersion != "" {
		return k.CLIVersion
	}
	return m.cfg.Versions[executor]
}

// launchVersion is the CLI version of a session: the one the launch chose together with the executable, else the one read now.
func (m *WorkSessions) launchVersion(launch ports.InteractiveLaunch, executor string) string {
	if launch.CLIVersion != "" {
		return launch.CLIVersion
	}
	return m.versionNow(executor)
}

// versionNow is the version of the CLI the executor runs now, the host's probe of its start when nothing newer is known.
func (m *WorkSessions) versionNow(executor string) string {
	if m.cfg.VersionNow != nil {
		if version := m.cfg.VersionNow(executor); version != "" {
			return version
		}
	}
	return m.cfg.Versions[executor]
}

// journalPath is the journal file of a session, "" while it has none.
func (m *WorkSessions) journalPath(key string) string {
	k := m.key(key)
	native := m.nativeID(key)
	if k == nil || native == "" || m.cfg.Journals == nil {
		return ""
	}
	path, err := m.cfg.Journals.Find(k.Executor, m.keyJournalRoot(k), native)
	if err != nil {
		return ""
	}
	return path
}

// queueInput accepts one chat message for a main session: it is kept here
// (and survives a restart) until it is answered or cannot be delivered;
// a repeated command reports its current status again.
func (m *WorkSessions) queueInput(ctx context.Context, commandID string, args ws1.InputArgs, report func(ports.HostCommandUpdate)) {
	m.inputMu.Lock()
	defer m.inputMu.Unlock()
	if !orch.ValidWorkKey(args.Key) || args.CommandID == "" || strings.TrimSpace(args.Text) == "" ||
		utf8.RuneCountInString(args.Text) > ws1.MaxInputTextRunes || strings.ContainsRune(commandID, '/') || commandID == "" {
		report(ports.HostCommandUpdate{State: ports.CommandFailed, Reason: "invalid_args"})
		return
	}
	invalidated, err := m.inputInvalidated(args)
	if err != nil {
		report(ports.HostCommandUpdate{State: ports.CommandFailed, Reason: "input_outcome_unknown"})
		return
	}
	if invalidated {
		raw, _ := json.Marshal(ws1.InputResult{Status: ws1.InputUndelivered})
		report(ports.HostCommandUpdate{State: ports.CommandFailed, Reason: "message_basis_changed", Result: raw})
		return
	}
	m.mu.Lock()
	in := m.inputs[commandID]
	created := in == nil
	if created {
		in = &hostInput{CommandID: commandID, Args: args, Status: ws1.InputQueued, Created: time.Now(), canInterrupt: true}
		// Admitted while the command that queued it holds the gate, so the continuation is never refused (IMPL-059 B15c).
		in.ticket, _ = m.cfg.Gate.Continue("input")
		m.inputs[commandID] = in
	}
	in.report = report
	m.mu.Unlock()
	if created {
		m.saveInput(in)
		m.reportInput(ctx, in)
	}
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

func (m *WorkSessions) saveInput(in *hostInput) bool {
	m.mu.Lock()
	c := *in
	m.mu.Unlock()
	if err := writeState(filepath.Join(m.inputsDir(), c.CommandID+".json"), &c); err != nil {
		m.log.Warn("work session input not saved", slog.Any("error", err))
		return false
	}
	return true
}

// reportInput stores the message's status in Orchestrator: progress while
// it waits or runs, the final answer, or why it was not delivered. A stored
// terminal status ends the message here.
func (m *WorkSessions) reportInput(ctx context.Context, in *hostInput) {
	m.mu.Lock()
	status, reason := in.Status, in.Reason
	result := ws1.InputResult{Status: status, Text: in.Reply, Usage: in.Usage, NativeTurnID: in.TurnID, ToolTraces: providerwire.ToolTraces(in.ToolTraces)}
	result.NativeID = in.NativeID
	if in.Runtime != nil {
		r := *in.Runtime
		result.ReportedRuntime = providerwire.NativeRuntime(&r)
	}
	if in.Args.ToolScope != nil {
		result.ScopeDigest = in.Args.ToolScope.Digest
	}
	reported, report := in.Reported, in.report
	m.mu.Unlock()
	if terminalInput(status) {
		m.releaseWorkReads(in.CommandID)
	}
	if reported == status {
		return
	}
	if k := m.key(in.Args.Key); k != nil {
		result.Note = k.Note
	}
	if result.NativeID == "" && status != ws1.InputAnswered {
		result.NativeID = m.nativeID(in.Args.Key)
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return
	}
	u := ports.HostCommandUpdate{State: ports.CommandRunning, Result: raw}
	switch status {
	case ws1.InputAnswered:
		u.State = ports.CommandCompleted
	case ws1.InputUndelivered:
		u.State, u.Reason = ports.CommandFailed, reason
	}
	stored := true
	switch {
	case m.cfg.Reports != nil:
		err := m.cfg.Reports.UpdateCommand(ctx, in.CommandID, u)
		stored = err == nil || errors.Is(err, orch.ErrNotFound) || errors.Is(err, orch.ErrStaleFence)
		if !stored {
			m.log.WarnContext(ctx, "work session input report retry", slog.String("command", in.CommandID), slog.Any("error", err))
		}
	case report != nil:
		report(u)
	default:
		stored = false
	}
	if !stored {
		return
	}
	m.mu.Lock()
	in.Reported = status
	done := terminalInput(status)
	if done {
		delete(m.inputs, in.CommandID)
	}
	m.mu.Unlock()
	if done {
		m.releaseWorkReads(in.CommandID)
		_ = os.Remove(filepath.Join(m.inputsDir(), in.CommandID+".json"))
		return
	}
	m.saveInput(in)
}

// inputLoop advances the queued chat messages until ctx ends.
func (m *WorkSessions) inputLoop(ctx context.Context) {
	t := time.NewTicker(500 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		m.processInputs(ctx)
		// A pane a refusal of its login ended stops when it is safe, also while no message waits (IMPL-087 sessions v1, Sol r4 R6).
		m.stopRefusedPanes(ctx)
	}
}

// processInputs advances every open message once, oldest first.
func (m *WorkSessions) processInputs(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	m.inputMu.Lock()
	defer m.inputMu.Unlock()
	m.mu.Lock()
	open := make([]*hostInput, 0, len(m.inputs))
	for _, in := range m.inputs {
		open = append(open, in)
	}
	m.mu.Unlock()
	if len(open) == 0 {
		return
	}
	slices.SortFunc(open, func(a, b *hostInput) int { return a.Created.Compare(b.Created) })
	live, err := m.listLive(ctx)
	if err != nil {
		return
	}
	byKey := make(map[string]orch.LiveWorkSession, len(live))
	for _, l := range live {
		byKey[l.Key] = l
	}
	pending, pendingErr := m.cfg.Runtime.Pending(ctx)
	for _, in := range open {
		if ctx.Err() != nil {
			return
		}
		if !terminalInput(in.Status) {
			l, present := byKey[in.Args.Key]
			before := in.Status
			if pendingErr != nil {
				m.consumeSuccessionStop(in)
			}
			m.advance(ctx, in, l, present, pending, open)
			if in.Status != before {
				m.saveInput(in)
			}
		}
		settleInput(in)
		m.settleLoginTurn(in)
		m.reportInput(ctx, in)
	}
}

// settleInput releases the admission of a message that has its result (IMPL-059 B15c). It runs under inputMu, which
// orders it with every change of the message.
func settleInput(in *hostInput) {
	if terminalInput(in.Status) && in.ticket != nil {
		in.ticket.Leave()
		in.ticket = nil
	}
}

// undeliver ends a message that cannot reach the agent or its answer.
func (m *WorkSessions) undeliver(in *hostInput, reason string) {
	m.mu.Lock()
	in.Status, in.Reason = ws1.InputUndelivered, reason
	m.mu.Unlock()
}

// advance moves one message: wait for its session and a quiet moment, type
// it, then follow its turn in the journal to the agent's final answer.
func (m *WorkSessions) advance(ctx context.Context, in *hostInput, l orch.LiveWorkSession, present bool, pending map[string]time.Time, open []*hostInput) {
	key := in.Args.Key
	if refused := m.refusal(key); refused != "" && in.Status == ws1.InputQueued {
		// The login of the key's pane was refused, or no login could start it: the message ends with that cause, never typed and never
		// moved to another pane (IMPL-087 sessions v1).
		m.undeliver(in, refused)
		return
	}
	switch {
	case !present && in.Status == ws1.InputQueued && time.Since(in.Created) < inputStartGrace:
		return // its session may still be starting
	case !present:
		m.undeliver(in, orch.WorkReasonSessionLost)
		return
	case !l.Alive:
		m.undeliver(in, "session_ended")
		return
	}
	k := m.key(key)
	if m.cfg.Journals == nil || !m.cfg.Journals.Supported(in.Args.Executor, m.journalVersion(key, in.Args.Executor)) {
		// A journal that was not verified is never guessed (09 §18).
		m.undeliver(in, "journal_unsupported")
		return
	}
	if l.Phase == orch.WorkPhaseShell {
		if in.Args.ActorRole != "system_signal" && k != nil && k.Resume && !k.Typed && time.Since(time.UnixMilli(k.Started)) < resumeGrace && m.restartFresh(ctx, key) {
			return
		}
		// The agent exited: its shell never receives a chat message.
		m.undeliver(in, "session_shell")
		return
	}
	if in.Status == ws1.InputQueued {
		if m.inputContextDirty(in.Args) {
			m.undeliver(in, "session_context_changed")
			return
		}
		if k == nil || !k.Journal {
			// Its answer could not be read: never typed, an ordinary chat turn instead.
			m.undeliver(in, "journal_unavailable")
			return
		}
		if reason := m.inputConsent(in.Args, k); reason != "" {
			m.undeliver(in, reason)
			return
		}
		if !m.workToolsReady(in) {
			m.restoreComputerInput(ctx, in, k, pending, open)
			return
		}
		m.typeInput(ctx, in, pending, open)
		return
	}
	m.follow(ctx, in)
}

// typeInput types a queued message once the session is quiet.
func (m *WorkSessions) typeInput(ctx context.Context, in *hostInput, pending map[string]time.Time, open []*hostInput) {
	key := in.Args.Key
	state := m.key(key)
	if _, waiting := pending[key]; waiting {
		return // the start task goes first
	}
	for _, other := range open {
		if other != in && other.Args.Key == key && (other.Status == ws1.InputTyped || other.Status == ws1.InputAnswering ||
			other.Status == ws1.InputQueued && other.Created.Before(in.Created)) {
			if other.Status != ws1.InputQueued {
				m.consumeSuccessionStop(in)
			}
			return // one message at a time, in order
		}
	}
	m.mu.Lock()
	keyed := m.keyed[key]
	m.mu.Unlock()
	if time.Since(keyed) < m.cfg.TypingIdle {
		return // the person is typing in the terminal
	}
	readiness, err := m.cfg.Runtime.Readiness(ctx, key)
	if err != nil || readiness != ports.InputReady {
		return
	}
	path := m.journalPath(key)
	if busy := m.turnRunning(key, path, readiness); busy {
		m.consumeSuccessionStop(in)
		return
	}
	if m.opening(key, path) {
		if k := m.key(key); k != nil && time.Since(time.UnixMilli(k.Started)) > openingGrace {
			m.undeliver(in, ReasonSessionNotReady)
		}
		return
	}
	if m.consumeSuccessionStop(in) && in.Args.ActorRole != "system_signal" && path != "" && m.stopIdleForSuccession(ctx, in, state) {
		return
	}
	var offset int64
	if path != "" {
		if info, err := os.Stat(path); err == nil {
			offset = info.Size()
		}
	}
	// The message counts on the login of its pane from now until it ends (D-192 item 13, «works on …»).
	m.beginLoginTurn(in, state)
	err = m.cfg.Runtime.Type(ctx, key, []byte(typeable(in.Args.Text)))
	switch {
	case errors.Is(err, ports.ErrInputClosed):
		m.undeliver(in, "session_shell")
		return
	case err != nil:
		// Whether it reached the terminal is unknown: it is never typed twice.
		m.log.WarnContext(ctx, "work session input not typed", slog.Any("error", err))
		// A paste that ended its session took the stop path: an unproven stop holds the principal.
		m.holdUnproven(ctx, key, err)
		m.undeliver(in, "type_failed")
		return
	}
	m.mu.Lock()
	in.Status, in.Typed, in.Path, in.Offset, in.changed = ws1.InputTyped, time.Now(), path, offset, time.Now()
	k := m.keys[key]
	if k != nil {
		k.Typed, k.Resume = true, false
	}
	m.mu.Unlock()
	if k != nil {
		m.saveKey(k)
	}
}

// consumeSuccessionStop takes the request to stop the session for the successor of its model. It is taken when the session is idle, and
// when a turn is running: the input then belongs to that conversation and is delivered on the running model. A terminal that is only
// not ready yet, or that a person types in, keeps the request for a later loop (D-218 item 2).
func (m *WorkSessions) consumeSuccessionStop(in *hostInput) bool {
	m.mu.Lock()
	stop := in.Args.StopForSuccession
	in.Args.StopForSuccession = false
	m.mu.Unlock()
	if stop {
		m.saveInput(in)
	}
	return stop
}

// stopIdleForSuccession runs with inputMu held, which orders it with manual
// terminal writes and every typed input. The command result records the stop.
func (m *WorkSessions) stopIdleForSuccession(ctx context.Context, in *hostInput, state *keyState) bool {
	m.launchMu.Lock()
	key := m.key(in.Args.Key)
	if key == nil || key != state {
		m.launchMu.Unlock()
		return false
	}
	err := m.stopLocked(ctx, in.Args.Key, in.Args.Workspace)
	m.launchMu.Unlock()
	if err != nil {
		m.undeliver(in, "input_outcome_unknown")
		return true
	}
	m.undeliver(in, ws1.FallbackModelChanged)
	return true
}

// ReasonSessionNotReady is why a chat message was given up before it was typed: the first prompt of its new session
// never finished in the journal.
const ReasonSessionNotReady = "session_not_ready"

// opening reports whether the first prompt of a new session has not finished yet ([keyState.Opening]); a message is
// typed only after it. turnRunning ran first, so a journal it follows with a turn and no open turn has finished it.
func (m *WorkSessions) opening(key, path string) bool {
	k := m.key(key)
	if k == nil {
		return false
	}
	m.mu.Lock()
	open, idle := k.Opening, m.idle[key]
	m.mu.Unlock()
	if !open {
		return false
	}
	if path == "" || idle == nil || idle.path != path || len(idle.tracker.Turns()) == 0 {
		return true
	}
	m.mu.Lock()
	k.Opening = false
	m.mu.Unlock()
	m.saveKey(k)
	return false
}

// turnRunning reports whether the session's journal shows an open turn. A
// Claude turn left open at an idle prompt (Esc before its first answer)
// ends after [claudeStale].
func (m *WorkSessions) turnRunning(key, path string, readiness ports.InputReadiness) bool {
	if path == "" {
		return false
	}
	m.mu.Lock()
	idle := m.idle[key]
	m.mu.Unlock()
	if idle == nil || idle.path != path {
		var offset int64
		if info, err := os.Stat(path); err == nil && info.Size() > idleTail {
			offset = info.Size() - idleTail
		}
		k := m.key(key)
		if k == nil {
			return false
		}
		tracker, err := m.cfg.Journals.Track(k.Executor, path, offset)
		if err != nil {
			return true
		}
		idle = &idleJournal{path: path, tracker: tracker, changed: time.Now()}
		m.mu.Lock()
		m.idle[key] = idle
		m.mu.Unlock()
	}
	for {
		changed, err := idle.tracker.Read()
		if err != nil {
			return true
		}
		if !changed {
			break
		}
		idle.changed = time.Now()
	}
	if !idle.tracker.Open() {
		return false
	}
	k := m.key(key)
	if k != nil && k.Executor == executorClaude && readiness == ports.InputReady && time.Since(idle.changed) > claudeStale {
		idle.tracker.AbortOpen()
		return false
	}
	return true
}

// sameMessage compares a journal's user text with the message typed.
func sameMessage(recorded, typed string) bool {
	norm := func(s string) string { return strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n")) }
	return norm(recorded) == norm(typeable(typed))
}

// follow reads the turn of a typed message to its end.
func (m *WorkSessions) follow(ctx context.Context, in *hostInput) {
	key := in.Args.Key
	if in.Path == "" {
		// A new session names its journal only with its first turn.
		path := m.journalPath(key)
		if path == "" {
			if m.profileUnproven(in) {
				return
			}
			if time.Since(in.Typed) > inputAcceptGrace {
				m.undeliver(in, "not_accepted")
			}
			return
		}
		m.mu.Lock()
		in.Path, in.Offset = path, 0
		m.mu.Unlock()
	}
	if in.tracker == nil {
		k := m.key(key)
		executor := in.Args.Executor
		if k != nil {
			executor = k.Executor
		}
		tracker, err := m.cfg.Journals.Track(executor, in.Path, in.Offset)
		if err != nil {
			m.undeliver(in, "journal_unsupported")
			return
		}
		in.tracker, in.changed = tracker, time.Now()
	}
	for {
		changed, err := in.tracker.Read()
		if err != nil {
			m.log.WarnContext(ctx, "work session journal not read", slog.Any("error", err))
			return
		}
		if !changed {
			break
		}
		in.changed = time.Now()
	}
	if version := in.tracker.Version(); version != "" && !m.cfg.Journals.Supported(in.Args.Executor, version) {
		// A newer CLI took over the journal after the message was typed.
		m.undeliver(in, "journal_unsupported")
		return
	}
	var turn *ports.SessionTurn
	turns := in.tracker.Turns()
	for i := range turns {
		if (in.TurnID == "" || turns[i].ID == in.TurnID) && sameMessage(turns[i].User, in.Args.Text) {
			turn = &turns[i]
			break
		}
	}
	if turn == nil {
		if time.Since(in.Typed) > inputAcceptGrace {
			m.undeliver(in, "not_accepted")
		}
		return
	}
	nativeID := m.nativeID(key)
	if in.NativeID != "" && nativeID != in.NativeID {
		m.undeliver(in, "input_outcome_unknown")
		return
	}
	m.mu.Lock()
	in.Status, in.TurnID = ws1.InputAnswering, turn.ID
	if in.NativeID == "" {
		in.NativeID = nativeID
	}
	proven := false
	if k := m.keys[key]; k != nil && k.LoginID != "" && !k.BindingProven && k.NativeOwned && k.NativeID == nativeID && k.NativeID != "" {
		// A turn of the message typed into this pane is in this journal, in the login's folder: the native session is the pane's (Sol r4
		// B4, M1). A Codex rollout found by its folder and time alone proves nothing before it.
		k.BindingProven, proven = true, true
	}
	m.mu.Unlock()
	if proven {
		m.persistKey(key)
	}
	if !turn.Done && in.Args.Executor == executorClaude && time.Since(in.changed) > claudeStale {
		if readiness, err := m.cfg.Runtime.Readiness(ctx, key); err == nil && readiness == ports.InputReady {
			in.tracker.AbortOpen()
			turn.Done, turn.Aborted = true, true
		}
	}
	switch {
	case !turn.Done:
	case turn.Failure != "" && !m.ownsNative(key):
		// A refusal in a rollout that may be another pane's proves nothing about this pane's login: the login is not marked and the pane
		// does not stop. The message ends as such a turn ended before IMPL-087, without an answer (code review R3, round 4).
		m.undeliver(in, "no_answer")
	case turn.Failure != "":
		// The provider refused the login of the pane: the message ends with the cause and the action, the login is marked, and the pane
		// stops; the next message opens a new session on the next ready login (IMPL-087 sessions v1).
		m.refusedInput(in, string(turn.Failure))
	case turn.Aborted:
		reason := "interrupted"
		if in.Invalidated {
			reason = "message_basis_changed"
		}
		m.undeliver(in, reason)
	case strings.TrimSpace(turn.Reply) == "":
		m.undeliver(in, "no_answer")
	case len(turn.Reply) > ws1.MaxReplyBytes:
		m.undeliver(in, "reply_too_long")
	default:
		m.mu.Lock()
		in.Status, in.Reply = ws1.InputAnswered, turn.Reply
		in.Runtime = nil
		if turn.Runtime != nil && turn.Runtime.Valid(in.Args.Executor) {
			r := *turn.Runtime
			in.Runtime = &r
		}
		if turn.Usage != nil {
			in.Usage = &ws1.InputUsage{InputTokens: turn.Usage.InputTokens, CachedInputTokens: turn.Usage.CachedInputTokens, OutputTokens: turn.Usage.OutputTokens}
		}
		m.mu.Unlock()
	}
}

// restartFresh starts a resumed session anew when its CLI exited before
// resuming (owner decision, 5 Oct 2026: a failed resume becomes a new
// session, marked session_restarted). The same key, session tree and login folder
// are kept. False when this run did not start the session.
func (m *WorkSessions) restartFresh(ctx context.Context, key string) bool {
	// Under launchMu from reading the remembered start to its restart: an explicit
	// stop either ran before (it removed the start, so nothing restarts) or waits
	// for this restart and then stops it. The start read here is therefore still
	// open.
	m.launchMu.Lock()
	defer m.launchMu.Unlock()
	// The key is busy from the stop to the new start: a reconciliation in between would see the
	// absence of the session being restarted (L1).
	defer m.beginKey(key)()
	m.mu.Lock()
	start, ok := m.starts[key]
	m.mu.Unlock()
	if !ok || start.args.SignalOnly {
		return false
	}
	p, ok := m.principal(start.principal)
	if !ok {
		return false
	}
	if err := m.cfg.Runtime.Stop(ctx, key); err != nil {
		m.log.WarnContext(ctx, "failed resume not stopped", slog.Any("error", err))
		// The CLI of the failed resume may still run in the principal's folder (J2).
		m.holdUnproven(ctx, key, err)
		return false
	}
	// The session it replaces has stopped: its external routes go before the new session installs its own (IMPL-059 B8d3).
	m.closeWorkExternal(key)
	args := freshArgs(start.args)
	if m.loginsOn(args) {
		// A new pane chooses its login again; the trial of the pane it replaces is released first (IMPL-087 sessions v1, Sol r4 M3). No
		// sweep of lost trials runs from the choice to the record (code review R4, round 4).
		m.trials.RLock()
		defer m.trials.RUnlock()
		old := m.key(key)
		m.releaseKeyTrial(old)
		from := ""
		if old != nil {
			from = old.LoginID
		}
		acct, reason := m.chooseSessionLogin(ctx, args.Executor, sessionOwner(args), from)
		if reason == "" {
			reason = m.launchOnLocked(ctx, start.principal, p, args, ws1.NoteRestarted, acct)
		}
		if reason != "" {
			m.log.WarnContext(ctx, "work session not started anew after a failed resume", slog.String("reason", reason))
			m.noteStartRefusal(key, reason)
			return false
		}
		return true
	}
	if reason := m.launchLocked(ctx, start.principal, p, args, ws1.NoteRestarted, nil); reason != "" {
		m.log.WarnContext(ctx, "work session not started anew after a failed resume", slog.String("reason", reason))
		return false
	}
	return true
}

// typeable drops control characters other than newline and tab from a chat
// message: an ESC sequence such as a bracketed-paste end would otherwise reach
// the CLI as keys and could interrupt or close it.
func typeable(text string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || (r >= 0x20 && r != 0x7f && (r < 0x80 || r > 0x9f)) {
			return r
		}
		return -1
	}, text)
}
