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
	"slices"
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/providerlogins"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

// VersionProbe runs a snapshot of a login command with --version and returns the first line it printed. It is the only place a
// login command runs, and it runs the private snapshot, never the file the owner chose.
type VersionProbe func(ctx context.Context, path string) (string, error)

// ProviderLoginsCommands serves [ports.CommandProviderLoginsSet]: the owner's window applies an operation to the list of logins of
// an executor, or rechecks one login (IMPL-084 D-192). A command queued for another registration generation of this computer gets a refusal,
// not a change. Every outcome of a command that names its operation is recorded in the list's operations, a refusal and a failure too, so the
// window that waits for it reads why and stops waiting (IMPL-087 live r3). Generation returns the current registration generation of the worker.
type ProviderLoginsCommands struct {
	Registry   *LoginRegistry
	Generation func() int64
	Log        *slog.Logger
}

// Handle implements [ports.CommandHandler].
func (c ProviderLoginsCommands) Handle(ctx context.Context, cmd ports.HostCommand, report func(ports.HostCommandUpdate)) {
	fail := func(reason string) { report(ports.HostCommandUpdate{State: ports.CommandFailed, Reason: reason}) }
	var args ports.ProviderLoginsArgs
	if err := json.Unmarshal(cmd.Args, &args); err != nil || args.OperationID == "" {
		fail("bad_args")
		return
	}
	if c.Registry == nil || c.Generation == nil {
		fail("provider_logins_unavailable")
		return
	}
	if args.HostGeneration != c.Generation() {
		commandLog(c.Log).WarnContext(ctx, "provider logins command of another registration", slog.String("op", args.Op),
			slog.Int64("command_generation", args.HostGeneration), slog.Int64("generation", c.Generation()))
		res, err := c.Registry.Record(args.OperationID, providerlogins.OpStaleGeneration)
		outcome := res.Outcome
		if err != nil {
			commandLog(c.Log).WarnContext(ctx, "provider logins refusal not recorded", slog.Any("error", err))
			outcome, res.Revision = "refused", c.Registry.Snapshot().Revision
		}
		report(ports.HostCommandUpdate{
			State:  ports.CommandCompleted,
			Result: providerLoginsResult(args.OperationID, outcome, res.Revision),
			Reason: "stale_generation",
		})
		return
	}
	var (
		res providerlogins.OpResult
		err error
	)
	switch args.Op {
	case ports.ProviderLoginsOpApply:
		res, err = c.apply(ctx, args)
	case ports.ProviderLoginsOpRecheck:
		res, err = c.Registry.Recheck(args.OperationID, args.LoginID)
	default:
		if _, err := c.Registry.Record(args.OperationID, providerlogins.OpRejected); err != nil {
			commandLog(c.Log).WarnContext(ctx, "provider logins refusal not recorded", slog.Any("error", err))
		}
		fail("bad_args")
		return
	}
	if err != nil {
		commandLog(c.Log).WarnContext(ctx, "provider logins command failed", slog.String("op", args.Op), slog.Any("error", err))
		if _, rerr := c.Registry.Record(args.OperationID, providerlogins.OpFailed); rerr != nil {
			commandLog(c.Log).WarnContext(ctx, "provider logins failure not recorded", slog.Any("error", rerr))
		}
		fail("provider_logins_failed")
		return
	}
	report(ports.HostCommandUpdate{State: ports.CommandCompleted, Result: providerLoginsResult(res.OperationID, res.Outcome, res.Revision)})
}

// apply turns the apply operation of the window into an operation on the registry. A candidate the computer no longer has is refused
// without a change.
func (c ProviderLoginsCommands) apply(ctx context.Context, args ports.ProviderLoginsArgs) (providerlogins.OpResult, error) {
	op := providerlogins.Op{
		OperationID:      args.OperationID,
		ExpectedRevision: args.ExpectedRevision,
		Executor:         args.Executor,
		Order:            args.Order,
		Disabled:         args.Disabled,
		Remove:           args.Remove,
	}
	if args.AddCandidate == "" {
		return c.Registry.Apply(ctx, op, nil)
	}
	cand, ok := c.Registry.FindCandidate(args.AddCandidate)
	if !ok {
		return c.Registry.Reject(args.OperationID)
	}
	return c.Registry.Apply(ctx, op, &cand)
}

// providerLoginsResult encodes the result of a provider logins command.
func providerLoginsResult(operationID, outcome string, revision int64) json.RawMessage {
	raw, err := json.Marshal(ports.ProviderLoginsResult{OperationID: operationID, Outcome: outcome, Revision: revision})
	if err != nil {
		return nil
	}
	return raw
}

// commandLog returns log, or a logger that discards its records when log is nil.
func commandLog(log *slog.Logger) *slog.Logger {
	if log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return log
}

// Apply applies op to the list of its executor. When add is not nil, the candidate becomes a new login: the host snapshots its command
// and runs the snapshot with --version before the list changes, and the login starts unchecked at generation 1. A repeated operation ID
// returns the result stored before. An operation whose ExpectedRevision is not the current revision is not applied, as the domain says.
func (r *LoginRegistry) Apply(ctx context.Context, op providerlogins.Op, add *Candidate) (providerlogins.OpResult, error) {
	reg := r.Snapshot()
	if prev, ok := storedOp(reg, op.OperationID); ok {
		return prev, nil
	}
	op.AddCandidate = nil
	created := false
	if add != nil && op.ExpectedRevision == reg.Revision {
		if indexLogin(reg.Logins, add.ID) >= 0 {
			return r.Reject(op.OperationID)
		}
		login, err := r.newLogin(ctx, *add, 1)
		if err != nil {
			return providerlogins.OpResult{}, err
		}
		op.AddCandidate = &login
		created = true
	}
	var res providerlogins.OpResult
	err := r.Update(func(cur *providerlogins.Registry) error {
		if prev, ok := storedOp(*cur, op.OperationID); ok {
			res = prev
			return nil
		}
		next, out := providerlogins.Apply(*cur, op)
		*cur = next
		res = out
		return nil
	})
	if err != nil {
		return providerlogins.OpResult{}, err
	}
	if created && res.Outcome != providerlogins.OpApplied {
		r.dropSnapshot(add.ID, 1)
	}
	return res, nil
}

// Reject records an operation the host refuses before it reads the list, such as a candidate the computer no longer has, so that a
// repeated delivery of the same operation gets the same answer.
func (r *LoginRegistry) Reject(operationID string) (providerlogins.OpResult, error) {
	return r.Record(operationID, providerlogins.OpRejected)
}

// Record records outcome for an operation that changes nothing: a refusal or a failure. The window reads the outcome from the operations the
// computer reports and stops waiting for it. A repeated operation ID returns the result stored before; an empty one records nothing.
func (r *LoginRegistry) Record(operationID, outcome string) (providerlogins.OpResult, error) {
	if operationID == "" {
		return providerlogins.OpResult{}, errNoOperation
	}
	var res providerlogins.OpResult
	err := r.Update(func(cur *providerlogins.Registry) error {
		if prev, ok := storedOp(*cur, operationID); ok {
			res = prev
			return nil
		}
		res = providerlogins.OpResult{OperationID: operationID, Outcome: outcome, Revision: cur.Revision}
		recordOp(cur, res)
		return nil
	})
	return res, err
}

// Recheck makes the login with loginID unchecked under its current generation, so that its next turn runs one trial on it. The
// revision does not change. A repeated operation ID returns the result stored before.
func (r *LoginRegistry) Recheck(operationID, loginID string) (providerlogins.OpResult, error) {
	var res providerlogins.OpResult
	err := r.Update(func(cur *providerlogins.Registry) error {
		if prev, ok := storedOp(*cur, operationID); ok {
			res = prev
			return nil
		}
		next, ok := providerlogins.Recheck(*cur, loginID)
		if !ok {
			res = providerlogins.OpResult{OperationID: operationID, Outcome: providerlogins.OpRejected, Revision: cur.Revision}
			recordOp(cur, res)
			return nil
		}
		res = providerlogins.OpResult{OperationID: operationID, Outcome: providerlogins.OpApplied, Revision: next.Revision}
		recordOp(&next, res)
		*cur = next
		return nil
	})
	return res, err
}

// Confirm reads the binding of the login with loginID again, as the owner confirms it on the computer. The generation rises, so the
// health recorded before no longer applies, and the login is unchecked until its next turn. The default login has no binding to confirm.
func (r *LoginRegistry) Confirm(ctx context.Context, loginID string) (providerlogins.Login, error) {
	old, ok := r.Login(loginID)
	if !ok {
		return providerlogins.Login{}, errNoLogin
	}
	if old.Kind == providerlogins.KindDefault {
		return providerlogins.Login{}, errors.New("the default login has no binding to confirm")
	}
	fresh, err := r.InspectPath(old.Executor, old.Binding.InvokedPath)
	if err != nil {
		return providerlogins.Login{}, err
	}
	next := old.Generation + 1
	binding := providerlogins.Binding{InvokedPath: fresh.invoked, ResolvedTarget: fresh.target}
	if fresh.Kind == providerlogins.KindCommand {
		digest, version, err := r.snapshotCommand(ctx, fresh, next)
		if err != nil {
			return providerlogins.Login{}, err
		}
		binding.SHA256, binding.VersionLine = digest, version
	}
	var out providerlogins.Login
	err = r.Update(func(cur *providerlogins.Registry) error {
		i := indexLogin(cur.Logins, loginID)
		if i < 0 {
			return errNoLogin
		}
		cur.Logins[i].Binding = binding
		cur.Logins[i].Generation = next
		cur.Revision++
		out = cur.Logins[i]
		return nil
	})
	return out, err
}

// newLogin makes the login a candidate becomes at generation: a command is snapshotted and probed, a folder is kept as the path.
func (r *LoginRegistry) newLogin(ctx context.Context, c Candidate, generation int64) (providerlogins.Login, error) {
	login := providerlogins.Login{
		ID:         c.ID,
		Executor:   c.Executor,
		Kind:       c.Kind,
		Label:      c.Label,
		Generation: generation,
		Binding:    providerlogins.Binding{InvokedPath: c.invoked, ResolvedTarget: c.target},
	}
	if c.Kind == providerlogins.KindCommand {
		digest, version, err := r.snapshotCommand(ctx, c, generation)
		if err != nil {
			return providerlogins.Login{}, err
		}
		login.Binding.SHA256, login.Binding.VersionLine = digest, version
	}
	return login, nil
}

// snapshotCommand copies the command of c into a private directory, checks the copy, and runs the copy with --version within the
// configured time. It returns the SHA-256 of the copy and the version line.
func (r *LoginRegistry) snapshotCommand(ctx context.Context, c Candidate, generation int64) (digest, version string, err error) {
	if r.cfg.Version == nil {
		return "", "", errors.New("provider logins: no version probe is configured")
	}
	dir := r.snapshotDir(c.ID, generation)
	// A snapshot that did not pass its checks is removed at once; nothing runs from it afterwards.
	defer func() {
		if err != nil {
			_ = os.RemoveAll(dir)
		}
	}()
	if err := os.RemoveAll(dir); err != nil {
		return "", "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", "", err
	}
	dest := filepath.Join(dir, filepath.Base(c.invoked))
	digest, err = copyPrivate(c.target, dest)
	if err != nil {
		return "", "", err
	}
	vctx, cancel := context.WithTimeout(ctx, r.cfg.VersionTimeout)
	defer cancel()
	line, err := r.cfg.Version(vctx, dest)
	if err != nil {
		return "", "", fmt.Errorf("the command did not answer --version: %w", err)
	}
	if line == "" {
		return "", "", errors.New("the command printed no version")
	}
	return digest, line, nil
}

// copyPrivate copies the regular file src to dst, created exclusively with mode 0700, and returns the SHA-256 of the bytes it wrote.
func copyPrivate(src, dst string) (string, error) {
	in, err := os.Open(src) //nolint:gosec // the command the owner's candidate names, checked by its metadata first
	if err != nil {
		return "", err
	}
	defer func() { _ = in.Close() }()
	fi, err := in.Stat()
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() {
		return "", errors.New("the command is not a regular file")
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o700) //nolint:gosec // a private snapshot of the command
	if err != nil {
		return "", err
	}
	h := sha256.New()
	_, copyErr := io.Copy(io.MultiWriter(out, h), in)
	if err := errors.Join(copyErr, out.Sync(), out.Close()); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// snapshotDir is the private directory of the snapshot of login id at generation.
func (r *LoginRegistry) snapshotDir(id string, generation int64) string {
	return filepath.Join(r.cfg.Root, "login-snapshots", fmt.Sprintf("%s-%d", id, generation))
}

// SnapshotPath returns the path of the private copy that runs the turns of a command login, or "" for a login of another kind. The copy
// keeps the base name of the command it was made from, so that a wrapper that chooses its login by that name still does.
func (r *LoginRegistry) SnapshotPath(l providerlogins.Login) string {
	if l.Kind != providerlogins.KindCommand {
		return ""
	}
	return filepath.Join(r.snapshotDir(l.ID, l.Generation), filepath.Base(l.Binding.InvokedPath))
}

// dropSnapshot removes the snapshot of login id at generation; a failure leaves a copy that the next add replaces.
func (r *LoginRegistry) dropSnapshot(id string, generation int64) {
	_ = os.RemoveAll(r.snapshotDir(id, generation))
}

// Report returns the provider logins of this computer for the program report (IMPL-084 D-192 `9): one entry per executor that has a
// login or a candidate, with its list, its candidates, its last switch and the recent operations. The state of each login is read the way
// the registry reads it at the time of the report. The active and live-loop marks stay false until the turns report them.
func (r *LoginRegistry) Report() wire.ProviderLogins {
	reg := r.Snapshot()
	now := r.cfg.Now()
	r.mu.Lock()
	cands := slices.Clone(r.candidates)
	r.mu.Unlock()
	names := map[string]bool{}
	for _, l := range reg.Logins {
		names[l.Executor] = true
	}
	for _, c := range cands {
		names[c.Executor] = true
	}
	executors := make([]string, 0, len(names))
	for ex := range names {
		executors = append(executors, ex)
	}
	slices.Sort(executors)
	if len(executors) > wire.MaxLoginExecutors {
		executors = executors[:wire.MaxLoginExecutors]
	}
	ops := make([]wire.LoginOp, 0, len(reg.Ops))
	for _, op := range reg.Ops {
		ops = append(ops, wire.LoginOp{OperationID: op.OperationID, Outcome: op.Outcome, Revision: op.Revision})
	}
	if len(ops) > wire.MaxLoginOps {
		ops = ops[len(ops)-wire.MaxLoginOps:]
	}
	out := make(wire.ProviderLogins, 0, len(executors))
	for _, ex := range executors {
		entry := wire.ExecutorLogins{Executor: ex, Revision: reg.Revision, Items: []wire.LoginItem{}, Candidates: []wire.LoginCandidate{}, Ops: ops}
		for _, l := range reg.Logins {
			if l.Executor != ex || len(entry.Items) >= wire.MaxLoginItems {
				continue
			}
			state, until, reason := loginStateWord(reg, l, now)
			var verified time.Time
			if h := reg.Health[l.ID]; l.Enabled && h.Generation == l.Generation && h.State == providerlogins.StateReady {
				verified = h.VerifiedAt
			}
			entry.Items = append(entry.Items, wire.LoginItem{
				ID: l.ID, Kind: string(l.Kind), Label: r.reportLabel(l), Order: len(entry.Items), Enabled: l.Enabled,
				State: state, VerifiedAt: verified, Until: until, Reason: reason, Active: r.turns.Active(l.ID) > 0, LiveLoop: r.liveLogin(ex) == l.ID,
				OutsidePath: r.outsidePath(l),
			})
		}
		for _, c := range cands {
			if c.Executor != ex || indexLogin(reg.Logins, c.ID) >= 0 || r.invokedByLogin(c, reg.Logins) || len(entry.Candidates) >= wire.MaxLoginCandidates {
				continue
			}
			entry.Candidates = append(entry.Candidates, wire.LoginCandidate{ID: c.ID, Kind: string(c.Kind), Label: c.Label})
		}
		// The login whose turn completed last is current only while turns can still start on it: a login switched off, signed out, limited or
		// not answering since is no login the turns run on (IMPL-087 live r5), and the window names why none can run instead.
		if id := reg.LastSucceeded[ex]; indexLogin(reg.Logins, id) >= 0 && providerlogins.Usable(reg, id, reg.Logins[indexLogin(reg.Logins, id)].Generation, now) {
			entry.Current = id
		}
		if sw, ok := reg.LastSwitch[ex]; ok {
			entry.LastSwitch = &wire.LoginSwitch{From: sw.From, To: sw.To, Reason: sw.Reason, At: sw.At}
		}
		out = append(out, entry)
	}
	return out
}

// invokedByLogin reports whether candidate c is invoked by the same path as a login of its executor that is already in the list: a command
// login added from that path, or the default login when the program was started with that command (IMPL-087 live r3: claude-work-2 as the
// primary command was offered again as «Добавить claude-work-2»). Only the invoked paths are compared, never the targets of links: two
// names of one wrapper are two accounts.
func (r *LoginRegistry) invokedByLogin(c Candidate, logins []providerlogins.Login) bool {
	if c.invoked == "" {
		return false
	}
	invoked := filepath.Clean(c.invoked)
	for _, l := range logins {
		if l.Executor != c.Executor {
			continue
		}
		switch l.Kind {
		case providerlogins.KindCommand:
			if l.Binding.InvokedPath != "" && filepath.Clean(l.Binding.InvokedPath) == invoked {
				return true
			}
		case providerlogins.KindDefault:
			if p := r.defaultInvoked(l.Executor); p != "" && p == invoked {
				return true
			}
		}
	}
	return false
}

// defaultInvoked returns the path the default login of executor is invoked by: the configured program when it is an absolute path, or the
// first file of that name in the directories the registry scans when it is a bare name. Empty when neither is known.
func (r *LoginRegistry) defaultInvoked(executor string) string {
	p := r.cfg.ProgramPaths[executor]
	switch {
	case p == "":
		return ""
	case filepath.IsAbs(p):
		return filepath.Clean(p)
	case strings.ContainsRune(p, filepath.Separator):
		return ""
	}
	for _, dir := range r.cfg.Path {
		if !filepath.IsAbs(dir) {
			continue
		}
		candidate := filepath.Join(dir, p)
		if fi, err := os.Lstat(candidate); err == nil && !fi.IsDir() {
			return candidate
		}
	}
	return ""
}

// outsidePath reports whether l is a command login whose program lies in the directory the computer scans outside its PATH (IMPL-087 r3
// D03). The report carries only the flag, never the path.
func (r *LoginRegistry) outsidePath(l providerlogins.Login) bool {
	return l.Kind == providerlogins.KindCommand && r.cfg.OutsidePath != "" && l.Binding.InvokedPath != "" &&
		filepath.Dir(l.Binding.InvokedPath) == filepath.Clean(r.cfg.OutsidePath)
}

// reportLabel is the name the owner sees for a login: the command of the primary login (claude, claude-work, codex …) in place of the
// internal label default, which no program is called; any other login keeps its label. A program name that is not a valid label falls back
// to the executor's name, and that to the label (IMPL-087 F06).
func (r *LoginRegistry) reportLabel(l providerlogins.Login) string {
	if l.Kind != providerlogins.KindDefault {
		return l.Label
	}
	if p := r.cfg.Programs[l.Executor]; providerlogins.ValidLabel(p) {
		return p
	}
	if providerlogins.ValidLabel(l.Executor) {
		return l.Executor
	}
	return l.Label
}

// loginStateWord returns the health word of login at now, the time of the report, with the until and the reason when it has them. A
// record of another generation means unchecked, and a limit or failure whose until has come counts as ready, as the domain reads it.
func loginStateWord(reg providerlogins.Registry, l providerlogins.Login, now time.Time) (state string, until *time.Time, reason string) {
	h, ok := reg.Health[l.ID]
	if !ok || h.Generation != l.Generation {
		return string(providerlogins.StateUnchecked), nil, ""
	}
	if (h.State == providerlogins.StateLimited || h.State == providerlogins.StateFailing) && !now.Before(h.Until) {
		return string(providerlogins.StateReady), nil, ""
	}
	if h.State == providerlogins.StateLimited || h.State == providerlogins.StateFailing {
		until := h.Until
		return string(h.State), &until, h.Reason
	}
	return string(h.State), nil, h.Reason
}

// ProgramWithLogins adds the provider logins of reg to every program status base reports. A base that reports none stays none, since a
// report without a state is not accepted; a nil reg leaves base as it is.
func ProgramWithLogins(base func() *ports.ProgramStatus, reg *LoginRegistry) func() *ports.ProgramStatus {
	if base == nil || reg == nil {
		return base
	}
	return func() *ports.ProgramStatus {
		status := base()
		if status == nil {
			return nil
		}
		out := *status
		out.Logins = reg.Report()
		return &out
	}
}
