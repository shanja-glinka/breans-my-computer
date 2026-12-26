package hostworker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/contextstate"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/models"
	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
)

// The session of a task on this computer (IMPL-072 A1, D-148; architecture review of 16 November 2026). The turns of one participant on one task
// run in one session root that is kept: its work folder, its home and the native sessions the CLI wrote. The host goes on in the native session
// only when the passport of the root, written by this host at the end of the turn that last wrote it, names the same task session, the same
// fingerprint of what Core fixed for the turn, the same login, CLI and binary, the same work folder, and exactly the accepted turn the work core
// names, and the journal of that native session is there; anything else starts the turn from the whole Work data, as every turn did before, and
// the result says which. Nothing of the native session leaves the computer, and only one turn holds a root at a time.
const (
	// taskRootPrefix starts the name of the root of a task session in the sessions directory.
	taskRootPrefix = "task-"
	// taskPassportName and taskLockName are the passport and the lock of a task session root.
	taskPassportName = ".breans-task-passport.json" //nolint:gosec // a file name, not a credential
	taskLockName     = ".breans-task-lock"
	// taskActiveName names the attempt that runs in the root now: written before the turn is dispatched and removed only when its stop is proven,
	// so a root whose turn outlived a crash of the host is never swept while the proof of its stop is pending.
	taskActiveName = ".breans-task-active"
	// maxTaskPassportBytes bounds a passport read back.
	maxTaskPassportBytes = 8 << 10
)

// taskPassport is what the host knows of the native session of a task root after the last turn that wrote it: written only after a turn whose
// result was sent, emptied (no native id) after any other end of a turn in the root.
type taskPassport struct {
	Key           string `json:"key"`
	Fingerprint   string `json:"fingerprint"`
	LastExecution string `json:"lastExecution"`
	NativeID      string `json:"nativeId,omitempty"`
	Executor      string `json:"executor"`
	// Model and Effort are the effective CLI turn's runtime, which funding may select after Core froze the task fingerprint.
	Model           string `json:"model"`
	Effort          string `json:"effort"`
	CLIVersion      string `json:"cliVersion"`
	BinaryDigest    string `json:"binaryDigest"`
	PrincipalID     string `json:"principalId"`
	CredentialOwner string `json:"credentialOwner"`
	ConnectionID    string `json:"connectionId"`
	Workdir         string `json:"workdir"`
	// Access is the digest of the generations of the authority the turn ran under: the credential version and generation, the generations of the
	// connection, the grant and the policy, the capability revision and the visibility epoch. Any change of them is another access (T28).
	Access string `json:"access"`
	// JournalSize and JournalSHA256 are the size and the digest of the journal of the native session when the turn that wrote it last ended; a
	// journal that is not that very file any more (cut, changed, replaced) is not gone on from.
	JournalSize   int64  `json:"journalSize,omitempty"`
	JournalSHA256 string `json:"journalSha256,omitempty"`
	// LoginID and LoginGeneration name the provider login the turn that wrote the passport ran on (IMPL-084 D-192 §4). A passport
	// without them was written before the logins existed or on a computer without a login registry.
	LoginID         string `json:"loginId,omitempty"`
	LoginGeneration int64  `json:"loginGeneration,omitempty"`
}

// taskTurn is the session of a task one attempt holds: its root, its lock and the passport the turn is judged and sealed by.
type taskTurn struct {
	session    workbridgev1.TaskSessionRun
	root       string
	lock       *os.File
	execution  string
	resumed    bool
	reason     string
	journalDir string
}

// taskSessionOf returns the session of a task the envelope carries, or nil: only a core_work run of a native Work attempt on this very computer
// has one, and only a valid one is read.
func (w *Worker) taskSessionOf(env ports.Envelope) *workbridgev1.TaskSessionRun {
	s := env.Payload.WorkSession
	a := env.Authority
	if s == nil || !s.Valid() || a == nil || a.Origin != orch.OriginCoreWork.Scope() || a.PersonalHostID == "" || a.PersonalHostID != w.cfg.HostID ||
		env.Payload.WorkAttempt == nil || env.Payload.WorkAttempt.WorkID == "" || env.Payload.WorkAttempt.ExecutionRequestID == "" {
		return nil
	}
	return s
}

// taskSessionAllowsProviderDefaultEffort is true only for the Core-signed Work
// cooperator, whose frozen service policy permits the provider's default.
func taskSessionAllowsProviderDefaultEffort(env ports.Envelope) bool {
	return env.Authority != nil && env.Authority.Origin == orch.OriginCoreWork.Scope() && env.Authority.AgentID == "system:cooperator"
}

// sameTaskRuntime compares the actual turns as well as the model in the Core
// fingerprint. Funding can select a different runtime after the fingerprint is frozen.
func sameTaskRuntime(prior, want taskPassport, env ports.Envelope) bool {
	if want.Model == "" || (want.Effort == "" && !taskSessionAllowsProviderDefaultEffort(env)) ||
		prior.Executor != want.Executor || prior.CLIVersion != want.CLIVersion || prior.BinaryDigest != want.BinaryDigest {
		return false
	}
	if prior.Model == want.Model {
		return prior.Effort == want.Effort
	}
	return clisupport.ResumeAcrossModels(want.Executor, want.CLIVersion) &&
		models.Inherits(prior.Model, want.Model) && models.EffortFor(prior.Model, prior.Effort) == want.Effort
}

// taskRootName names the root of a task session: the owner, the container and the work of the run and the key, hashed, so a key of one work
// never names the root of another.
func taskRootName(env ports.Envelope, s workbridgev1.TaskSessionRun) string {
	return keptRootName(taskRootPrefix, env.Authority.BudgetOwnerID, env.Authority.ContainerID, env.Payload.WorkAttempt.WorkID, s.Key)
}

// keptRootName names a root that outlives its attempts by the hash of the fields that own it.
func keptRootName(prefix string, fields ...string) string {
	h := sha256.New()
	for _, f := range fields {
		_, _ = h.Write([]byte(f))
		_, _ = h.Write([]byte{0})
	}
	return prefix + hex.EncodeToString(h.Sum(nil))[:40]
}

// holdTask takes the exclusive lock of the root of a task session without waiting: a second turn of the same session at the same time is refused
// (task_session_busy), never run beside the first.
func holdTask(root string) (*os.File, error) {
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, err
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer func() { _ = dir.Close() }()
	f, err := dir.OpenFile(taskLockName, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, errTaskBusy
	}
	return f, nil
}

var errTaskBusy = errors.New("task session busy")

// readPassport reads the passport of a root; a missing, unreadable or malformed one is none.
func readPassport(root string) (taskPassport, bool) {
	var p taskPassport
	if !readRootJSON(root, taskPassportName, maxTaskPassportBytes, &p) {
		return taskPassport{}, false
	}
	return p, true
}

// readRootJSON reads one record of a root into v without following a link; a missing, unreadable, malformed or too large one is false.
func readRootJSON(root, name string, limit int64, v any) bool {
	dir, err := os.OpenRoot(root)
	if err != nil {
		return false
	}
	defer func() { _ = dir.Close() }()
	f, err := dir.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	return err == nil && int64(len(raw)) <= limit && json.Unmarshal(raw, v) == nil
}

// writePassport replaces the passport of a root atomically: a temporary file synced and renamed over it.
func writePassport(root string, p taskPassport) error {
	return writeRootJSON(root, taskPassportName, p)
}

// writeRootJSON replaces one record of a root atomically, as [writePassport] says.
func writeRootJSON(root, name string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp := name + ".tmp"
	if err := writeRootFile(root, tmp, string(raw)); err != nil {
		return err
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	return dir.Rename(tmp, name)
}

// passportFor is the passport this turn would leave: everything the next turn is compared with, without the native id and the turn.
func (w *Worker) passportFor(env ports.Envelope, caps ports.Capabilities, s workbridgev1.TaskSessionRun, turn ports.Turn) taskPassport {
	p := taskPassport{Key: s.Key, Fingerprint: s.Fingerprint, Executor: env.Executor, Model: turn.Model, Effort: turn.Effort, CLIVersion: caps.CLIVersion, BinaryDigest: caps.BinaryDigest, PrincipalID: env.PrincipalID, Workdir: turn.Workdir}
	h := sha256.New()
	field := func(s string) { _, _ = h.Write([]byte(s)); _, _ = h.Write([]byte{0}) }
	field(env.CredentialVersion)
	if r := env.SelectedRoute; r != nil {
		p.CredentialOwner, p.ConnectionID = r.CredentialOwnerID, r.ConnectionID
		field(fmt.Sprint(r.CredentialGeneration, r.ConnectionGeneration, r.GrantID, r.GrantGeneration, r.PolicyID, r.PolicyRevision, r.CapabilityRevision))
	}
	if a := env.Authority; a != nil {
		field(fmt.Sprint(a.VisibilityEpoch))
	}
	p.Access = hex.EncodeToString(h.Sum(nil))
	return p
}

// journalDigest returns the size and the sha256 of the journal file at path, or false when it cannot be read as a regular file.
func journalDigest(path string) (size int64, sum string, ok bool) {
	f, err := os.Open(path) //nolint:gosec // the path the journal reader found in the session root of this host
	if err != nil {
		return 0, "", false
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return 0, "", false
	}
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return 0, "", false
	}
	return n, hex.EncodeToString(h.Sum(nil)), true
}

// taskJournalDir is where the native sessions of the turn are written: the kept CLI home the adapter names, else the journal of the session root
// a bound login mounts; "" when neither is known.
func (w *Worker) taskJournalDir(exec ports.CLIExecutor, env ports.Envelope, turn ports.Turn) string {
	if w.cfg.TaskJournals == nil {
		return ""
	}
	sub := w.cfg.TaskJournals.Dir(env.Executor)
	if sub == "" {
		return ""
	}
	if src, ok := exec.(ports.TaskCLIHomeSource); ok {
		if home := src.TaskCLIHome(turn); home != "" {
			return filepath.Join(home, sub)
		}
	}
	if turn.Journal != "" {
		return filepath.Join(turn.Journal, sub)
	}
	return ""
}

// stopProven reports whether the stop of the turn of the attempt a root names as running is proven: the journal lists the attempts whose stop is still
// pending and does not list it, this process keeps no unproven turn of it (or the stop proof of the marker of its root released it), and the root carries no unproven marker of its own. A journal that cannot
// list the pending proofs proves nothing.
func (w *Worker) stopProven(ctx context.Context, root, attempt string) bool {
	pending, listed := w.pendingProofs(ctx)
	if !listed {
		return false
	}
	if _, held := pending[attempt]; held || !w.releaseProven(attempt, root) {
		return false
	}
	return w.holdProven(root)
}

// beginTask decides how the turn of a task session begins and holds its root (A1 steps 3, 5, 6). It returns nil for a turn without a session, and
// a code of no_send when the root is held by another turn (task_session_busy) or names an earlier turn whose stop is not proven
// (task_session_unproven; both are offered again). The turn goes on in the native session only when every condition of the passport holds;
// otherwise it is the start it already is, with the whole input, and the reason is kept for the log and the result. A resume-only turn
// (D-149: a deleted agent goes on only in the sessions it already has) that cannot go on is refused with agent_deleted before the CLI is
// called, never started from the whole input, and so is one whose session this computer may not read at all.
func (w *Worker) beginTask(ctx context.Context, env ports.Envelope, exec ports.CLIExecutor, caps ports.Capabilities, turn *ports.Turn) (task *taskTurn, code string) {
	return w.beginTaskOn(ctx, env, exec, caps, turn, nil)
}

// takeRoot holds the kept root for the attempt and names it there as the running one, or returns the code of the refusal.
func (w *Worker) takeRoot(ctx context.Context, root, attemptID string) (t *taskTurn, code string) {
	lock, err := holdTask(root)
	if err != nil {
		if errors.Is(err, errTaskBusy) {
			return nil, "task_session_busy"
		}
		return nil, "task_session_unavailable"
	}
	t = &taskTurn{root: root, lock: lock}
	if prior := readActive(root); prior != "" && !w.stopProven(ctx, root, prior) {
		// A turn ran in this root and the stop of its CLI is not proven (finish(false), a crash of the host): it may still write there,
		// so no other turn goes on in it or starts in it, and the root is not touched. The refusal proves this attempt was never sent, and the
		// attempt is offered again later, once the proof of that stop comes or the attempt is given up (owner's finding of 16 November).
		t.release()
		return nil, "task_session_unproven"
	}
	if err := writeRootFile(root, taskActiveName, attemptID); err != nil {
		t.release()
		return nil, "task_session_unavailable"
	}
	return t, ""
}

// beginTaskOn is beginTask for a turn that runs on the provider login of login. A computer with a login registry goes on in the native
// session only on the login the passport names, at the generation it names: a passport without a login is login_unknown, another login
// or generation is login_changed (IMPL-084 D-192 §4, r6 item 4). A nil login is a computer without a registry, and the passport is
// judged as before.
func (w *Worker) beginTaskOn(ctx context.Context, env ports.Envelope, exec ports.CLIExecutor, caps ports.Capabilities, turn *ports.Turn, login *loginChoice) (task *taskTurn, code string) {
	s := w.taskSessionOf(env)
	if s == nil {
		if raw := env.Payload.WorkSession; raw != nil && raw.ResumeOnly {
			return nil, workbridgev1.ReasonAgentDeleted
		}
		return nil, ""
	}
	root := w.sessionRoot(env)
	t, code := w.takeRoot(ctx, root, env.AttemptID)
	if code != "" {
		return nil, code
	}
	t.session, t.execution, t.reason = *s, env.Payload.WorkAttempt.ExecutionRequestID, "new_session"
	turn.TaskSession = true
	t.journalDir = w.taskJournalDir(exec, env, *turn)
	if s.ResumeAfter == "" {
		if s.ResumeOnly {
			t.finish(true)
			turn.TaskSession = false
			return nil, workbridgev1.ReasonAgentDeleted
		}
		return t, ""
	}
	want := w.passportFor(env, caps, *s, *turn)
	prior, ok := readPassport(root)
	loginReason := ""
	if on, known := login.on(); known {
		loginReason = passportLoginReason(prior.LoginID, prior.LoginGeneration, on)
	}
	switch {
	case turn.NoSessionPersistence() && !s.ResumeOnly:
		// A turn that can see an image keeps no CLI session, and goes on in none: it starts afresh from its whole input (D-156 point 6), and
		// its passport names no native session (sealTask). A resume-only turn (D-149) may not start afresh: it is judged below like any other,
		// and goes on as a text turn if its native session is verified.
		t.reason = "image_turn"
	case !ok:
		t.reason = "no_passport"
	case prior.NativeID == "" || prior.LastExecution != s.ResumeAfter:
		t.reason = "not_the_accepted_turn"
	case prior.Key != want.Key || prior.Fingerprint != want.Fingerprint:
		t.reason = "turn_changed"
	case !sameTaskRuntime(prior, want, env):
		t.reason = "runtime_changed"
	case prior.PrincipalID != want.PrincipalID || prior.CredentialOwner != want.CredentialOwner || prior.ConnectionID != want.ConnectionID:
		t.reason = "login_changed"
	case loginReason != "":
		t.reason = loginReason
	case prior.Access != want.Access:
		t.reason = "access_changed"
	case prior.Workdir != want.Workdir:
		t.reason = "workdir_changed"
	case t.journalDir == "":
		t.reason = "journal_unknown"
	default:
		path, err := w.cfg.TaskJournals.Find(env.Executor, t.journalDir, prior.NativeID)
		if err != nil {
			t.reason = "journal_missing"
			break
		}
		if size, sum, ok := journalDigest(path); !ok || size != prior.JournalSize || sum != prior.JournalSHA256 {
			t.reason = "journal_changed"
			break
		}
		// The host's own notes after the input (the receipts of the Work skills, the state of the files) stay with the resume prompt.
		suffix := strings.TrimPrefix(turn.UserPrompt, env.Payload.UserPrompt)
		// The system prompt stays the turn's own: for a task session Core sends the layers above the data, the same for a start and a resume, and the
		// data in the user message, so the history keeps the data of the first turn and the delta adds what changed (owner's finding P1 of 16 November).
		turn.Mode, turn.NativeHandle, turn.UserPrompt = ports.TurnResume, prior.NativeID, s.ResumePrompt+suffix
		t.resumed, t.reason = true, "resumed"
		if turn.WorkToolImages {
			// Only a resume-only turn gets here as an image turn: it goes on in its verified session, so it takes no image (no allowance, the
			// images of its tools dropped) and the session takes none (D-149, D-156 point 6).
			turn.WorkToolImages = false
		}
	}
	if s.ResumeOnly && !t.resumed {
		// Nothing was sent: the mark of the running attempt goes, and the passport stays as it was for a later turn that can go on.
		w.log.InfoContext(ctx, "task session turn refused: resume only", slog.String("attempt", env.AttemptID), slog.String("reason", t.reason))
		t.finish(true)
		turn.TaskSession = false
		return nil, workbridgev1.ReasonAgentDeleted
	}
	w.log.InfoContext(ctx, "task session turn", slog.String("attempt", env.AttemptID), slog.Bool("resumed", t.resumed), slog.String("reason", t.reason))
	return t, ""
}

// outcome is the continuation the result of the turn reports.
func (t *taskTurn) outcome() contextstate.Continuation {
	if t.resumed {
		return contextstate.Continuation{Outcome: contextstate.ContinuationResumed, Reason: t.reason}
	}
	return contextstate.Continuation{Outcome: contextstate.ContinuationReconstructed, Reason: t.reason}
}

// seal writes the passport after the turn: with the native id of a turn whose result is sent, so the accepted turn may be gone on from; empty after
// any other end, so a turn that failed, was cancelled or left an unknown outcome is never gone on from (A4 step 5). A passport that cannot be
// written leaves the old one only when it was already empty; otherwise the root keeps no native id the next turn could trust.
func (w *Worker) sealTask(ctx context.Context, t *taskTurn, env ports.Envelope, caps ports.Capabilities, turn ports.Turn, nativeID string) {
	w.sealTaskOn(ctx, t, env, caps, turn, nativeID, nil)
}

// sealTaskOn is sealTask for a turn that ran on the provider login of login: the passport names that login and its generation, so the
// next turn goes on in the native session only on the same login. A nil login writes no login.
func (w *Worker) sealTaskOn(ctx context.Context, t *taskTurn, env ports.Envelope, caps ports.Capabilities, turn ports.Turn, nativeID string, login *loginChoice) {
	if t == nil {
		return
	}
	p := w.passportFor(env, caps, t.session, turn)
	p.LastExecution = t.execution
	if on, known := login.on(); known {
		p.LoginID, p.LoginGeneration = on.ID, on.Generation
	}
	if turn.NoSessionPersistence() {
		// The CLI of an image turn kept no session (D-156 point 6): whatever id it reported, there is nothing to go on in.
		nativeID = ""
	}
	if nativeID != "" && t.journalDir != "" && w.cfg.TaskJournals != nil {
		// The native session is named only together with the very journal it ends with.
		if path, err := w.cfg.TaskJournals.Find(env.Executor, t.journalDir, nativeID); err == nil {
			if size, sum, ok := journalDigest(path); ok {
				p.NativeID, p.JournalSize, p.JournalSHA256 = nativeID, size, sum
			}
		}
	}
	if err := writePassport(t.root, p); err != nil {
		w.log.WarnContext(ctx, "task session passport not written", slog.String("attempt", env.AttemptID), slog.Any("error", err))
		_ = os.Remove(filepath.Join(t.root, taskPassportName))
	}
}

// writeRootFile writes one small file of a root, synced, without following a link.
func writeRootFile(root, name, content string) error {
	dir, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	f, err := dir.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(content); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// readActive returns the attempt the root names as running, "" when it names none.
func readActive(root string) string {
	dir, err := os.OpenRoot(root)
	if err != nil {
		return ""
	}
	defer func() { _ = dir.Close() }()
	f, err := dir.OpenFile(taskActiveName, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(io.LimitReader(f, 256))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

// finish ends the turn in the root: the mark of the running attempt goes only when its stop is proven (proven false keeps it for the sweep).
func (t *taskTurn) finish(proven bool) {
	if t == nil {
		return
	}
	if proven {
		if dir, err := os.OpenRoot(t.root); err == nil {
			_ = dir.Remove(taskActiveName)
			_ = dir.Close()
		}
	}
	t.release()
}

// release lets the root go for the next turn of the session.
func (t *taskTurn) release() {
	if t != nil && t.lock != nil {
		_ = syscall.Flock(int(t.lock.Fd()), syscall.LOCK_UN)
		_ = t.lock.Close()
	}
}

// defaultTaskRetention is how long a root of a task session nobody used stays before the sweep at start removes it, when the configuration names
// no other: a proposal of IMPL-072, not a product rule (the owner has not set one). A closed task leaves its root to this sweep.
const defaultTaskRetention = 14 * 24 * time.Hour

// sweepTaskRoot removes the root of a task session at path when nobody used it for the retention (the newest of its passport and lock), no turn
// holds it, the stop of the turn that last ran in it is proven, and its attempt folders went through the launcher. It reports whether it removed it;
// a root that fails any condition stays for the next sweep.
func (w *Worker) sweepTaskRoot(ctx context.Context, path string, now time.Time, listed bool, pending map[string]struct{}) bool {
	if !listed {
		// The journal cannot list the turns whose stop is not proven: nothing that may still be used goes.
		return false
	}
	if active := readActive(path); active != "" {
		// A turn ran here and its stop was not recorded as proven: the root stays while the journal holds the proof of its stop pending, or while
		// this process still keeps the attempt and no proof of its stop has come.
		if _, held := pending[active]; held || !w.releaseProven(active, path) {
			return false
		}
	}
	retention := w.cfg.TaskSessionRetention
	if retention <= 0 {
		retention = defaultTaskRetention
	}
	newest := time.Time{}
	for _, name := range []string{taskPassportName, taskLockName} {
		if info, err := os.Lstat(filepath.Join(path, name)); err == nil && info.ModTime().After(newest) {
			newest = info.ModTime()
		}
	}
	if newest.IsZero() || now.Sub(newest) < retention {
		return false
	}
	lock, err := holdTask(path)
	if err != nil {
		return false
	}
	t := &taskTurn{lock: lock}
	defer t.release()
	if !w.holdProven(path) || !w.clearAttemptFolders(ctx, path) {
		return false
	}
	if err := os.RemoveAll(path); err != nil {
		w.log.WarnContext(ctx, "task session root not removed", event(EventSessionRootsKept), slog.String("reason", "remove_failed"))
		return false
	}
	return true
}
