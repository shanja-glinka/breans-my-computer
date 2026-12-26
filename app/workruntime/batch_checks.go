package workruntime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// The checks of a batch (IMPL-072 A6, A7; the checks of each result stay with ResultChecks, D-134). A tool of a role marked as a
// check of the batch (workrole.Tool.ChecksBatch) is run by the work core of the owner's computer itself, without arguments, once on a
// fixed version of the tree, when every part of a batch delegated in one step (work.State.Batches) is handed in: its result, or the
// result of its open fix, is submitted, so the checks of its role ran at the hand-in. The reviews of those results wait for the outcome
// (work.Item.ReviewHeld): a reviewer sees only a version the computer checked, or one whose checks may not run without the owner (A7.1).
//
// The version is the digest of the work tree ([TreeDigester]): the commit HEAD names and every change of the tree against it, without
// a commit of the user. The intent is journalled (work.EventBatchCheckStarted) and kept as a running record before any program runs;
// the checks of the roles of the parts run one after another, each tool once even when several roles hold it; the outcome and the
// evidence are kept bound to the version, journalled (work.EventBatchChecked) and told to the cooperator (work.SignalBatchChecked).
// A tree that changed while the checks ran gives no outcome for any version, and an outcome whose version changed afterwards is marked
// stale and never carried over to the new version (A7.5, T18); the acceptance of a part compares the version of the tree at that
// moment with the one the batch passed on (AcceptanceTree). A failed check is no ready batch (A7.1); what follows is the cooperator's
// decision (A7.2). Every run is a record of its own (workstate.BatchCheck.Run), so the bound of MaxBatchRuns outlives a restart and
// each run is journalled under its own command; a run that could not run (not_run) is tried again within the bound for its checks and decisions, so a program
// or an environment that comes back unblocks the batch. A run the computer did not finish is found after a restart and recorded as not run; its processes are
// not stopped then, because nothing proves the identity of a process after a restart (A6.6). Nor is a new run begun while the stop
// of an earlier one is unproven (a run found unfinished, or one whose processes could not be stopped or counted): the old processes
// may work in the same folder. The process group of every program is kept when the program starts (workstate.BatchGroup); the batch
// waits until kill(-pgid, 0) answers ESRCH for every group of the run, which is the only proof, and otherwise for the decision of the
// owner, who may refuse the checks (a refusal runs no program). The acceptance of the parts is refused as batch_unverified meanwhile,
// the cooperator is told once (the not_run outcome of the run), and the one thing not proven is that a group of that number is ours:
// a group that stands, whoever's, is not proof, so the batch is not run. Only a work whose Core announced
// work_handoff_v1 has them; a work without a check of the batch among the tools of its roles is left as it was.

// GroupProver proves that a process group of an earlier run is gone. An executor that is not one cannot prove a stop after a restart,
// so a batch whose run was left unproven waits for the owner.
type GroupProver interface {
	// GroupAbsent reports that the process group pgid has no process at all (kill(-pgid, 0) answers ESRCH).
	GroupAbsent(pgid int) bool
}

// TreeDigester fixes the version of the work tree in dir: two calls on a tree nobody touched give the same digest, and any change of
// a file of the version gives another one. An error means that no version can be fixed there.
type TreeDigester interface {
	TreeDigest(ctx context.Context, dir string) (string, error)
	// TreeWitness proves that nobody wrote the tree between two calls: a write moves it even when the bytes come back (A→B→A).
	TreeWitness(ctx context.Context, dir string) (string, error)
}

// MaxBatchRuns bounds the runs of the checks of one batch within BatchRunWindow: a check that writes a file of the tree makes every
// run stale, and the work core stops trying instead of running it forever.
const MaxBatchRuns = 3

// BatchRunWindow is the window MaxBatchRuns counts in.
const BatchRunWindow = time.Hour

// BatchCheckInterval is how often the work core looks for batches whose checks are due.
const BatchCheckInterval = ToolRunTimeout / 3

// BatchChecks runs the checks of the batches of the works of this computer.
type BatchChecks struct {
	store     workstate.Store
	tools     workstate.RoleToolStore
	consent   RoleCommandConsent
	records   workstate.BatchCheckStore
	folders   folderReader
	exec      ToolExecutor
	prover    GroupProver
	tree      TreeDigester
	workspace *Workspace
	clock     ports.Clock
	home      string

	mu      sync.Mutex
	running map[string]bool
}

// NewBatchChecks wires the checks of the batches to the store of the works, the tools of the roles, the records of the runs, the
// folders of the works, the executor of the tools, the digest of the tree and the clock; home is the directory of a work without a
// folder, where no version can be fixed.
func NewBatchChecks(store workstate.Store, tools workstate.RoleToolStore, records workstate.BatchCheckStore, folders folderReader, exec ToolExecutor, tree TreeDigester, clock ports.Clock, home string) *BatchChecks {
	uc := &BatchChecks{store: store, tools: tools, records: records, folders: folders, exec: exec, tree: tree, clock: clock, home: home, running: map[string]bool{}}
	uc.prover, _ = exec.(GroupProver)
	return uc
}

// WithProjectWorkspace selects the established child or composed Work box when running a project's batch checks.
func (uc *BatchChecks) WithProjectWorkspace(workspace *Workspace) *BatchChecks {
	uc.workspace = workspace
	return uc
}

// WithRoleCommandConsent provides Core's live decision for the checks that require consent.
func (uc *BatchChecks) WithRoleCommandConsent(consent RoleCommandConsent) *BatchChecks {
	uc.consent = consent
	return uc
}

// batchTool is one check of a batch with the role that holds it.
type batchTool struct {
	role       string
	tool       workstate.StoredTool
	alsoHeldBy []workstate.StoredTool
	permission toolPermission
}

// Execute runs the checks that are due in the work and returns how many batches it checked. An error is a failure of this program's
// own store; a refusal of the work to journal a check (the batch is gone) is not one.
func (uc *BatchChecks) Execute(ctx context.Context, workID string) (int, error) {
	if uc == nil || uc.store == nil || uc.tools == nil || uc.records == nil || uc.exec == nil || uc.tree == nil || uc.clock == nil {
		return 0, nil
	}
	st, err := uc.store.Load(ctx, workID)
	if errors.Is(err, workstate.ErrUnknownWork) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("load work %q for the checks of its batches: %w", workID, err)
	}
	if !st.Work.Handoff {
		return 0, nil
	}
	records, err := uc.records.BatchChecks(ctx, workID)
	if err != nil {
		return 0, err
	}
	latest := map[string]workstate.BatchCheck{}
	unproven := map[string]bool{} // batches whose earlier run has no proof that what it started is stopped
	runs := map[[2]string]int{}
	since := nowMs(uc.clock) - BatchRunWindow.Milliseconds()
	for _, rec := range records {
		if rec.State == workstate.BatchRunning && !uc.isRunning(workID, rec.BatchID) {
			if rec, err = uc.interrupted(ctx, rec); err != nil {
				return 0, err
			}
		}
		if rec.State != workstate.BatchRunning && !rec.Journalled {
			// The outcome was kept and the computer stopped before it reached the journal: it is delivered now (the command id is
			// derived from the run, so a delivery that did happen is replayed, not repeated).
			if err := uc.journal(ctx, rec, false, ""); err != nil {
				return 0, err
			}
			rec.Journalled = true
			if err := uc.records.PutBatchCheck(ctx, rec); err != nil {
				return 0, err
			}
		}
		if rec.StopUnproven && rec.StopProvenAtMs == 0 && rec.State != workstate.BatchRunning {
			if uc.groupsGone(rec) {
				rec.StopProvenAtMs = nowMs(uc.clock)
				if err := uc.records.PutBatchCheck(ctx, rec); err != nil {
					return 0, err
				}
			} else {
				unproven[rec.BatchID] = true
			}
		}
		if rec.StartedAtMs > since {
			runs[[2]string{rec.BatchID, rec.ChecksKey}]++ // The budget counts runs of these checks and decisions across restarts.
		}
		if prev, ok := latest[rec.BatchID]; !ok || rec.Run >= prev.Run {
			latest[rec.BatchID] = rec
		}
	}
	dir, err := toolDirectory(ctx, uc.folders, workID, uc.home)
	if err != nil {
		return 0, err
	}
	version := uc.versionOnce(ctx, dir)
	ran := 0
	for _, b := range st.Batches() {
		if b.Settled {
			continue // every part is accepted: nothing of the batch waits for its checks any more
		}
		checks, key, err := uc.checksOf(ctx, st, b)
		if err != nil {
			return ran, err
		}
		if len(checks) == 0 {
			continue
		}
		last, had := latest[b.ID]
		if had && last.State == workstate.BatchRunning {
			continue
		}
		withheld := noneAllowed(checks)
		if unproven[b.ID] && !allRefused(checks) {
			continue // the old processes may still work in the folder: nothing runs until their stop is proven or the owner refuses
		}
		batchDir := dir
		var now string
		var nowErr error
		if item, err := projectBatchItem(st, b); err != nil {
			nowErr = err
		} else if item != "" {
			batchDir, nowErr = uc.workspace.projectCheckFolder(ctx, st, item)
			if nowErr == nil {
				now, nowErr = uc.tree.TreeDigest(ctx, batchDir)
			}
		} else {
			now, nowErr = version()
		}
		sameVersion := (nowErr == nil && last.Digest != "" && now == last.Digest) || (nowErr != nil && last.Digest == "")
		current := had && last.State != work.BatchStale && sameVersion && last.ChecksKey == key
		switch {
		case current && (last.State == work.BatchPassed || last.State == work.BatchRefused):
			if len(b.HeldReviews) > 0 {
				// A result was handed in again and the tree and the checks are the ones checked: the outcome holds for it, and the
				// reviews it held are opened under a command of their own (A7.5: the evidence of what did not change is reused).
				if err := uc.journal(ctx, last, false, strings.Join(b.HeldReviews, ",")); err != nil {
					return ran, err
				}
			}
			continue
		case current && last.State != work.BatchNotRun:
			continue // failed or timed out on this version with these checks: the cooperator decides what follows (A7.2)
		case had && !current && last.State != work.BatchStale && last.Digest != "" && nowErr == nil:
			if err := uc.stale(ctx, last, now, last.ChecksKey != key); err != nil {
				return ran, err
			}
		}
		// A batch never checked, an outcome that went stale, or one that could not run (the program or the environment may be back) is
		// run again, at most MaxBatchRuns times in BatchRunWindow.
		// Checks that may not run without the owner start no program, so that is recorded at once, whatever the bound, and the reviews it
		// holds are opened.
		if !b.Ready || (runs[[2]string{b.ID, key}] >= MaxBatchRuns && !withheld) {
			continue
		}
		if err := uc.run(ctx, st, b, checks, key, batchDir, now, nowErr, last.Run+1); err != nil {
			return ran, err
		}
		ran++
	}
	return ran, nil
}

func projectBatchItem(st work.State, b work.Batch) (string, error) {
	if len(b.Parts) == 0 {
		return "", nil
	}
	key, integrate := st.ProjectBox(b.Parts[0])
	for _, item := range b.Parts[1:] {
		if next, nextIntegrates := st.ProjectBox(item); next != key || nextIntegrates != integrate {
			return "", errors.New("the batch refers to different project workspaces")
		}
	}
	if key == "" {
		return "", nil
	}
	return b.Parts[0], nil
}

// groupsGone reports that every process group the run started is absent. A run with no group kept, or a computer that cannot look for
// a group, proves nothing.
func (uc *BatchChecks) groupsGone(rec workstate.BatchCheck) bool {
	if uc.prover == nil || len(rec.Groups) == 0 || rec.LaunchingTool != 0 {
		return false // a program that was being started has a group nobody kept: no group named here proves the stop
	}
	return !slices.ContainsFunc(rec.Groups, func(g workstate.BatchGroup) bool { return !uc.prover.GroupAbsent(g.Pgid) })
}

// versionOnce returns a reader of the version of the tree that asks the digester once per pass.
func (uc *BatchChecks) versionOnce(ctx context.Context, dir string) func() (string, error) {
	var (
		done   bool
		digest string
		err    error
	)
	return func() (string, error) {
		if !done {
			done = true
			if dir == "" || dir == uc.home {
				err = errors.New("the work has no folder of its own")
			} else {
				digest, err = uc.tree.TreeDigest(ctx, dir)
			}
		}
		return digest, err
	}
}

// checksOf returns the checks of the batch held by the roles of its parts, each fingerprint once, and the key of the set: the
// fingerprints with the decision of the owner on each, so a changed command, a new check or an allowance gives another key and the
// batch is checked again on the same version.
func (uc *BatchChecks) checksOf(ctx context.Context, st work.State, b work.Batch) ([]batchTool, string, error) {
	var roles []string
	for _, id := range b.Parts {
		for _, it := range st.Items {
			if it.ID == id && it.Role != "" && !slices.Contains(roles, it.Role) {
				roles = append(roles, it.Role)
			}
		}
	}
	var out []batchTool
	for _, role := range roles {
		stored, err := uc.tools.RoleTools(ctx, st.Work.ID, role)
		if err != nil {
			return nil, "", err
		}
		for _, t := range stored {
			if !t.Tool.ChecksBatch {
				continue
			}
			if i := slices.IndexFunc(out, func(o batchTool) bool { return o.tool.Digest == t.Digest }); i >= 0 {
				out[i].alsoHeldBy = append(out[i].alsoHeldBy, t)
				continue
			}
			out = append(out, batchTool{role: role, tool: t})
		}
	}
	for i, c := range out {
		permission, err := uc.batchPermit(ctx, st, c)
		if err != nil {
			return nil, "", err
		}
		out[i].permission = permission
	}
	return out, batchChecksKey(out), nil
}

// batchChecksKey binds the outcome to the commands and the decisions that governed their execution.
func batchChecksKey(checks []batchTool) string {
	words := make([]string, 0, len(checks))
	for _, c := range checks {
		words = append(words, c.tool.Digest+"="+string(c.permission)+"@"+c.tool.OwnerID)
	}
	slices.Sort(words)
	sum := sha256.Sum256([]byte(strings.Join(words, "\n")))
	return hex.EncodeToString(sum[:16])
}

// run fixes the version, journals the intent, runs every check once and keeps and journals the outcome.
func (uc *BatchChecks) run(ctx context.Context, st work.State, b work.Batch, checks []batchTool, key, dir, digest string, versionErr error, gen int64) error {
	workID := st.Work.ID
	rec := workstate.BatchCheck{WorkID: workID, BatchID: b.ID, ParentItemID: b.ParentItemID, Parts: slices.Clone(b.Parts), ChecksKey: key, StartedAtMs: nowMs(uc.clock), Run: gen}
	if noneAllowed(checks) {
		// No check may run without the owner: nothing runs on any version, and the work does not wait for an answer (D-233).
		if versionErr == nil {
			rec.Digest = digest
		}
		rec.State, rec.DoneAtMs = work.BatchRefused, nowMs(uc.clock)
		rec.Summary = withheldReason(checks)
		rec.Evidence = []string{"Batch checks not run by the computer: " + rec.Summary + "; the batch is NOT CHECKED."}
		return uc.finish(ctx, rec)
	}
	if versionErr != nil {
		rec.State, rec.DoneAtMs = work.BatchNotRun, nowMs(uc.clock)
		rec.Summary = cutLine("no version of the tree could be fixed: "+versionErr.Error(), work.MaxReasonBytes)
		rec.Evidence = []string{cutLine("Batch checks not run by the computer: no version of the tree could be fixed ("+versionErr.Error()+"); the batch is not ready for acceptance.", work.MaxEvidenceBytes)}
		return uc.finish(ctx, rec)
	}
	witness, err := uc.tree.TreeWitness(ctx, dir)
	if err != nil {
		rec.State, rec.DoneAtMs = work.BatchNotRun, nowMs(uc.clock)
		rec.Summary = "no witness of the tree could be taken"
		rec.Evidence = []string{"Batch checks not run by the computer: no witness of the tree could be taken, so a write during the run could not be seen."}
		return uc.finish(ctx, rec)
	}
	rec.Digest, rec.State = digest, workstate.BatchRunning
	// The intent comes before any program: the journal of the work first, then the record a restart finds.
	if err := uc.journal(ctx, rec, true, ""); err != nil {
		return err
	}
	uc.setRunning(workID, b.ID, true)
	defer uc.setRunning(workID, b.ID, false)
	if err := uc.records.PutBatchCheck(ctx, rec); err != nil {
		return err
	}
	short := digest[:min(12, len(digest))]
	var summary []string
	var putErr error
	var decisionChanged bool
	// The group of every program is kept as the program starts, so a computer that stops while it runs still knows what to look for;
	// before the program starts the record says that one is being started, and the group clears it. A group that cannot be kept
	// leaves it set (the registration is unfinished) and the run stops the program at once.
	for n, c := range checks {
		rec.LaunchingTool = n + 1
		if err := uc.records.PutBatchCheck(ctx, rec); err != nil {
			return err // nothing of this tool was started
		}
		runCtx := ports.WithToolGroupStarted(ctx, func(pgid int) error {
			rec.Groups = append(rec.Groups, workstate.BatchGroup{Pgid: pgid, StartedAtMs: nowMs(uc.clock)})
			kept := rec
			kept.LaunchingTool = 0
			if err := uc.records.PutBatchCheck(ctx, kept); err != nil {
				putErr = err
				return err
			}
			rec.LaunchingTool = 0
			return nil
		})
		permission, _ := uc.batchPermit(runCtx, st, c)
		if st.Trial.Active() && !trialFolder(st, dir) {
			permission = toolTrialRefused
		}
		decisionChanged = decisionChanged || permission != c.permission
		out, line := uc.runOne(runCtx, dir, c, permission)
		if putErr == nil {
			rec.LaunchingTool = 0 // the program was started and kept, or none was started
		}
		rec.Tools = append(rec.Tools, out)
		rec.Evidence = append(rec.Evidence, cutLine(fmt.Sprintf("Batch check on version %s: %s", short, line), work.MaxEvidenceBytes))
		summary = append(summary, fmt.Sprintf("%s (role %s) %s", out.Tool, out.Role, outcomeWords(out)))
		if putErr != nil {
			break // the group was not kept: the program was stopped and nothing else is started
		}
		if out.StopUnproven || out.StopFailed {
			// What this check started may still run: no other check is started beside it. The run is not_run or failed and the batch
			// waits for the proof of the stop.
			for _, rest := range checks[n+1:] {
				rec.Tools = append(rec.Tools, workstate.BatchToolOutcome{Role: rest.role, Tool: rest.tool.Tool.Name, Digest: rest.tool.Digest, Outcome: work.BatchNotRun, ExitCode: -1})
				summary = append(summary, fmt.Sprintf("%s (role %s) did not run: the stop of %s is not proven", rest.tool.Tool.Name, rest.role, out.Tool))
				rec.Evidence = append(rec.Evidence, cutLine(fmt.Sprintf("Batch check %s (role %s) was not started: the stop of %s is not proven, and what it started may still run.", rest.tool.Tool.Name, rest.role, out.Tool), work.MaxEvidenceBytes))
			}
			break
		}
	}
	if putErr != nil {
		// The group of a program could not be kept and the program was stopped at once. The kept record still says that the program
		// was being started (LaunchingTool), so after this run it is found unfinished: no group proves the stop and the batch waits
		// for the owner. The run has no outcome.
		return putErr
	}
	rec.Evidence = append(rec.Evidence, "Processes a check moved out of its process group (setsid) are not followed by the computer; a check that starts lasting services this way leaves them running. A file git does not ignore that a check created and removed again is not seen by the witness of the tree: it is no part of the version either.")
	rec.State = batchOutcome(rec.Tools)
	if decisionChanged {
		rec.State = work.BatchNotRun
		rec.Evidence = append(rec.Evidence, "A command's permission changed before execution. The outcome does not verify the batch for the original decisions.")
	}
	after, errDigest := uc.tree.TreeDigest(ctx, dir)
	afterWitness, errWitness := uc.tree.TreeWitness(ctx, dir)
	if errDigest != nil || errWitness != nil || after != digest || afterWitness != witness {
		// The checks did not see one version (a write, even one that put the bytes back): their outcome belongs to none and is
		// never given to a version (T18).
		rec.State = work.BatchStale
		rec.Evidence = append(rec.Evidence, "The tree was written while the checks of the batch ran: the outcome holds for no version, and the batch is checked again on its version.")
	} else if rec.State != work.BatchPassed {
		rec.Evidence = append(rec.Evidence, "The batch is not ready for acceptance: a check of the batch did not pass (A7.1). Returning a part to its executor or a diagnostic task is the cooperator's decision.")
	}
	if len(rec.Evidence) > work.MaxEvidenceItems {
		rec.Evidence = rec.Evidence[:work.MaxEvidenceItems]
	}
	rec.DoneAtMs = nowMs(uc.clock)
	for _, t := range rec.Tools {
		rec.StopUnproven = rec.StopUnproven || t.StopUnproven || t.StopFailed
	}
	if rec.StopUnproven {
		summary = append(summary, "stop_unproven: waiting for proof that its processes are stopped, no new run begins until then")
		rec.Evidence = append(rec.Evidence, "stop_unproven: the batch is not run again until every process group of this run is proven absent (kill(-pgid, 0)) or the owner refuses its checks.")
		if len(rec.Evidence) > work.MaxEvidenceItems {
			rec.Evidence = rec.Evidence[len(rec.Evidence)-work.MaxEvidenceItems:]
		}
	}
	rec.Summary = cutLine(strings.Join(summary, "; "), work.MaxReasonBytes)
	return uc.finish(ctx, rec)
}

// finish keeps the outcome, journals it and notes that the journal has it; a stop between the two is delivered by the next pass.
func (uc *BatchChecks) finish(ctx context.Context, rec workstate.BatchCheck) error {
	if err := uc.records.PutBatchCheck(ctx, rec); err != nil {
		return err
	}
	if err := uc.journal(ctx, rec, false, ""); err != nil {
		return err
	}
	rec.Journalled = true
	return uc.records.PutBatchCheck(ctx, rec)
}

// batchPermit checks every role that holds the command before running it once for the batch.
func (uc *BatchChecks) batchPermit(ctx context.Context, st work.State, c batchTool) (toolPermission, error) {
	if st.Trial.Active() && !trialCommand(uc.exec, c.tool) {
		return toolTrialRefused, nil
	}
	ownerID := st.Work.OwnerID
	permission, err := permit(ctx, uc.tools, uc.consent, ownerID, c.tool)
	for _, holder := range c.alsoHeldBy {
		if err != nil || permission != toolPermitted {
			break
		}
		permission, err = permit(ctx, uc.tools, uc.consent, ownerID, holder)
	}
	return permission, err
}

// allRefused reports whether the owner explicitly refused every check in the planning pass.
func allRefused(checks []batchTool) bool {
	return len(checks) > 0 && !slices.ContainsFunc(checks, func(c batchTool) bool {
		return c.permission != toolLocallyRefused && c.permission != toolForeignRefused
	})
}

// noneAllowed reports whether no check of the batch may run without the owner: each one was refused, or another person wrote it and
// the owner has not answered yet.
func noneAllowed(checks []batchTool) bool {
	return len(checks) > 0 && !slices.ContainsFunc(checks, func(c batchTool) bool {
		return c.permission != toolLocallyRefused && c.permission != toolForeignRefused && c.permission != toolForeignPending && c.permission != toolTrialRefused
	})
}

// withheldReason says why no check of the batch ran.
func withheldReason(checks []batchTool) string {
	has := func(p toolPermission) bool {
		return slices.ContainsFunc(checks, func(c batchTool) bool { return c.permission == p })
	}
	switch pending := has(toolForeignPending); {
	case has(toolTrialRefused):
		return work.TrialRefusal
	case pending && (has(toolLocallyRefused) || has(toolForeignRefused)):
		return "the owner refused the checks of the batch or has not enabled them yet"
	case pending:
		return "another person wrote the checks of the batch and the owner has not enabled them yet"
	case has(toolForeignRefused):
		return "the owner refused every check of the batch"
	}
	return "the owner refused every check of the batch on the computer"
}

// runOne runs one check of the batch and returns its outcome and the line of evidence about it.
func (uc *BatchChecks) runOne(ctx context.Context, dir string, c batchTool, permission toolPermission) (out workstate.BatchToolOutcome, line string) {
	out = workstate.BatchToolOutcome{Role: c.role, Tool: c.tool.Tool.Name, Digest: c.tool.Digest, ExitCode: -1}
	name := fmt.Sprintf("%s (role %s)", c.tool.Tool.Name, c.role)
	switch permission {
	case toolTrialRefused:
		out.Outcome = work.BatchRefused
		return out, work.TrialRefusal
	case toolOwnerMismatch:
		out.Outcome = work.BatchNotRun
		return out, name + " was not run: it is not held for the owner of this work on this computer."
	case toolLocallyRefused:
		out.Outcome = work.BatchRefused
		return out, name + " was not run: the owner refused it on the computer."
	case toolForeignRefused:
		out.Outcome = work.BatchRefused
		return out, name + " was not run: the owner refused it in Breans."
	case toolForeignPending:
		out.Outcome = work.BatchRefused
		return out, name + " was not run: another person wrote it and the owner has not enabled it in Breans yet."
	case toolPermitted:
	default:
		out.Outcome = work.BatchNotRun
		return out, name + " was not run: the owner's decision could not be checked."
	}
	run, err := uc.exec.Run(ctx, dir, c.tool.Tool, nil, ToolRunTimeout)
	if err != nil {
		out.Outcome = work.BatchNotRun
		return out, name + " could not be started."
	}
	out.ExitCode, out.Leftover, out.StopFailed = run.ExitCode, run.Leftover, run.StopFailed
	switch {
	case run.TimedOut:
		out.Outcome = work.BatchTimedOut
		line = name + " DID NOT FINISH in its time."
	case ctx.Err() != nil:
		out.Outcome = work.BatchNotRun
		line = name + " was stopped with the computer."
	case run.ExitCode == 0 && !run.StopFailed:
		out.Outcome = work.BatchPassed
		line = name + " passed (exit 0)."
	default:
		out.Outcome = work.BatchFailed
		line = fmt.Sprintf("%s FAILED (exit %d).", name, run.ExitCode)
	}
	out.StopUnproven = run.StopUnproven
	switch {
	case run.StopFailed:
		out.Outcome = work.BatchFailed
		line += " The processes it started could not be stopped, so it is no success."
	case run.StopUnproven:
		line += " stop_unproven: the computer could not prove that what it started was stopped, so it may still run."
		if out.Outcome == work.BatchPassed {
			// A pass needs a proven stop (A6.6): the check ran well, but its run is no pass; it is tried again.
			out.Outcome = work.BatchNotRun
			line += " The check is not counted as passed."
		}
	case run.Leftover:
		line += " The processes it left were stopped."
	}
	if out.Outcome == work.BatchFailed || out.Outcome == work.BatchTimedOut {
		line += " The end of its output: " + oneLine(tailText(run.Output, maxCheckOutputInEvidence))
	}
	return out, line
}

// batchOutcome is the outcome of the batch: passed when every check passed, otherwise the first of failed, timed out, not run and
// refused that a check had.
func batchOutcome(tools []workstate.BatchToolOutcome) string {
	for _, worst := range []string{work.BatchFailed, work.BatchTimedOut, work.BatchNotRun, work.BatchRefused} {
		if slices.ContainsFunc(tools, func(t workstate.BatchToolOutcome) bool { return t.Outcome == worst }) {
			return worst
		}
	}
	return work.BatchPassed
}

// outcomeWords is the outcome of one check in the detail of the signal.
func outcomeWords(t workstate.BatchToolOutcome) string {
	switch t.Outcome {
	case work.BatchFailed:
		if t.StopFailed {
			return "left processes that could not be stopped"
		}
		return fmt.Sprintf("failed (exit %d)", t.ExitCode)
	case work.BatchTimedOut:
		return "did not finish in its time"
	case work.BatchNotRun:
		return "did not run"
	case work.BatchRefused:
		return "may not run without the owner"
	}
	return "passed"
}

// stale marks the outcome of an earlier version stale and journals it.
func (uc *BatchChecks) stale(ctx context.Context, rec workstate.BatchCheck, now string, checksChanged bool) error {
	rec.State = work.BatchStale
	why := "the tree changed after this version was checked"
	if checksChanged {
		why = "the checks of the roles or the owner's decision on them changed"
	}
	rec.Evidence = append(rec.Evidence, "This outcome no longer holds for the batch (version now "+now[:min(12, len(now))]+"): "+why+".")
	if len(rec.Evidence) > work.MaxEvidenceItems {
		rec.Evidence = rec.Evidence[len(rec.Evidence)-work.MaxEvidenceItems:]
	}
	rec.Summary, rec.Journalled = why, false
	return uc.finish(ctx, rec)
}

// interrupted records a run a restart found unfinished as not run.
func (uc *BatchChecks) interrupted(ctx context.Context, rec workstate.BatchCheck) (workstate.BatchCheck, error) {
	rec.State, rec.DoneAtMs = work.BatchNotRun, nowMs(uc.clock)
	rec.StopUnproven = true
	rec.Evidence = append(rec.Evidence, "The computer stopped while the checks of this batch ran: the run has no outcome. stop_unproven: its processes are not stopped after the restart, because nothing proves that a process found now is one of that run; they may still run. The batch waits until every process group the run started is proven absent (kill(-pgid, 0)) or the owner refuses its checks; no new run begins before.")
	if len(rec.Evidence) > work.MaxEvidenceItems {
		rec.Evidence = rec.Evidence[len(rec.Evidence)-work.MaxEvidenceItems:]
	}
	rec.Summary, rec.Journalled = "the computer stopped during the run; stop_unproven: what the run started may still run; waiting for proof that it is stopped", false
	return rec, uc.finish(ctx, rec)
}

// journal applies work.State.NoteBatchCheck for the run rec: its intent (started) or its state as the outcome. The command id is
// derived from the batch, the run, the version, the checks and the phase, and release names the held reviews a repeated outcome opens,
// so a repeated pass replays the receipt while every run, every outcome of a run and every release is journalled once (a failure
// after an allowance is never answered with the receipt of an earlier failure). A refusal (the batch is gone, the work no longer has
// the protocol) is not an error of the store.
func (uc *BatchChecks) journal(ctx context.Context, rec workstate.BatchCheck, started bool, release string) error {
	phase, outcome := rec.State, rec.State
	if started {
		phase, outcome = "started", ""
	}
	sum := sha256.Sum256([]byte(strings.Join([]string{rec.BatchID, strconv.FormatInt(rec.Run, 10), rec.Digest, rec.ChecksKey, phase, release}, "\x00")))
	cmdID := "batch-" + hex.EncodeToString(sum[:12])
	in := work.BatchCheckInput{CommandRef: cmdID, Origin: threadcore.OriginSystem, BatchID: rec.BatchID, Digest: rec.Digest, Started: started, Outcome: outcome, Detail: rec.Summary}
	if started {
		in.Detail = ""
	}
	p, err := bind("NoteBatchCheck", in, "", func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.NoteBatchCheck(in)
	})
	if err != nil {
		return err
	}
	_, err = commit(ctx, uc.store, rec.WorkID, cmdID, p.settle(settleEnv{ref: cmdID, origin: threadcore.OriginSystem, nowMs: nowMs(uc.clock)}))
	if err != nil && work.IsRefusal(err) {
		return nil
	}
	return err
}

// AcceptanceTree fixes the version of the tree of the work before a report of it is recorded (IMPL-072 A7.5), for the gate of the
// acceptance of a part, which compares it inside the transaction of the acceptance with the mark the work has then. fixed is false
// only when the work is read and has no batch with checks that waits for an acceptance, so no acceptance can need a version; a work
// that cannot be read has its tree read all the same. digest is empty when the work has no folder or no version can be fixed, and
// an acceptance that needs it is then refused.
func (uc *BatchChecks) AcceptanceTree(ctx context.Context, workID, itemID string) (digest string, fixed bool) {
	if uc == nil || uc.tree == nil {
		return "", false
	}
	if uc.store != nil {
		if st, err := uc.store.Load(ctx, workID); err == nil {
			if key, integrate := st.ProjectBox(itemID); key != "" && integrate {
				return uc.workspace.projectAcceptanceTree(ctx, st, itemID), true
			}
			waits := false
			for _, b := range st.Batches() {
				waits = waits || (b.Required && !b.Settled)
			}
			if !waits {
				return "", false
			}
			if key, _ := st.ProjectBox(itemID); key != "" {
				dir, err := uc.workspace.projectCheckFolder(ctx, st, itemID)
				if err != nil {
					return "", true
				}
				digest, err = uc.tree.TreeDigest(ctx, dir)
				if err != nil {
					return "", true
				}
				return digest, true
			}
		}
	}
	dir, err := toolDirectory(ctx, uc.folders, workID, uc.home)
	if err != nil || dir == "" || dir == uc.home {
		return "", true
	}
	digest, err = uc.tree.TreeDigest(ctx, dir)
	if err != nil {
		return "", true
	}
	return digest, true
}

// isRunning reports whether this process runs the checks of the batch now.
func (uc *BatchChecks) isRunning(workID, batchID string) bool {
	uc.mu.Lock()
	defer uc.mu.Unlock()
	return uc.running[workID+"\x00"+batchID]
}

// setRunning notes that this process runs the checks of the batch, or no longer does.
func (uc *BatchChecks) setRunning(workID, batchID string, on bool) {
	uc.mu.Lock()
	defer uc.mu.Unlock()
	if on {
		uc.running[workID+"\x00"+batchID] = true
		return
	}
	delete(uc.running, workID+"\x00"+batchID)
}
