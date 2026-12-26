package hostworker

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/contextstate"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
)

// resultReceipt is the result body with its continuation provenance.
type resultReceipt struct {
	ports.TurnResult
	contextstate.ResultProvenance
	// ComputerJobRunReport records helper reads and any measured runtime.
	loopv1.ComputerJobRunReport
}

// sessionRoot is the per-binding directory holding the canonical workspace,
// its home and every restored native copy; one attempt without a session
// binding gets its own.
func (w *Worker) sessionRoot(env ports.Envelope) string {
	key := env.AttemptID
	if env.Tools == "product-read-v1" {
		// Product reads are selected anew for each immutable context. Never
		// expose an earlier attempt's material through a persistent workspace.
		return filepath.Join(w.cfg.StateRoot, "sessions", productReadPrefix+filepath.Base(key))
	}
	if env.Session != nil && env.Session.BindingID != "" {
		key = env.Session.BindingID
	}
	if s := w.taskSessionOf(env); s != nil {
		// The session of a task (IMPL-072 A1) keeps one root for every turn of the task.
		key = taskRootName(env, *s)
	}
	return filepath.Join(w.cfg.StateRoot, "sessions", filepath.Base(key))
}

// nativeBinding is the admitted passport of this turn. Workspace is the
// canonical session workspace, so a restored per-attempt copy does not change it.
func (w *Worker) nativeBinding(env ports.Envelope, caps ports.Capabilities, handle string) contextstate.NativeBinding {
	a, r := env.Authority, env.SelectedRoute
	b := contextstate.NativeBinding{
		Origin: a.Origin, ContainerID: a.ContainerID, RequesterID: a.RequesterID, AgentID: a.AgentID,
		BehaviorVersion: a.BehaviorVersion, BehaviorDigest: env.Payload.BehaviorDigest, ProfileDigest: contextstate.Digest(env.Payload.ProfileDigest),
		HostID: w.cfg.HostID, HostGeneration: env.HostGeneration,
		PrincipalID: env.PrincipalID, CredentialOwnerID: r.CredentialOwnerID, CredentialGeneration: r.CredentialGeneration, CredentialVersion: env.CredentialVersion,
		ConnectionID: r.ConnectionID, ConnectionGeneration: r.ConnectionGeneration,
		GrantID: r.GrantID, GrantGeneration: r.GrantGeneration, PolicyID: r.PolicyID, PolicyRevision: r.PolicyRevision,
		Provider: r.Provider, AuthKind: r.AuthKind, Executor: env.Executor, Model: env.Model, Effort: effectiveEffort(env),
		CLIVersion: caps.CLIVersion, BinaryDigest: caps.BinaryDigest, Workspace: filepath.Join(w.sessionRoot(env), "work"), CapabilityRevision: r.CapabilityRevision,
		CoveredRevisionID: a.ContextRevisionID, SourceManifestDigest: a.ContextManifestDigest, VisibilityEpoch: a.VisibilityEpoch,
		NativeHandle: handle, FileContract: contextstate.SyntheticFileContract,
	}
	if env.Session != nil {
		b.SessionID, b.SessionGeneration = env.Session.BindingID, env.Session.Generation
	}
	return b
}

// nativeCapable reports whether this host can verify and restore native files
// of the executor: a configured store, the supervisor file source and the
// explicitly announced synthetic contract. Generic resume or official CLI
// versions never qualify.
func (w *Worker) nativeCapable(executor ports.CLIExecutor, caps ports.Capabilities) bool {
	_, source := executor.(ports.NativeFileSource)
	return w.cfg.NativeStateStore != nil && source && slices.Contains(caps.Features, contextstate.SyntheticFileContract)
}

// continuation decides this turn's context provenance before any send (PC-A05).
// A start reconstructs from the complete canonical input. A resume restores the
// accepted reference into a fresh private child of the session directory,
// verifies every byte and switches the turn to that copy; incompatibility,
// missing or tampered files and an unverified runtime block the delta input.
// The returned release removes the restored copy after the turn.
func (w *Worker) continuation(ctx context.Context, env ports.Envelope, executor ports.CLIExecutor, caps ports.Capabilities, turn *ports.Turn) (decision contextstate.Continuation, release func()) {
	release = func() {}
	current := w.nativeBinding(env, caps, "")
	if env.Mode != ports.ModeResume {
		return contextstate.DecideContinuation(contextstate.ContinuationRequest{Current: current, State: contextstate.NativeStateAbsent}), release
	}
	base := env.Payload.LogicalRevision
	if !w.nativeCapable(executor, caps) {
		return contextstate.Continuation{Outcome: contextstate.ContinuationBlocked, Reason: contextstate.ReasonNoVerifiedContract}, release
	}
	ref := contextstate.NativeReference{ManifestDigest: env.Session.NativeHandle}
	unusable := contextstate.ContinuationRequest{Current: current, State: contextstate.NativeStateUnusable, BaseRevisionID: base}
	manifest, err := w.cfg.NativeStateStore.Inspect(ctx, ref)
	if err != nil {
		return contextstate.DecideContinuation(unusable), release
	}
	prior := manifest.Binding
	unusable.Prior = &prior
	decision = contextstate.DecideContinuation(contextstate.ContinuationRequest{Prior: &prior, Current: current, State: contextstate.NativeStateAccepted, BaseRevisionID: base})
	if !decision.Native() {
		return decision, release
	}
	dir := w.sessionRoot(env)
	// The session is held exclusively: copies of earlier crashed turns are stale, except the
	// copy of a turn whose stop is not proven in this process: its unit may still use it.
	sweepRestored(dir, func(name, path string) bool { return w.attemptKept(name) || !w.holdProven(path) })
	parent, err := os.OpenRoot(dir)
	if err != nil {
		return contextstate.DecideContinuation(unusable), release
	}
	defer func() { _ = parent.Close() }()
	child := restoredPrefix + filepath.Base(env.AttemptID)
	if err := w.cfg.NativeStateStore.Restore(ctx, ref, prior, parent, child); err != nil {
		return contextstate.DecideContinuation(unusable), release
	}
	restored := filepath.Join(dir, child)
	turn.Mode, turn.NativeHandle, turn.Workdir = ports.TurnResume, prior.NativeHandle, restored
	release = func() { _ = os.RemoveAll(restored) }
	return contextstate.DecideContinuation(contextstate.ContinuationRequest{Prior: &prior, Current: current, State: contextstate.NativeStateRestored, BaseRevisionID: base}), release
}

// restoredPrefix names the per-attempt restored native copy in a session
// directory; the canonical workspace and home use other names.
const restoredPrefix = "native-"

// sweepRestored removes restored copies a crashed turn left in one session
// directory, except those keep names: the copy of a turn whose stop is not
// proven may still be in use by its unit. Only direct children with the prefix
// are removed, and RemoveAll deletes a symlinked entry itself without
// following it. It returns how many copies it kept and how many it could not remove.
func sweepRestored(dir string, keep func(attemptName, path string) bool) (kept, failed int) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, 0
	}
	for _, entry := range entries {
		name, ok := strings.CutPrefix(entry.Name(), restoredPrefix)
		if !ok {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		if keep != nil && keep(name, path) {
			kept++
			continue
		}
		if os.RemoveAll(path) != nil {
			failed++
		}
	}
	return kept, failed
}

// productReadPrefix names the per-attempt root of a product-read turn. Its home
// holds a hard link to the owner's login (batch_home.go) until the turn ends.
const productReadPrefix = "tool-"

// keepAttempt records that the stop of the attempt's turn is not proven: nothing it may still
// use (its product-read root, its restored native copy) is removed while this process runs.
func (w *Worker) keepAttempt(attemptID string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.unproven == nil {
		w.unproven = map[string]struct{}{}
	}
	w.unproven[filepath.Base(attemptID)] = struct{}{}
}

// attemptKept reports whether the stop of the attempt's turn is recorded as not proven.
func (w *Worker) attemptKept(name string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, ok := w.unproven[name]
	return ok
}

// releaseProven reports whether the attempt is no longer kept as unproven and forgets it when the proof has come: an attempt this process saw end unproven
// is released only by the marker of its root, which names the launcher turn, and the stop proof of that turn; a root without a marker, a marker that
// names no turn (unknown) and a refused proof leave it kept. Without it a proof that arrives later would free the root only after a restart.
func (w *Worker) releaseProven(name, root string) bool {
	if !w.attemptKept(name) {
		return true
	}
	if !markerPresent(root) || !w.holdProven(root) {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.unproven, name)
	return true
}

// markerPresent reports whether the directory at path holds the unproven marker as a regular entry.
func markerPresent(path string) bool {
	root, err := os.OpenRoot(path)
	if err != nil {
		return false
	}
	defer func() { _ = root.Close() }()
	info, err := root.Lstat(unprovenMarker)
	return err == nil && info.Mode().IsRegular()
}

// pendingProofs names the attempts whose turn end the journal still waits to see proven: after
// the journal is recovered it lists exactly the marked attempts without a process_gone proof or
// another final receipt (ports.TurnProofJournal), the ones whose unit may still run. ok is false
// when the journal that keeps such marks cannot list them; nothing can then be shown to be dead.
func (w *Worker) pendingProofs(ctx context.Context) (names map[string]struct{}, ok bool) {
	names = map[string]struct{}{}
	journal, has := w.cfg.Journal.(ports.TurnProofJournal)
	if !has {
		return names, true
	}
	turns, err := journal.ProvableTurns(ctx)
	if err != nil {
		return names, false
	}
	for _, t := range turns {
		names[filepath.Base(t.AttemptID)] = struct{}{}
	}
	return names, true
}

// sweepAllRestored runs at start, after the journal is recovered and before any turn: the
// product-read roots and restored copies of turns that ended are removed. A unit outlives this
// process, so nothing is assumed dead: the root or copy of an attempt whose turn end the journal
// has not seen proven is kept, as is a product-read root that still holds an attempt CLI folder
// (the startup stage removed those of proven turns through the launcher; one that remains is
// unproven or refused), and every root and copy when the journal cannot list the unproven turns.
// What is kept is logged with its reason. Only direct children with an exact prefix are removed;
// RemoveAll unlinks a symlinked entry without following it.
func (w *Worker) sweepAllRestored(ctx context.Context) {
	if w.cfg.StateRoot == "" {
		return
	}
	sessions := filepath.Join(w.cfg.StateRoot, "sessions")
	entries, err := os.ReadDir(sessions)
	if err != nil {
		return
	}
	pending, listed := w.pendingProofs(ctx)
	// A root or copy is kept for the journal's pending list and this process's own record, and
	// for its hold marker unless the launcher proves that very turn stopped now.
	keep := func(name, path string) bool {
		_, held := pending[name]
		return !listed || held || w.attemptKept(name) || !w.holdProven(path)
	}
	var unproven, failed int
	for _, entry := range entries {
		path := filepath.Join(sessions, entry.Name())
		if name, ok := strings.CutPrefix(entry.Name(), productReadPrefix); ok {
			if keep(name, path) || (entry.IsDir() && !w.clearAttemptFolders(ctx, path)) {
				unproven++
				continue
			}
			if os.RemoveAll(path) != nil {
				failed++
			}
			continue
		}
		if strings.HasPrefix(entry.Name(), jobRootPrefix) {
			continue // the folder of a job holds no copy of a native session, and [Worker.sweepJobs] alone removes it
		}
		if entry.IsDir() && strings.HasPrefix(entry.Name(), taskRootPrefix) {
			// The root of a task session (IMPL-072 A1) is kept for the next turn of its task, and goes after its retention.
			w.sweepTaskRoot(ctx, path, time.Now(), listed, pending)
		}
		if entry.IsDir() {
			k, f := sweepRestored(path, keep)
			unproven, failed = unproven+k, failed+f
		}
	}
	if unproven > 0 {
		reason := "stop_unproven"
		if !listed {
			reason = "proofs_not_listed"
		}
		w.log.WarnContext(ctx, "session roots kept: the stop of their turn is not proven", event(EventSessionRootsKept), slog.Int("count", unproven), slog.String("reason", reason))
	}
	if failed > 0 {
		w.log.WarnContext(ctx, "session roots not removed", event(EventSessionRootsKept), slog.Int("count", failed), slog.String("reason", "remove_failed"))
	}
}

// clearAttemptFolders removes the attempt CLI folders (<root>/attempts/<turn>) a session root still
// holds, each through the launcher and only after its own turn is proven stopped: the host cannot
// remove their root-owned content. It reports whether none is left.
func (w *Worker) clearAttemptFolders(ctx context.Context, root string) bool {
	left, err := os.ReadDir(filepath.Join(root, attemptsDir))
	if err != nil {
		return errors.Is(err, fs.ErrNotExist)
	}
	binder, bound := w.cfg.Credentials.(LoginBinder)
	for _, entry := range left {
		turn := entry.Name()
		if !bound || w.cfg.StopProof == nil || !turnRoot.MatchString(turn) || w.cfg.StopProof(turn) != nil {
			return false
		}
		if binder.CleanupRoot(ctx, turn, filepath.Join(root, attemptsDir, turn)) != nil {
			return false
		}
	}
	return true
}

// unprovenMarker is the file in a root (or restored copy) whose turn ended without a proof of its
// stop. It names the launcher turn of the run, so the proof can be asked for after a restart,
// whatever final receipt the attempt got: the root is removed only after that proof.
const unprovenMarker = ".breans-unproven"

// markUnproven writes the hold marker of an attempt whose stop is not proven into the directory
// that holds what its unit may still use: the product-read root, or the restored copy. A turn in
// a persistent session root has nothing the sweep removes. The marker is synced before the caller
// goes on; it holds the launcher turn id, or "unknown" when the run had no derived id, which no
// proof can ever clear. A marker that cannot be written is logged and returned: the caller then
// journals no final receipt for the attempt, so the journal keeps the hold obligation instead.
func (w *Worker) markUnproven(ctx context.Context, env ports.Envelope, turn ports.Turn) error {
	var dir string
	switch {
	case strings.HasPrefix(filepath.Base(turn.Workdir), restoredPrefix):
		dir = turn.Workdir
	case env.Tools == "product-read-v1":
		dir = filepath.Dir(turn.Workdir)
	case w.taskSessionOf(env) != nil:
		// The root of a task session stays after its turn; the sweep removes it only after the stop of its last turn is proven (IMPL-072).
		dir = w.sessionRoot(env)
	case jobOf(env) != nil:
		// The folder of a job stays for its next leg, which starts only after the stop of this one is proven (D-238).
		dir = w.jobRoot(env)
	default:
		return nil
	}
	content := turn.LauncherTurn
	if !turnRoot.MatchString(content) {
		content = "unknown"
	}
	err := writeMarker(dir, content)
	if err != nil {
		w.log.WarnContext(ctx, "unproven stop not marked on disk: the attempt is left unsealed", event(EventSessionRootsKept), slog.String("attempt", env.AttemptID), slog.String("reason", "marker_not_written"))
	}
	return err
}

// writeMarker writes the marker file of dir without following links and syncs the file and dir.
func writeMarker(dir, content string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	f, err := root.OpenFile(unprovenMarker, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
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
	if err := f.Close(); err != nil {
		return err
	}
	d, err := root.Open(".")
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return d.Sync()
}

// holdProven reports whether the directory at path may be removed as far as its hold marker goes:
// true when it has no marker, or when the launcher proves the marked turn stopped on the first
// clean answer asked for now. An unreadable or unparsable marker, a missing prover and a refused
// proof keep the directory.
func (w *Worker) holdProven(path string) bool {
	if info, err := os.Lstat(path); err == nil && !info.IsDir() {
		return true // a file or a link carries no marker; removing it follows nothing
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return false
	}
	defer func() { _ = root.Close() }()
	f, err := root.Open(unprovenMarker)
	if errors.Is(err, fs.ErrNotExist) {
		return true
	}
	if err != nil {
		return false
	}
	raw, err := io.ReadAll(io.LimitReader(f, 64))
	_ = f.Close()
	turn := strings.TrimSpace(string(raw))
	return err == nil && turnRoot.MatchString(turn) && w.cfg.StopProof != nil && w.cfg.StopProof(turn) == nil
}

// captureNative consumes a stopped trusted runtime's explicit file contract.
// The artifact is tentative: the returned reference reaches the Orchestrator in
// the result receipt, which accepts it only for the session's current holder.
// Existing official runtimes do not provide this supervisor boundary.
func (w *Worker) captureNative(ctx context.Context, env ports.Envelope, executor ports.CLIExecutor, turn ports.Turn, result ports.TurnResult) *contextstate.NativeReference {
	if env.Authority == nil {
		return nil
	}
	status := "unsupported"
	defer func() {
		w.log.InfoContext(ctx, "native filesystem capture", slog.String("attempt", env.AttemptID), slog.String("status", status))
	}()
	if w.cfg.NativeStateStore == nil {
		return nil
	}
	source, ok := executor.(ports.NativeFileSource)
	caps, _ := w.capsOf(env.Executor)
	if !ok || !slices.Contains(caps.Features, contextstate.SyntheticFileContract) {
		return nil
	}
	status = "unusable"
	if env.Session == nil || env.SelectedRoute == nil || w.refuse(ctx, env) != "" {
		return nil
	}
	binding := w.nativeBinding(env, caps, result.NativeHandle)
	if len(env.Payload.ProfileDigest) == 0 || binding.Validate() != nil {
		return nil
	}
	files, err := source.NativeFiles(ctx, turn, result)
	if files.Root == nil {
		return nil
	}
	defer func() { _ = files.Root.Close() }()
	if err != nil {
		return nil
	}
	ref, err := w.cfg.NativeStateStore.Capture(ctx, binding, files)
	if err != nil {
		return nil
	}
	status = "captured_tentative"
	return &ref
}
