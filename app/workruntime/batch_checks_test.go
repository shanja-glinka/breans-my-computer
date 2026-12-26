package workruntime

import (
	"cmp"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/workrole"
	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

func TestBatchChecksUseLiveConsentForEachRoleAndRetryAfterEnable(t *testing.T) {
	r := newBatchRig(t, true)
	check := r.tools.byWork["w1"]["dev"][1]
	if err := r.tools.ReplaceRoleTools(t.Context(), "w1", r.tools.byWork["w1"], workstate.RoleToolKey{RoleKey: "qa", Name: check.Name}); err != nil {
		t.Fatal(err)
	}
	var calls int
	var decide func() (string, error)
	r.checks.WithRoleCommandConsent(commandConsentFunc(func(body workbridgev1.RoleCommandBody) (workbridgev1.RoleCommandResponse, error) {
		calls++
		if body.RoleKey != "qa" || body.Digest != check.Fingerprint() {
			t.Errorf("unexpected consent subject: %+v", body)
		}
		decision, err := decide()
		return workbridgev1.RoleCommandResponse{Foreign: true, Decision: decision}, err
	}))
	// Decide changes after planning the key, before either role's copy of the check can start.
	decide = func() (string, error) {
		if calls == 1 {
			return workbridgev1.RoleCommandAllowed, nil
		}
		return workbridgev1.RoleCommandRefused, nil
	}
	r.pass(t)
	if r.exec.runs != 0 || calls != 2 || r.markOf(t).Outcome != work.BatchNotRun {
		t.Fatalf("consent revoked after planning: runs = %d, lookups = %d, mark = %+v", r.exec.runs, calls, r.markOf(t))
	}
	decide = func() (string, error) { return workbridgev1.RoleCommandPending, nil }
	for range MaxBatchRuns + 1 {
		r.pass(t)
	}
	// A work does not wait for the answer: the reviews go on, and the outcome says that nothing was checked (D-233).
	if mark := r.markOf(t); r.exec.runs != 0 || mark.Outcome != work.BatchRefused || !strings.Contains(mark.Detail, "has not enabled them yet") {
		t.Fatalf("consent pending: runs = %d, mark = %+v", r.exec.runs, mark)
	}
	if held := r.store.states["w1"].Batches()[0].HeldReviews; len(held) != 0 {
		t.Fatalf("the reviews wait for the owner's answer: %v", held)
	}
	decide = func() (string, error) { return "", errors.New("offline") }
	r.pass(t)
	if r.exec.runs != 0 || r.markOf(t).Outcome != work.BatchNotRun {
		t.Fatalf("consent unavailable: runs = %d, mark = %+v", r.exec.runs, r.markOf(t))
	}
	decide = func() (string, error) { return workbridgev1.RoleCommandAllowed, nil }
	r.exec.answer = ToolRun{ExitCode: 0}
	r.pass(t)
	if r.exec.runs != 1 || r.markOf(t).Outcome != work.BatchPassed {
		t.Fatalf("consent restored on the same version: runs = %d, mark = %+v", r.exec.runs, r.markOf(t))
	}
}

// memBatchRecords keeps the runs of the checks of the batches in memory, as the SQLite store does.
type memBatchRecords struct {
	recs []workstate.BatchCheck
	// failPut makes a write fail when it answers true for the record.
	failPut func(workstate.BatchCheck) bool
}

// PutBatchCheck replaces the record of the same batch and run, or adds it.
func (m *memBatchRecords) PutBatchCheck(_ context.Context, c workstate.BatchCheck) error {
	if m.failPut != nil && m.failPut(c) {
		return errors.New("the store is full")
	}
	for i, r := range m.recs {
		if r.WorkID == c.WorkID && r.BatchID == c.BatchID && r.Run == c.Run {
			m.recs = append(m.recs[:i], m.recs[i+1:]...)
			break
		}
	}
	m.recs = append(m.recs, c)
	return nil
}

// BatchChecks returns the runs of the work in the order they were stored.
func (m *memBatchRecords) BatchChecks(_ context.Context, workID string) ([]workstate.BatchCheck, error) {
	var out []workstate.BatchCheck
	for _, r := range m.recs {
		if r.WorkID == workID {
			out = append(out, r)
		}
	}
	return out, nil
}

// fakeTree says the version and the witness of the tree a test sets.
type fakeTree struct{ digest, witness string }

// TreeDigest returns the version the test set.
func (f *fakeTree) TreeDigest(context.Context, string) (string, error) { return f.digest, nil }

// TreeWitness returns the witness the test set.
func (f *fakeTree) TreeWitness(context.Context, string) (string, error) { return f.witness, nil }

// batchExec runs the checks of a batch: it counts the runs, answers what the test queued, and may change the tree while it runs.
type batchExec struct {
	runs   int
	answer ToolRun
	// startErr is returned instead of a run: the program could not be started.
	startErr error
	tree     *fakeTree
	during   string
	writes   bool
	// pgid is the process group a run reports at its start (4242 when 0); gone are the groups that are absent now.
	pgid int
	gone map[int]bool
	// answers are the outcomes of the runs in order, before answer is used; onStart is called inside a run before its program starts.
	answers []ToolRun
	onStart func()
}

// GroupAbsent reports whether the test made the group absent.
func (e *batchExec) GroupAbsent(pgid int) bool { return e.gone[pgid] }

// Run counts the run, tells the group it started, changes the tree when the test asked for it and answers the queued outcome.
func (e *batchExec) Run(ctx context.Context, _ string, _ workrole.Tool, _ map[string]string, _ time.Duration) (ToolRun, error) {
	e.runs++
	if e.startErr != nil {
		return ToolRun{}, e.startErr
	}
	if e.onStart != nil {
		e.onStart()
	}
	if told := ports.ToolGroupStartedFrom(ctx); told != nil {
		if err := told(cmp.Or(e.pgid, 4242)); err != nil {
			return ToolRun{}, err // the program is stopped at once, as the real executor does
		}
	}
	if len(e.answers) > 0 {
		a := e.answers[0]
		e.answers = e.answers[1:]
		return a, nil
	}
	if e.during != "" {
		e.tree.digest = e.during
	}
	if e.writes {
		// The check writes a file of the tree and puts its bytes back: the version stays, the witness moves.
		e.tree.witness += "+"
	}
	return e.answer, nil
}

// batchFolders gives every work the folder /box.
type batchFolders struct{}

// Folder returns the folder of the work.
func (batchFolders) Folder(context.Context, string) (path, mode string, found bool, err error) {
	return "/box", "write", true, nil
}

// batchRig is a work of the protocol of version 8 whose cooperator delegated p1 (role dev) and p2 (role qa) in one step; both roles
// hold the same check of the batch and dev also a check of its result.
type batchRig struct {
	tools   *memTools
	store   *memStore
	records *memBatchRecords
	tree    *fakeTree
	exec    *batchExec
	checks  *BatchChecks
}

func newBatchRig(t *testing.T, handoff bool) *batchRig {
	t.Helper()
	ctx := context.Background()
	tools := newMemTools()
	integration := workrole.Tool{Name: "integration", Purpose: "Run the integration tests.", WhenToUse: "Never by hand.", Command: "make it", ChecksBatch: true}
	unit := workrole.Tool{Name: "unit", Purpose: "Run the unit tests.", WhenToUse: "Before handing in.", Command: "make unit", ChecksResult: true}
	if err := tools.ReplaceRoleTools(ctx, "w1", map[string][]workrole.Tool{"dev": {unit, integration}, "qa": {integration}}); err != nil {
		t.Fatal(err)
	}
	tools.owners["w1"] = "o1"
	store := newMemStore(&memOutbox{})
	store.states["w1"] = work.State{
		Work: work.Work{ID: "w1", OwnerID: "o1", Coop: true, Handoff: handoff, Roles: []work.RoleSpec{{Key: "dev", BatchCheck: true}, {Key: "qa", BatchCheck: true}}, Participants: []work.Participant{
			{ID: "coop", Kind: work.ParticipantCooperator}, {ID: "alice", Roles: []string{"dev"}}, {ID: "bob", Roles: []string{"qa"}},
		}},
		Items: []work.Item{
			{ID: "k1", WorkID: "w1", AssigneeID: "coop", State: work.ItemWaiting, Revision: 2},
			{ID: "p1", WorkID: "w1", ParentID: "k1", AssigneeID: "alice", Role: "dev", State: work.ItemSubmitted, AcceptedSeq: 5, Revision: 3},
			{ID: "p2", WorkID: "w1", ParentID: "k1", AssigneeID: "bob", Role: "qa", State: work.ItemSubmitted, AcceptedSeq: 7, Revision: 3},
		},
		NextSeq: 20,
	}
	tree := &fakeTree{digest: strings.Repeat("a", 64), witness: "w0"}
	exec := &batchExec{tree: tree, answer: ToolRun{ExitCode: 1, Output: "FAIL integration: 2 of 9"}}
	records := &memBatchRecords{}
	return &batchRig{
		tools: tools, store: store, records: records, tree: tree, exec: exec,
		checks: NewBatchChecks(store, tools, records, batchFolders{}, exec, tree, noDecisionClock{}, "/home"),
	}
}

// pass runs one pass of the checks of the work.
func (r *batchRig) pass(t *testing.T) int {
	t.Helper()
	n, err := r.checks.Execute(context.Background(), "w1")
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// last returns the newest record and the newest signal of the work.
func (r *batchRig) last(t *testing.T) (workstate.BatchCheck, work.Signal) {
	t.Helper()
	if len(r.records.recs) == 0 {
		t.Fatal("no run of the checks was kept")
	}
	sigs := r.store.states["w1"].Signals
	if len(sigs) == 0 {
		t.Fatal("no signal was raised")
	}
	return r.records.recs[len(r.records.recs)-1], sigs[len(sigs)-1]
}

// TestTheChecksOfABatchRunOncePerVersion is T21 and T22 (IMPL-072 A7.1, A7.5): when both parts of a batch passed, its check runs once
// for the batch, although two roles hold it, and the check of the result of a role does not run again; the failure is kept with the
// version, reaches the cooperator and says the batch is not ready for acceptance; the same version is not checked again; a changed
// tree makes the old outcome stale and the new version is checked anew, and the new outcome is never the old one.
func TestTheChecksOfABatchRunOncePerVersion(t *testing.T) {
	r := newBatchRig(t, true)
	if n := r.pass(t); n != 1 || r.exec.runs != 1 {
		t.Fatalf("checked %d batches with %d runs", n, r.exec.runs)
	}
	rec, sig := r.last(t)
	if rec.State != work.BatchFailed || rec.Digest != r.tree.digest || len(rec.Tools) != 1 || rec.Tools[0].Tool != "integration" || rec.BatchID != "k1@4" {
		t.Fatalf("record = %+v", rec)
	}
	if ev := strings.Join(rec.Evidence, "\n"); !strings.Contains(ev, "FAILED (exit 1)") || !strings.Contains(ev, "2 of 9") || !strings.Contains(ev, "not ready for acceptance") {
		t.Fatalf("evidence:\n%s", ev)
	}
	if sig.Kind != work.SignalBatchChecked || sig.To != "coop" || !strings.HasPrefix(sig.Detail, "failed on version aaaaaaaaaaaa") || !strings.Contains(sig.Detail, "integration (role dev) failed (exit 1)") {
		t.Fatalf("signal = %+v", sig)
	}
	if n := r.pass(t); n != 0 || r.exec.runs != 1 {
		t.Fatalf("the same version was checked again: %d batches, %d runs", n, r.exec.runs)
	}

	r.tree.digest = strings.Repeat("b", 64)
	r.exec.answer = ToolRun{ExitCode: 0}
	if n := r.pass(t); n != 1 || r.exec.runs != 2 {
		t.Fatalf("the new version: %d batches, %d runs", n, r.exec.runs)
	}
	if len(r.records.recs) != 2 || r.records.recs[0].State != work.BatchStale || r.records.recs[0].Digest != strings.Repeat("a", 64) {
		t.Fatalf("the old outcome = %+v", r.records.recs[0])
	}
	rec, sig = r.last(t)
	if rec.State != work.BatchPassed || rec.Digest != r.tree.digest || !strings.HasPrefix(sig.Detail, "passed on version bbbbbbbbbbbb") {
		t.Fatalf("new record %+v, signal %+v", rec, sig)
	}
	stale := 0
	for _, g := range r.store.states["w1"].Signals {
		if g.Kind == work.SignalBatchChecked && strings.HasPrefix(g.Detail, "stale on version aaaaaaaaaaaa") {
			stale++
		}
	}
	if stale != 1 {
		t.Fatalf("the stale outcome was told %d times", stale)
	}
}

// TestATreeThatChangesDuringTheChecksGivesNoOutcome is T18 (IMPL-072 A6.3): the tree changed while the check ran, so its pass is bound
// to no version and is recorded as stale; the next pass checks the version the tree has now.
func TestATreeThatChangesDuringTheChecksGivesNoOutcome(t *testing.T) {
	r := newBatchRig(t, true)
	r.exec.answer, r.exec.during = ToolRun{ExitCode: 0}, strings.Repeat("c", 64)
	r.pass(t)
	rec, sig := r.last(t)
	if rec.State != work.BatchStale || !strings.Contains(strings.Join(rec.Evidence, " "), "was written while the checks of the batch ran") || !strings.HasPrefix(sig.Detail, "stale") {
		t.Fatalf("record %+v, signal %+v", rec, sig)
	}
	r.exec.during = ""
	if n := r.pass(t); n != 1 || r.exec.runs != 2 || r.records.recs[len(r.records.recs)-1].State != work.BatchPassed {
		t.Fatalf("the version after the change: %d batches, %d runs, %+v", n, r.exec.runs, r.records.recs)
	}
}

// TestACheckWhoseProcessesCannotBeStoppedIsNoSuccess is the runtime half of T17 and T20 (IMPL-072 A6.6): a check that exited 0 but
// left processes the computer could not stop fails the batch, and the evidence says so.
func TestACheckWhoseProcessesCannotBeStoppedIsNoSuccess(t *testing.T) {
	r := newBatchRig(t, true)
	r.exec.answer = ToolRun{ExitCode: 0, Leftover: true, StopFailed: true}
	r.pass(t)
	rec, sig := r.last(t)
	if rec.State != work.BatchFailed || !rec.Tools[0].StopFailed || !strings.Contains(strings.Join(rec.Evidence, " "), "could not be stopped") ||
		!strings.Contains(sig.Detail, "left processes that could not be stopped") {
		t.Fatalf("record %+v, signal %+v", rec, sig)
	}
}

// TestARunARestartFoundIsNotRunAndTouchesNoProcess is the recovery half of T20 (IMPL-072 A6.6): a run the computer did not finish
// is found by its record after a restart and recorded as not run with stop_unproven (nothing proves which processes were its own, so
// none is stopped), the cooperator is told once, and the batch is NOT run again while the stop is unproven: the old processes may
// still work in the same folder. The batch waits (the mark is not_run with the reason), until every group the run started is absent
// (kill(-pgid, 0) = ESRCH); then, and only then, the version is checked anew.
func TestARunARestartFoundIsNotRunAndTouchesNoProcess(t *testing.T) {
	r := newBatchRig(t, true)
	r.records.recs = []workstate.BatchCheck{{
		WorkID: "w1", BatchID: "k1@4", ParentItemID: "k1", Parts: []string{"p1", "p2"}, Digest: strings.Repeat("a", 64), State: workstate.BatchRunning, StartedAtMs: 1,
		Groups: []workstate.BatchGroup{{Pgid: 777, StartedAtMs: 1}},
	}}
	r.exec.answer = ToolRun{ExitCode: 0}
	told := func() int {
		n := 0
		for _, g := range r.store.states["w1"].Signals {
			if g.Kind == work.SignalBatchChecked && strings.HasPrefix(g.Detail, "not_run") && strings.Contains(g.Detail, "stop_unproven") && strings.Contains(g.Detail, "waiting for proof") {
				n++
			}
		}
		return n
	}
	r.pass(t)
	if told() != 1 {
		t.Fatalf("the cooperator was told %d times of the interrupted run", told())
	}
	for range 3 {
		if n := r.pass(t); n != 0 || r.exec.runs != 0 {
			t.Fatalf("a batch whose earlier run is not proven stopped ran again: %d batches, %d runs", n, r.exec.runs)
		}
	}
	if told() != 1 {
		t.Fatalf("the waiting was told %d times, want once", told())
	}
	if m := r.markOf(t); m.Outcome != work.BatchNotRun || !strings.Contains(m.Detail, "waiting for proof") {
		t.Fatalf("the visible state of the batch is %+v", m)
	}
	if rec := r.records.recs[0]; !rec.StopUnproven || rec.StopProvenAtMs != 0 {
		t.Fatalf("the interrupted run = %+v", rec)
	}
	// The group is gone: the stop is proven and the version is checked anew.
	r.exec.gone = map[int]bool{777: true}
	if n := r.pass(t); n != 1 || r.exec.runs != 1 {
		t.Fatalf("after the proof: %d batches, %d runs", n, r.exec.runs)
	}
	if rec, _ := r.last(t); rec.State != work.BatchPassed || r.records.recs[0].StopProvenAtMs == 0 {
		t.Fatalf("after the proof: %+v, the old run %+v", rec, r.records.recs[0])
	}
}

// TestARunWithNoGroupKeptOrNoWayToLookForOneWaitsForTheOwner (IMPL-072 A6.6): when the identity of what a run started cannot be
// proven (no group was kept, or the executor cannot look for a group), the batch is not run, however long it waits; the owner's refusal
// of its checks, which runs no program, is still recorded.
func TestARunWithNoGroupKeptOrNoWayToLookForOneWaitsForTheOwner(t *testing.T) {
	for name, groups := range map[string][]workstate.BatchGroup{"no group kept": nil, "no way to look": {{Pgid: 9, StartedAtMs: 1}}} {
		r := newBatchRig(t, true)
		r.records.recs = []workstate.BatchCheck{{
			WorkID: "w1", BatchID: "k1@4", ParentItemID: "k1", Parts: []string{"p1", "p2"}, Digest: strings.Repeat("a", 64), State: workstate.BatchRunning, StartedAtMs: 1, Groups: groups,
		}}
		r.exec.answer, r.exec.gone = ToolRun{ExitCode: 0}, map[int]bool{9: true}
		if name == "no way to look" {
			r.checks = NewBatchChecks(r.store, r.tools, r.records, batchFolders{}, runOnly{r.exec}, r.tree, noDecisionClock{}, "/home")
		}
		for range 3 {
			r.pass(t)
		}
		if r.exec.runs != 0 {
			t.Fatalf("%s: the batch ran %d times", name, r.exec.runs)
		}
		integration := workrole.Tool{Name: "integration", Purpose: "Run the integration tests.", WhenToUse: "Never by hand.", Command: "make it", ChecksBatch: true}
		if err := r.tools.DecideTool(context.Background(), "o1", integration.Fingerprint(), false, 1); err != nil {
			t.Fatal(err)
		}
		r.pass(t)
		if m := r.markOf(t); m.Outcome != work.BatchRefused || r.exec.runs != 0 {
			t.Fatalf("%s: the refusal of the owner gave %+v (%d runs)", name, m, r.exec.runs)
		}
	}
}

// runOnly is an executor that can run a tool but cannot look for a process group.
type runOnly struct{ e *batchExec }

// Run runs the tool.
func (r runOnly) Run(ctx context.Context, dir string, tool workrole.Tool, values map[string]string, timeout time.Duration) (ToolRun, error) {
	return r.e.Run(ctx, dir, tool, values, timeout)
}

// TestAWorkBeforeTheProtocolOrWithoutABatchCheckIsLeftAlone keeps the older works as they were: without work_handoff_v1, or without
// a check of the batch among the tools of the roles of the parts, nothing runs and nothing is journalled.
func TestAWorkBeforeTheProtocolOrWithoutABatchCheckIsLeftAlone(t *testing.T) {
	r := newBatchRig(t, false)
	if n := r.pass(t); n != 0 || r.exec.runs != 0 || len(r.records.recs) != 0 {
		t.Fatalf("a work without the protocol: %d batches, %d runs", n, r.exec.runs)
	}
	r = newBatchRig(t, true)
	st := r.store.states["w1"]
	st.Items[1].Role, st.Items[2].Role = "writer", "writer"
	r.store.states["w1"] = st
	if n := r.pass(t); n != 0 || r.exec.runs != 0 || len(r.records.recs) != 0 {
		t.Fatalf("a batch without a check: %d batches, %d runs", n, r.exec.runs)
	}
}

// TestATreeWrittenBackDuringTheChecksIsNoVersion is T18 (IMPL-072 A6.3): the check wrote the tree and put the bytes back (A→B→A), so
// the version is the same but the witness moved; the pass is no pass of A. A check that writes the tree each time is run at most
// MaxBatchRuns times in the window, not forever.
func TestATreeWrittenBackDuringTheChecksIsNoVersion(t *testing.T) {
	r := newBatchRig(t, true)
	r.exec.answer, r.exec.writes = ToolRun{ExitCode: 0}, true
	r.pass(t)
	rec, _ := r.last(t)
	if rec.State != work.BatchStale || rec.Digest != r.tree.digest {
		t.Fatalf("A→B→A during the checks gave %+v", rec)
	}
	for range 5 {
		r.pass(t)
	}
	if r.exec.runs != MaxBatchRuns {
		t.Fatalf("a check that writes the tree ran %d times, want %d", r.exec.runs, MaxBatchRuns)
	}
}

// TestAnAllowanceOfTheOwnerChecksTheBatchAgain (IMPL-072 A7): a check the owner refused does not run and the batch is not checked;
// once the owner allows it, the same version is checked again, because the decision is part of the key of the run.
func TestAnAllowanceOfTheOwnerChecksTheBatchAgain(t *testing.T) {
	r := newBatchRig(t, true)
	integration := workrole.Tool{Name: "integration", Purpose: "Run the integration tests.", WhenToUse: "Never by hand.", Command: "make it", ChecksBatch: true}
	ctx := context.Background()
	if err := r.tools.DecideTool(ctx, "o1", integration.Fingerprint(), false, 1); err != nil {
		t.Fatal(err)
	}
	r.pass(t)
	rec, sig := r.last(t)
	if rec.State != work.BatchRefused || r.exec.runs != 0 || !strings.Contains(sig.Detail, "NOT CHECKED") {
		t.Fatalf("refused: record %+v, signal %+v, runs %d", rec, sig, r.exec.runs)
	}
	if err := r.tools.DecideTool(ctx, "o1", integration.Fingerprint(), true, 2); err != nil {
		t.Fatal(err)
	}
	r.exec.answer = ToolRun{ExitCode: 0}
	if n := r.pass(t); n != 1 || r.exec.runs != 1 {
		t.Fatalf("after the allowance: %d batches, %d runs", n, r.exec.runs)
	}
	if rec, _ := r.last(t); rec.State != work.BatchPassed {
		t.Fatalf("after the allowance: %+v", rec)
	}
}

// TestAnOutcomeKeptButNotJournalledIsDelivered (IMPL-072 A6.4): the computer kept the outcome and stopped before the journal had it;
// the next pass journals it and tells the cooperator.
func TestAnOutcomeKeptButNotJournalledIsDelivered(t *testing.T) {
	r := newBatchRig(t, true)
	r.records.recs = []workstate.BatchCheck{{
		WorkID: "w1", BatchID: "k1@4", ParentItemID: "k1", Parts: []string{"p1", "p2"}, Digest: r.tree.digest,
		State: work.BatchFailed, Summary: "integration (role dev) failed (exit 1)", StartedAtMs: 1, DoneAtMs: 2,
	}}
	r.pass(t)
	found := false
	for _, g := range r.store.states["w1"].Signals {
		found = found || (g.Kind == work.SignalBatchChecked && strings.HasPrefix(g.Detail, "failed on version aaaaaaaaaaaa: integration (role dev) failed"))
	}
	if !found || !r.records.recs[0].Journalled {
		t.Fatalf("the kept outcome was not delivered: %+v", r.records.recs[0])
	}
}

// decisionErrTools fails the reading of the owner's decision from the given call on.
type decisionErrTools struct {
	*memTools
	calls, failFrom int
}

// ToolDecision fails once the calls reach failFrom.
func (d *decisionErrTools) ToolDecision(_ context.Context, ownerID, digest string) (string, error) {
	d.calls++
	if d.failFrom > 0 && d.calls >= d.failFrom {
		return "", errors.New("the store of the decisions is gone")
	}
	return d.localDecision(ownerID, digest), nil
}

// markOf returns the mark of the batch k1@4 in the state of the work.
func (r *batchRig) markOf(t *testing.T) work.BatchMark {
	t.Helper()
	for _, m := range r.store.states["w1"].BatchMarks {
		if m.BatchID == "k1@4" {
			return m
		}
	}
	t.Fatal("the batch has no mark")
	return work.BatchMark{}
}

// TestAFailureAfterTheOwnersDecisionsIsJournalledAgain is the journal half of A7.1: on one version, a failure, a refusal of the owner,
// an allowance and a second failure are four outcomes of four runs, each journalled under its own command, so the mark ends failed and
// the acceptance stays closed; the receipt of the first failure never answers the second.
func TestAFailureAfterTheOwnersDecisionsIsJournalledAgain(t *testing.T) {
	r := newBatchRig(t, true)
	integration := workrole.Tool{Name: "integration", Purpose: "Run the integration tests.", WhenToUse: "Never by hand.", Command: "make it", ChecksBatch: true}
	ctx := context.Background()
	r.pass(t)
	if m := r.markOf(t); m.Outcome != work.BatchFailed {
		t.Fatalf("first: %+v", m)
	}
	if err := r.tools.DecideTool(ctx, "o1", integration.Fingerprint(), false, 1); err != nil {
		t.Fatal(err)
	}
	r.pass(t)
	if m := r.markOf(t); m.Outcome != work.BatchRefused {
		t.Fatalf("after the refusal: %+v", m)
	}
	if err := r.tools.DecideTool(ctx, "o1", integration.Fingerprint(), true, 2); err != nil {
		t.Fatal(err)
	}
	r.pass(t)
	if m := r.markOf(t); m.Outcome != work.BatchFailed || r.exec.runs != 2 {
		t.Fatalf("a failure after the allowance left the mark %+v (%d runs)", m, r.exec.runs)
	}
	runs := map[int64]bool{}
	for _, rec := range r.records.recs {
		runs[rec.Run] = true
	}
	if len(r.records.recs) != 3 || len(runs) != 3 {
		t.Fatalf("each run has a record of its own: %+v", r.records.recs)
	}
}

// TestANotRunIsTriedAgainWithinTheBound (IMPL-072 A7.1): a check that could not start leaves the batch not run, and the next pass
// tries again, at most MaxBatchRuns times in the window, also when a new process of the work core counts the runs after a restart;
// once the program is back the batch passes.
func TestANotRunIsTriedAgainWithinTheBound(t *testing.T) {
	r := newBatchRig(t, true)
	r.exec.startErr = errors.New("make: not found")
	r.pass(t)
	if rec, _ := r.last(t); rec.State != work.BatchNotRun {
		t.Fatalf("a check that could not start: %+v", rec)
	}
	r.pass(t)
	if r.exec.runs != 2 {
		t.Fatalf("a not run batch was not tried again: %d runs", r.exec.runs)
	}
	// A restart: the bound is counted from the records, not from the memory of the process.
	r.checks = NewBatchChecks(r.store, r.tools, r.records, batchFolders{}, r.exec, r.tree, noDecisionClock{}, "/home")
	for range 3 {
		r.pass(t)
	}
	if r.exec.runs != MaxBatchRuns {
		t.Fatalf("the runs after a restart: %d, want %d", r.exec.runs, MaxBatchRuns)
	}
	r.records.recs = nil // the window passed
	r.exec.startErr, r.exec.answer = nil, ToolRun{ExitCode: 0}
	r.pass(t)
	if m := r.markOf(t); m.Outcome != work.BatchPassed {
		t.Fatalf("the program came back: %+v", m)
	}
}

// TestAnUnreadableDecisionIsNoRefusal (IMPL-072 A7.1): when the owner's decision on a check cannot be read at the run, the check is
// not run and the batch is not checked, but this is no refusal of the owner that would let the acceptance go on.
func TestAnUnreadableDecisionIsNoRefusal(t *testing.T) {
	r := newBatchRig(t, true)
	tools := &decisionErrTools{memTools: r.tools, failFrom: 3} // The planning pass checks both roles that hold the tool.
	r.checks = NewBatchChecks(r.store, tools, r.records, batchFolders{}, r.exec, r.tree, noDecisionClock{}, "/home")
	r.pass(t)
	if m := r.markOf(t); m.Outcome != work.BatchNotRun || r.exec.runs != 0 {
		t.Fatalf("an unreadable decision gave %+v (%d runs)", m, r.exec.runs)
	}
}

// TestAnUnprovenStopIsNoPass (IMPL-072 A6.6): a check that exited 0 but whose processes could not be proven stopped is no pass.
func TestAnUnprovenStopIsNoPass(t *testing.T) {
	r := newBatchRig(t, true)
	r.exec.answer = ToolRun{ExitCode: 0, StopUnproven: true}
	r.pass(t)
	rec, _ := r.last(t)
	if rec.State != work.BatchNotRun || !strings.Contains(strings.Join(rec.Evidence, " "), "not counted as passed") {
		t.Fatalf("an unproven stop: %+v", rec)
	}
	// The group the run started was kept at its start, and the batch is not run again, whatever the tree does, until it is proven absent.
	if !rec.StopUnproven || rec.StopProvenAtMs != 0 || len(rec.Groups) != 1 || rec.Groups[0].Pgid != 4242 {
		t.Fatalf("the run did not keep its group or its unproven stop: %+v", rec)
	}
	r.tree.digest = strings.Repeat("e", 64)
	for range 2 {
		r.pass(t)
	}
	if r.exec.runs != 1 {
		t.Fatalf("a batch whose stop is unproven ran again: %d runs", r.exec.runs)
	}
	r.exec.gone = map[int]bool{4242: true}
	r.exec.answer = ToolRun{ExitCode: 0}
	if n := r.pass(t); n != 1 || r.exec.runs != 2 {
		t.Fatalf("after the proof: %d batches, %d runs", n, r.exec.runs)
	}
	if rec, _ := r.last(t); rec.State != work.BatchPassed {
		t.Fatalf("after the proof: %+v", rec)
	}
}

// loadErrStore fails every read of a work.
type loadErrStore struct{ *memStore }

// Load fails.
func (loadErrStore) Load(context.Context, string) (work.State, error) {
	return work.State{}, errors.New("the store is busy")
}

// TestTheAcceptanceReadsTheTreeFailClosed (IMPL-072 A7.5): a report of a work with a batch with checks carries the version the tree
// has now, which the domain compares with the mark inside the transaction; a work that cannot be read has its tree read all the same,
// and only a work read without such a batch skips it.
func TestTheAcceptanceReadsTheTreeFailClosed(t *testing.T) {
	r := newBatchRig(t, true)
	ctx := context.Background()
	r.tree.digest = strings.Repeat("d", 64)
	if digest, fixed := r.checks.AcceptanceTree(ctx, "w1", ""); !fixed || digest != r.tree.digest {
		t.Fatalf("a work with a batch with checks: %q, %v", digest, fixed)
	}
	blind := NewBatchChecks(loadErrStore{r.store}, r.tools, r.records, batchFolders{}, r.exec, r.tree, noDecisionClock{}, "/home")
	if digest, fixed := blind.AcceptanceTree(ctx, "w1", ""); !fixed || digest != r.tree.digest {
		t.Fatalf("a work that cannot be read: %q, %v", digest, fixed)
	}
	plain := newBatchRig(t, false)
	if _, fixed := plain.checks.AcceptanceTree(ctx, "w1", ""); fixed {
		t.Fatal("a work without checks of a batch read the tree")
	}
}

// TestARefusalOfTheOwnerIsNotBound (IMPL-072 A7.1): after MaxBatchRuns runs that could not run, a refusal of the owner is recorded at
// once, because it runs no program, so the reviews it holds are opened without waiting for the window.
func TestARefusalOfTheOwnerIsNotBound(t *testing.T) {
	r := newBatchRig(t, true)
	r.exec.startErr = errors.New("make: not found")
	for range MaxBatchRuns + 1 {
		r.pass(t)
	}
	if r.exec.runs != MaxBatchRuns {
		t.Fatalf("%d runs, want %d", r.exec.runs, MaxBatchRuns)
	}
	integration := workrole.Tool{Name: "integration", Purpose: "Run the integration tests.", WhenToUse: "Never by hand.", Command: "make it", ChecksBatch: true}
	if err := r.tools.DecideTool(context.Background(), "o1", integration.Fingerprint(), false, 1); err != nil {
		t.Fatal(err)
	}
	r.pass(t)
	if m := r.markOf(t); m.Outcome != work.BatchRefused || r.exec.runs != MaxBatchRuns {
		t.Fatalf("a refusal after the bound: %+v, %d runs", m, r.exec.runs)
	}
}

// TestAHandInOnTheCheckedVersionOpensTheHeldReviews (IMPL-072 A7.1, A7.5): a result handed in after the pass, on the same version and
// with the same checks, reuses the outcome: the pass is journalled again for it, under a command of its own, and runs nothing.
func TestAHandInOnTheCheckedVersionOpensTheHeldReviews(t *testing.T) {
	r := newBatchRig(t, true)
	r.exec.answer = ToolRun{ExitCode: 0}
	r.pass(t)
	seq := r.markOf(t).Seq
	st := r.store.states["w1"]
	st.Items[1].ReviewHeld = "r-late"
	r.store.states["w1"] = st
	r.pass(t)
	if m := r.markOf(t); m.Outcome != work.BatchPassed || m.Seq == seq || r.exec.runs != 1 {
		t.Fatalf("the held review: mark %+v, %d runs", m, r.exec.runs)
	}
}

// twoCheckRig is a rig whose batch holds two checks: integration (both roles) and e2e (role qa).
func twoCheckRig(t *testing.T) *batchRig {
	t.Helper()
	r := newBatchRig(t, true)
	integration := workrole.Tool{Name: "integration", Purpose: "Run the integration tests.", WhenToUse: "Never by hand.", Command: "make it", ChecksBatch: true}
	unit := workrole.Tool{Name: "unit", Purpose: "Run the unit tests.", WhenToUse: "Before handing in.", Command: "make unit", ChecksResult: true}
	e2e := workrole.Tool{Name: "e2e", Purpose: "Run the browser tests.", WhenToUse: "Never by hand.", Command: "make e2e", ChecksBatch: true}
	if err := r.tools.ReplaceRoleTools(context.Background(), "w1", map[string][]workrole.Tool{"dev": {unit, integration}, "qa": {integration, e2e}}); err != nil {
		t.Fatal(err)
	}
	return r
}

// TestNoCheckStartsBesideAnUnprovenStopOfTheOneBefore (IMPL-072 A6.6): when a check of the run could not be proven stopped (or could
// not be stopped), the checks after it in the same run are not started: the run is not_run (or failed) with the reason, the batch
// waits for the proof of the stop, and the next pass does not run it either.
func TestNoCheckStartsBesideAnUnprovenStopOfTheOneBefore(t *testing.T) {
	for name, first := range map[string]ToolRun{
		"unproven": {ExitCode: 0, StopUnproven: true},
		"failed":   {ExitCode: 0, Leftover: true, StopFailed: true},
	} {
		r := twoCheckRig(t)
		r.exec.answers = []ToolRun{first, {ExitCode: 0}}
		r.pass(t)
		rec, _ := r.last(t)
		want := work.BatchNotRun
		if name == "failed" {
			want = work.BatchFailed
		}
		if r.exec.runs != 1 || rec.State != want || len(rec.Tools) != 2 || rec.Tools[1].Outcome != work.BatchNotRun || !rec.StopUnproven ||
			!strings.Contains(strings.Join(rec.Evidence, " "), "was not started: the stop of integration is not proven") {
			t.Fatalf("%s: runs %d, record %+v", name, r.exec.runs, rec)
		}
		if m := r.markOf(t); !strings.Contains(m.Detail, "waiting for proof") {
			t.Fatalf("%s: the batch does not say it waits: %+v", name, m)
		}
		r.pass(t)
		if r.exec.runs != 1 {
			t.Fatalf("%s: the batch ran again before the proof: %d runs", name, r.exec.runs)
		}
	}
}

// TestTheRecordSaysAProgramIsBeingStartedBeforeItStarts (IMPL-072 A6.6): the run keeps "tool N is being started" before the program
// starts and its group after; a record found with the first set after a crash may have a process nobody knows, so the groups it names,
// even all absent, prove nothing and the batch waits for the owner.
func TestTheRecordSaysAProgramIsBeingStartedBeforeItStarts(t *testing.T) {
	r := twoCheckRig(t)
	r.exec.answer = ToolRun{ExitCode: 0}
	var before []workstate.BatchCheck
	r.exec.onStart = func() { before = append(before, r.records.recs[len(r.records.recs)-1]) }
	r.pass(t)
	if len(before) != 2 || before[0].LaunchingTool != 1 || len(before[0].Groups) != 0 || before[1].LaunchingTool != 2 || len(before[1].Groups) != 1 {
		t.Fatalf("the records at the start of each program: %+v", before)
	}
	if rec, _ := r.last(t); rec.LaunchingTool != 0 || len(rec.Groups) != 2 || rec.State != work.BatchPassed {
		t.Fatalf("the finished run: %+v", rec)
	}

	// The first program ended, the second was being started and the computer stopped: only the first group is kept, and it is absent.
	r = twoCheckRig(t)
	r.records.recs = []workstate.BatchCheck{{
		WorkID: "w1", BatchID: "k1@4", ParentItemID: "k1", Parts: []string{"p1", "p2"}, Digest: strings.Repeat("a", 64), State: workstate.BatchRunning, StartedAtMs: 1,
		Groups: []workstate.BatchGroup{{Pgid: 11, StartedAtMs: 1}}, LaunchingTool: 2,
	}}
	r.exec.answer, r.exec.gone = ToolRun{ExitCode: 0}, map[int]bool{11: true}
	for range 3 {
		r.pass(t)
	}
	if rec := r.records.recs[0]; r.exec.runs != 0 || !rec.StopUnproven || rec.StopProvenAtMs != 0 || rec.LaunchingTool != 2 {
		t.Fatalf("a run with a program being started was proven stopped: %d runs, %+v", r.exec.runs, rec)
	}
}

// TestAGroupThatCannotBeKeptStopsTheProgramAndLeavesTheRecordUnfinished (IMPL-072 A6.6): when the store refuses the group of a program,
// the executor is told to stop it at once, no other program starts, the record keeps "being started", and the batch waits for the owner
// afterwards, whatever groups are absent.
func TestAGroupThatCannotBeKeptStopsTheProgramAndLeavesTheRecordUnfinished(t *testing.T) {
	r := twoCheckRig(t)
	r.exec.answer = ToolRun{ExitCode: 0}
	r.records.failPut = func(c workstate.BatchCheck) bool { return c.State == workstate.BatchRunning && len(c.Groups) > 0 }
	if _, err := r.checks.Execute(context.Background(), "w1"); err == nil {
		t.Fatal("a group that could not be kept was no error")
	}
	if r.exec.runs != 1 {
		t.Fatalf("a program was started beside the one whose group was lost: %d runs", r.exec.runs)
	}
	r.records.failPut = nil
	r.exec.gone = map[int]bool{4242: true}
	for range 3 {
		r.pass(t)
	}
	if rec := r.records.recs[0]; r.exec.runs != 1 || !rec.StopUnproven || rec.StopProvenAtMs != 0 || rec.LaunchingTool != 1 {
		t.Fatalf("after the lost group: %d runs, %+v", r.exec.runs, rec)
	}
}
