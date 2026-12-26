package workruntime

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// memMemo keeps the creation memo in memory with the rules of the SQLite store.
type memMemo struct {
	mu    sync.Mutex
	memos map[string]ports.CreationMemo
}

func newMemMemo() *memMemo { return &memMemo{memos: map[string]ports.CreationMemo{}} }

// CreationMemo returns the memo of the work.
func (m *memMemo) CreationMemo(_ context.Context, workID string) (ports.CreationMemo, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	memo, ok := m.memos[workID]
	return memo, ok, nil
}

// BeginCreation replaces the memo of an older attempt only.
func (m *memMemo) BeginCreation(_ context.Context, workID string, attempt int64, revision string, direct bool) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if old, ok := m.memos[workID]; ok && old.Attempt >= attempt {
		return false, nil
	}
	m.memos[workID] = ports.CreationMemo{Attempt: attempt, Revision: revision, State: ports.CreationOpen, Direct: direct}
	return true, nil
}

// AbandonCreation closes the open attempt.
func (m *memMemo) AbandonCreation(_ context.Context, workID string, attempt int64) error {
	return m.closeOpen(workID, attempt, ports.CreationAbandoned)
}

// RegisteredCreation confirms the matching attempt after registration or rebind.
func (m *memMemo) RegisteredCreation(_ context.Context, workID string, attempt int64) error {
	return m.closeOpen(workID, attempt, ports.CreationRegistered)
}

func (m *memMemo) closeOpen(workID string, attempt int64, state string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if memo, ok := m.memos[workID]; ok && memo.Attempt == attempt && (memo.State == ports.CreationOpen || (state == ports.CreationRegistered && memo.State == ports.CreationAbandoned)) {
		memo.State = state
		m.memos[workID] = memo
	}
	return nil
}

// failure is one report of a failed creation.
type failure struct {
	workID  string
	attempt int64
	code    string
}

// fakeReporter records the failures reported to Core.
type fakeReporter struct {
	mu       sync.Mutex
	failures []failure
	err      error
}

// FailCreation records the report, or returns the configured error.
func (f *fakeReporter) FailCreation(_ context.Context, workID string, attempt int64, code string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.failures = append(f.failures, failure{workID, attempt, code})
	return nil
}

// fakeCheck answers the check of the computer with a fixed code.
type fakeCheck struct {
	code string
	err  error
}

// CheckCreation returns the configured answer.
func (f *fakeCheck) CheckCreation(context.Context, workbridgev1.AssemblyResponse, ports.HostCapabilities) (string, error) {
	return f.code, f.err
}

// scriptRegistrar answers the registrations with the queued errors, then confirms.
type scriptRegistrar struct {
	mu    sync.Mutex
	errs  []error
	calls []work.Work
}

// Register returns the next queued error, or nil.
func (s *scriptRegistrar) Register(_ context.Context, w work.Work) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, w)
	if len(s.errs) == 0 {
		return nil
	}
	err := s.errs[0]
	s.errs = s.errs[1:]
	return err
}

// chatAssembly is an assembly whose roles use no folder.
func chatAssembly() workbridgev1.AssemblyResponse {
	return workbridgev1.AssemblyResponse{
		Header: wire.V1(), RepresentativeID: "lead",
		Participants: []workbridgev1.AssemblyParticipant{{ParticipantID: "lead", AgentID: "agent-l", Roles: []string{"coordinator"}, DefaultRole: "coordinator"}},
		Roles:        []workbridgev1.AssemblyRole{{Key: "coordinator", Workspace: workbridgev1.WorkspaceNone, Duty: true}},
	}
}

// creationRig is one computer: a store, a memo, the assembly source, the registrar over a scripted Core and the creation.
type creationRig struct {
	*rig
	src      *fakeAssemblies
	folders  *memFolders
	fr       folderRig
	memo     *memMemo
	reporter *fakeReporter
	check    *fakeCheck
	core     *scriptRegistrar
	creation *CreationRegistrar
	proc     *ProcessCreation
}

// newCreationRig builds a computer over the assembly resp. Its delivery registers through the creation registrar.
func newCreationRig(t *testing.T, resp workbridgev1.AssemblyResponse) *creationRig {
	t.Helper()
	uc, r, src, folders, fr := assemblyRig(t, resp)
	c := &creationRig{rig: r, src: src, folders: folders, fr: fr, memo: newMemMemo(), reporter: &fakeReporter{}, check: &fakeCheck{}, core: &scriptRegistrar{}}
	c.creation = NewCreationRegistrar(c.core, c.memo, c.memo)
	c.deliver = NewDeliver(r.st, r.box, c.creation, r.exec, r.results)
	create := NewCreateFromRevision(src, uc, folders, c.check)
	c.proc = NewProcessCreation(c.memo, c.memo, r.st, create, c.creation, c.reporter)
	return c
}

// creation returns the creation attempt n of the test work.
func creationAttempt(n int64) ports.WorkCreation {
	return ports.WorkCreation{WorkID: testWorkID, Attempt: n, AssemblyRevisionID: "asm-1", ContainerID: "container-1"}
}

// run processes a creation and fails the test on an error.
func (c *creationRig) run(t *testing.T, cr ports.WorkCreation) CreationResult {
	t.Helper()
	res, err := c.proc.Execute(context.Background(), cr, "owner")
	if err != nil {
		t.Fatalf("process creation: %v", err)
	}
	return res
}

// deliverAll delivers the outbox and fails the test on an error of the outbox itself.
func (c *creationRig) deliverAll(t *testing.T) DeliverResult {
	t.Helper()
	res, err := c.deliver.Execute(context.Background())
	if err != nil {
		t.Fatalf("deliver: %v", err)
	}
	return res
}

// TestCreationBuildsRegistersAndMarksTheAttempt checks the success path: the work is built from the revision with the
// folder the owner chose, its registration reaches Core through the outbox, and the memo ends registered.
func TestCreationBuildsRegistersAndMarksTheAttempt(t *testing.T) {
	c := newCreationRig(t, developmentAssembly())
	proj := filepath.Join(c.fr.home, "proj")
	if err := c.folders.SetFolder(context.Background(), testWorkID, proj, workbridgev1.WorkspaceWrite); err != nil {
		t.Fatal(err)
	}
	if res := c.run(t, creationAttempt(1)); res.Outcome != CreationBuilt {
		t.Fatalf("outcome = %v, want built", res.Outcome)
	}
	st, ok := c.st.states[testWorkID]
	if !ok || st.Work.ConfigRevision != "asm-1" || st.Work.OwnerID != "owner" || len(st.Work.Participants) != 3 {
		t.Fatalf("built work = %+v (stored %v)", st.Work, ok)
	}
	if c.folders.paths[testWorkID] != proj || c.folders.modes[testWorkID] != workbridgev1.WorkspaceWrite {
		t.Fatalf("folder = %q %q", c.folders.paths[testWorkID], c.folders.modes[testWorkID])
	}
	if memo, _, _ := c.memo.CreationMemo(context.Background(), testWorkID); memo.State != ports.CreationOpen || memo.Attempt != 1 || memo.Direct {
		t.Fatalf("memo before delivery = %+v", memo)
	}
	if res := c.deliverAll(t); res.Acked != 1 || len(res.Failed) != 0 {
		t.Fatalf("delivery = %+v", res)
	}
	if len(c.core.calls) != 1 {
		t.Fatalf("registrations = %d, want one", len(c.core.calls))
	}
	if memo, _, _ := c.memo.CreationMemo(context.Background(), testWorkID); memo.State != ports.CreationRegistered {
		t.Fatalf("memo after delivery = %+v, want registered", memo)
	}
	if len(c.reporter.failures) != 0 {
		t.Fatalf("a successful creation reported %v", c.reporter.failures)
	}
}

// TestCreationRedeliveryBuildsOnce checks that Core's redelivery after the lease is idempotent by the work id: the same
// attempt, before and after its registration, builds nothing twice and registers once.
func TestCreationRedeliveryBuildsOnce(t *testing.T) {
	c := newCreationRig(t, chatAssembly())
	first := c.run(t, creationAttempt(1))
	again := c.run(t, creationAttempt(1))
	if first.Outcome != CreationBuilt || again.Outcome != CreationSkipped {
		t.Fatalf("outcomes = %v, %v; want built then skipped", first.Outcome, again.Outcome)
	}
	if len(c.box.pending) != 1 || c.src.calls != 2 {
		t.Fatalf("outbox = %d, assembly fetches = %d; want one request and the two fetches of one build", len(c.box.pending), c.src.calls)
	}
	c.deliverAll(t)
	if after := c.run(t, creationAttempt(1)); after.Outcome != CreationSkipped || len(c.core.calls) != 1 {
		t.Fatalf("after registration: outcome %v, registrations %d", after.Outcome, len(c.core.calls))
	}
}

// TestCreationFailureCodesLeaveNothingBuilt checks that a creation this computer cannot build is reported to Core with
// its code and leaves no work, no folder and no open memo.
func TestCreationFailureCodesLeaveNothingBuilt(t *testing.T) {
	cases := []struct {
		name  string
		setup func(c *creationRig)
		asm   workbridgev1.AssemblyResponse
		want  string
	}{
		{"folder required", func(*creationRig) {}, developmentAssembly(), workbridgev1.CreationFailWorkspaceRequired},
		{"folder mode is too narrow", func(c *creationRig) {
			_ = c.folders.SetFolder(context.Background(), testWorkID, filepath.Join(c.fr.home, "proj"), workbridgev1.WorkspaceRead)
		}, developmentAssembly(), workbridgev1.CreationFailWorkspaceRequired},
		{"folder refused by the policy", func(c *creationRig) {
			_ = c.folders.SetFolder(context.Background(), testWorkID, c.fr.home, workbridgev1.WorkspaceWrite)
		}, developmentAssembly(), workbridgev1.CreationFailWorkspaceRequired},
		{"capability missing", func(c *creationRig) { c.check.code = workbridgev1.CreationFailCapabilityMissing }, chatAssembly(), workbridgev1.CreationFailCapabilityMissing},
		{"provider login missing", func(c *creationRig) { c.check.code = workbridgev1.CreationFailProviderLogin }, chatAssembly(), workbridgev1.CreationFailProviderLogin},
		{"revision refused by Core", func(c *creationRig) { c.src.err = &workstate.RefusedError{Reason: "not_found"} }, chatAssembly(), workbridgev1.CreationFailAssembly},
		{"revision answered for another", func(c *creationRig) { c.src.resp.Revision = "asm-other" }, chatAssembly(), workbridgev1.CreationFailAssembly},
		{"unknown folder mode", func(*creationRig) {}, withRoleMode(chatAssembly(), "rw"), workbridgev1.CreationFailAssembly},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := newCreationRig(t, tc.asm)
			tc.setup(c)
			res := c.run(t, creationAttempt(1))
			if res.Outcome != CreationFailed || res.Code != tc.want {
				t.Fatalf("result = %+v, want failed with %q", res, tc.want)
			}
			if len(c.reporter.failures) != 1 || c.reporter.failures[0] != (failure{testWorkID, 1, tc.want}) {
				t.Fatalf("reported = %+v", c.reporter.failures)
			}
			if len(c.st.states) != 0 || len(c.box.pending) != 0 {
				t.Fatalf("a refused creation left %d works and %d requests", len(c.st.states), len(c.box.pending))
			}
			if memo, ok, _ := c.memo.CreationMemo(context.Background(), testWorkID); ok && memo.State == ports.CreationOpen {
				t.Fatalf("a failed attempt stays open: %+v", memo)
			}
		})
	}
}

// TestCreationKeepsTheChosenReadMode checks that a read-only selection cannot build an assembly whose role writes.
func TestCreationKeepsTheChosenReadMode(t *testing.T) {
	c := newCreationRig(t, developmentAssembly())
	path := filepath.Join(c.fr.home, "proj")
	if err := c.folders.SetFolder(context.Background(), testWorkID, path, workbridgev1.WorkspaceRead); err != nil {
		t.Fatal(err)
	}
	res := c.run(t, creationAttempt(1))
	if res.Outcome != CreationFailed || res.Code != workbridgev1.CreationFailWorkspaceRequired {
		t.Fatalf("result = %+v, want a retryable refusal because read does not cover write", res)
	}
	if len(c.st.states) != 0 || c.folders.paths[testWorkID] != path || c.folders.modes[testWorkID] != workbridgev1.WorkspaceRead {
		t.Fatalf("refusal changed the work or chosen folder: states=%d path=%q mode=%q", len(c.st.states), c.folders.paths[testWorkID], c.folders.modes[testWorkID])
	}
}

// TestCreationNarrowsAChosenWriteModeToTheAssemblyNeeds checks that registration keeps a read-only assembly read-only.
func TestCreationNarrowsAChosenWriteModeToTheAssemblyNeeds(t *testing.T) {
	asm := developmentAssembly()
	for i := range asm.Roles {
		asm.Roles[i].Workspace = workbridgev1.WorkspaceRead
	}
	c := newCreationRig(t, asm)
	path := filepath.Join(c.fr.home, "proj")
	if err := c.folders.SetFolder(context.Background(), testWorkID, path, workbridgev1.WorkspaceWrite); err != nil {
		t.Fatal(err)
	}
	plan, err := c.proc.create.Prepare(context.Background(), testWorkID, "owner", "asm-1", ports.HostCapabilities{}, workbridgev1.ProjectFolder{}, false)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if err := c.proc.create.Build(context.Background(), plan); err != nil {
		t.Fatalf("build: %v", err)
	}
	if err := c.proc.create.Build(context.Background(), plan); err != nil {
		t.Fatalf("replay build: %v", err)
	}
	if got := c.folders.modes[testWorkID]; got != workbridgev1.WorkspaceRead {
		t.Fatalf("registered folder mode = %q, want read even though the owner selected write", got)
	}
	if len(c.st.states) != 1 || len(c.box.pending) != 1 {
		t.Fatalf("build replay wrote %d works and %d registrations", len(c.st.states), len(c.box.pending))
	}
}

// TestCreationBuildRechecksTheChosenFolder checks that a changed choice after Prepare cannot be widened by Build.
func TestCreationBuildRechecksTheChosenFolder(t *testing.T) {
	ctx := context.Background()
	c := newCreationRig(t, developmentAssembly())
	path := filepath.Join(c.fr.home, "proj")
	if err := c.folders.SetFolder(ctx, testWorkID, path, workbridgev1.WorkspaceWrite); err != nil {
		t.Fatal(err)
	}
	plan, err := c.proc.create.Prepare(ctx, testWorkID, "owner", "asm-1", ports.HostCapabilities{}, workbridgev1.ProjectFolder{}, false)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if err := c.folders.SetFolder(ctx, testWorkID, path, workbridgev1.WorkspaceRead); err != nil {
		t.Fatal(err)
	}
	err = c.proc.create.Build(ctx, plan)
	var refusal *CreationRefusal
	if !errors.As(err, &refusal) || refusal.Code != workbridgev1.CreationFailWorkspaceRequired {
		t.Fatalf("build error = %v, want workspace_required", err)
	}
	if len(c.st.states) != 0 || c.folders.modes[testWorkID] != workbridgev1.WorkspaceRead {
		t.Fatalf("build registered or widened a changed choice: states=%d mode=%q", len(c.st.states), c.folders.modes[testWorkID])
	}
}

// TestCreationRegistrationRejectsAChangedChoiceAtomically checks the stored path and mode again inside registration.
func TestCreationRegistrationRejectsAChangedChoiceAtomically(t *testing.T) {
	for name, replacement := range map[string]struct{ path, mode string }{
		"mode": {mode: workbridgev1.WorkspaceRead},
		"path": {path: "changed-folder", mode: workbridgev1.WorkspaceWrite},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			c := newCreationRig(t, developmentAssembly())
			path := filepath.Join(c.fr.home, "proj")
			if err := c.folders.SetFolder(ctx, testWorkID, path, workbridgev1.WorkspaceWrite); err != nil {
				t.Fatal(err)
			}
			c.folders.beforeApply = func() {
				nextPath := replacement.path
				if nextPath == "" {
					nextPath = path
				}
				if err := c.folders.SetFolder(ctx, testWorkID, nextPath, replacement.mode); err != nil {
					t.Errorf("replace chosen folder: %v", err)
				}
			}
			res := c.run(t, creationAttempt(1))
			if res.Outcome != CreationFailed || res.Code != workbridgev1.CreationFailWorkspaceRequired {
				t.Fatalf("result = %+v, want workspace_required after the choice changes during registration", res)
			}
			if len(c.st.states) != 0 || len(c.box.pending) != 0 || len(c.reporter.failures) != 1 {
				t.Fatalf("changed choice was registered: states=%d outbox=%d failures=%v", len(c.st.states), len(c.box.pending), c.reporter.failures)
			}
		})
	}
}

// withRoleMode returns the assembly with the folder mode of its first role replaced.
func withRoleMode(asm workbridgev1.AssemblyResponse, mode string) workbridgev1.AssemblyResponse {
	asm.Roles = append([]workbridgev1.AssemblyRole(nil), asm.Roles...)
	asm.Roles[0].Workspace = mode
	return asm
}

// TestCreationTransientFailuresReportNothing checks that an unreachable Core or an unknown check is asked again by the
// redelivery and never reported as a failed creation.
func TestCreationTransientFailuresReportNothing(t *testing.T) {
	c := newCreationRig(t, chatAssembly())
	c.src.err = errors.New("core unreachable")
	if _, err := c.proc.Execute(context.Background(), creationAttempt(1), "owner"); err == nil {
		t.Fatal("an unreachable Core was not an error")
	}
	c.src.err = nil
	c.check.err = errors.New("capabilities not known yet")
	if _, err := c.proc.Execute(context.Background(), creationAttempt(1), "owner"); err == nil {
		t.Fatal("an unknown check was not an error")
	}
	if len(c.reporter.failures) != 0 || len(c.st.states) != 0 {
		t.Fatalf("reported %v, built %d works", c.reporter.failures, len(c.st.states))
	}
	c.check.err = nil
	if res := c.run(t, creationAttempt(1)); res.Outcome != CreationBuilt {
		t.Fatalf("the redelivery built nothing: %+v", res)
	}
}

// TestCreationReportOfAClosedAttemptAbandons checks that an attempt Core has closed already is abandoned, not failed again.
func TestCreationReportOfAClosedAttemptAbandons(t *testing.T) {
	c := newCreationRig(t, developmentAssembly())
	c.reporter.err = ports.ErrCreationClosed
	if res := c.run(t, creationAttempt(1)); res.Outcome != CreationAbandoned {
		t.Fatalf("outcome = %v, want abandoned", res.Outcome)
	}
	c.reporter.err = errors.New("core unreachable")
	if _, err := c.proc.Execute(context.Background(), creationAttempt(2), "owner"); err == nil {
		t.Fatal("a failed report was not an error")
	}
}

// closedByCore is the refusal of a registration whose creation attempt Core closed.
func closedByCore() error {
	return wire.NewError(workbridgev1.CodeCreationClosed, "attempt closed")
}

// TestCreationClosedOnRegisterAbandonsTheWorkAndKeepsIt checks R3-2: creation_closed and a work bound elsewhere on the
// registration of a built work mark it abandoned, stop its delivery, never retry that attempt and delete nothing.
func TestCreationClosedOnRegisterAbandonsTheWorkAndKeepsIt(t *testing.T) {
	for name, refusal := range map[string]error{
		"creation_closed": closedByCore(),
		"bound elsewhere": errors.Join(errors.New("register work"), workstate.ErrBoundElsewhere),
	} {
		t.Run(name, func(t *testing.T) {
			c := newCreationRig(t, chatAssembly())
			c.core.errs = []error{refusal}
			c.run(t, creationAttempt(1))
			res := c.deliverAll(t)
			if res.Acked != 1 || len(res.Failed) != 0 || len(c.box.pending) != 0 {
				t.Fatalf("the refused registration must be acknowledged for good: %+v", res)
			}
			if memo, _, _ := c.memo.CreationMemo(context.Background(), testWorkID); memo.State != ports.CreationAbandoned {
				t.Fatalf("memo = %+v, want abandoned", memo)
			}
			if _, kept := c.st.states[testWorkID]; !kept {
				t.Fatal("the abandoned work was deleted")
			}
			if again := c.run(t, creationAttempt(1)); again.Outcome != CreationSkipped || len(c.core.calls) != 1 {
				t.Fatalf("the closed attempt was retried: %+v, %d registrations", again, len(c.core.calls))
			}
		})
	}
}

// TestNewAttemptOnTheSameHostReturnsTheAbandonedWorkToOpen checks the same-host retry: the abandoned unregistered work
// registers again with the new attempt and the same revision, without a second build.
func TestNewAttemptOnTheSameHostReturnsTheAbandonedWorkToOpen(t *testing.T) {
	c := newCreationRig(t, chatAssembly())
	c.core.errs = []error{closedByCore()}
	c.run(t, creationAttempt(1))
	c.deliverAll(t)
	before := c.st.states[testWorkID]
	res := c.run(t, creationAttempt(2))
	if res.Outcome != CreationRegistered {
		t.Fatalf("outcome = %v, want registered", res.Outcome)
	}
	memo, _, _ := c.memo.CreationMemo(context.Background(), testWorkID)
	if memo.Attempt != 2 || memo.State != ports.CreationRegistered || memo.Revision != "asm-1" || !memo.Direct {
		t.Fatalf("memo = %+v", memo)
	}
	if len(c.st.states) != 1 || c.st.states[testWorkID].Work.ConfigRevision != before.Work.ConfigRevision || len(c.box.pending) != 0 {
		t.Fatalf("the retry changed the work or queued a second registration: %d works, %d requests", len(c.st.states), len(c.box.pending))
	}
	if len(c.core.calls) != 2 {
		t.Fatalf("registrations = %d, want the refused one and the retry", len(c.core.calls))
	}
}

// TestNewAttemptKeepsTheRevisionOfTheWork checks that a new attempt never changes the assembly: another revision for a
// built work is reported as a failed assembly and the work is untouched.
func TestNewAttemptKeepsTheRevisionOfTheWork(t *testing.T) {
	c := newCreationRig(t, chatAssembly())
	c.core.errs = []error{closedByCore()}
	c.run(t, creationAttempt(1))
	c.deliverAll(t)
	other := creationAttempt(2)
	other.AssemblyRevisionID = "asm-2"
	if res := c.run(t, other); res.Outcome != CreationFailed || res.Code != workbridgev1.CreationFailAssembly {
		t.Fatalf("result = %+v", res)
	}
	if c.st.states[testWorkID].Work.ConfigRevision != "asm-1" {
		t.Fatal("a new attempt changed the revision of the work")
	}
}

// TestAnotherHostBuildsFreshAndTheOldWorkStaysAbandoned checks that a creation on a computer that has no such work
// builds a work of its own, while the first computer keeps its abandoned work.
func TestAnotherHostBuildsFreshAndTheOldWorkStaysAbandoned(t *testing.T) {
	first := newCreationRig(t, chatAssembly())
	first.core.errs = []error{closedByCore()}
	first.run(t, creationAttempt(1))
	first.deliverAll(t)
	second := newCreationRig(t, chatAssembly())
	if res := second.run(t, creationAttempt(2)); res.Outcome != CreationBuilt {
		t.Fatalf("outcome = %v, want built", res.Outcome)
	}
	second.deliverAll(t)
	if len(second.core.calls) != 1 {
		t.Fatalf("the second host registrations = %d", len(second.core.calls))
	}
	if memo, _, _ := first.memo.CreationMemo(context.Background(), testWorkID); memo.State != ports.CreationAbandoned {
		t.Fatalf("the first host memo = %+v, want abandoned", memo)
	}
	if _, kept := first.st.states[testWorkID]; !kept {
		t.Fatal("the first host lost its abandoned work")
	}
}

// TestDirectRegistrationIsRetriedByTheRedelivery checks that a registration the creation drives itself, which fails
// for a transient reason, is made again when Core hands the same attempt out again after its lease.
func TestDirectRegistrationIsRetriedByTheRedelivery(t *testing.T) {
	c := newCreationRig(t, chatAssembly())
	c.core.errs = []error{closedByCore()}
	c.run(t, creationAttempt(1))
	c.deliverAll(t)
	c.core.errs = []error{errors.New("orchestrator unreachable")}
	if _, err := c.proc.Execute(context.Background(), creationAttempt(2), "owner"); err == nil {
		t.Fatal("a transient failure of the registration was not an error")
	}
	if memo, _, _ := c.memo.CreationMemo(context.Background(), testWorkID); memo.State != ports.CreationOpen || memo.Attempt != 2 {
		t.Fatalf("memo = %+v, want the open attempt 2", memo)
	}
	if res := c.run(t, creationAttempt(2)); res.Outcome != CreationRegistered {
		t.Fatalf("outcome = %v, want registered", res.Outcome)
	}
	// Core closes the retry too: the attempt is abandoned again, and the work is still there.
	c2 := newCreationRig(t, chatAssembly())
	c2.run(t, creationAttempt(1))
	c2.core.errs = []error{closedByCore()}
	c2.deliverAll(t)
	c2.core.errs = []error{closedByCore()}
	if res := c2.run(t, creationAttempt(2)); res.Outcome != CreationAbandoned {
		t.Fatalf("outcome = %v, want abandoned", res.Outcome)
	}
	if _, kept := c2.st.states[testWorkID]; !kept {
		t.Fatal("the abandoned work was deleted")
	}
}

// TestOlderAttemptIsSkipped checks that an attempt older than the one this computer holds changes nothing.
func TestOlderAttemptIsSkipped(t *testing.T) {
	c := newCreationRig(t, chatAssembly())
	c.run(t, creationAttempt(3))
	if res := c.run(t, creationAttempt(2)); res.Outcome != CreationSkipped {
		t.Fatalf("outcome = %v, want skipped", res.Outcome)
	}
	if memo, _, _ := c.memo.CreationMemo(context.Background(), testWorkID); memo.Attempt != 3 {
		t.Fatalf("memo = %+v", memo)
	}
}

// TestUnfinishedBuildIsResumedByTheRedelivery checks that an open attempt whose build did not finish is built when the
// attempt comes again, and that the build of a work is one local command, so the same plan never writes twice.
func TestUnfinishedBuildIsResumedByTheRedelivery(t *testing.T) {
	c := newCreationRig(t, chatAssembly())
	if _, err := c.memo.BeginCreation(context.Background(), testWorkID, 1, "asm-1", false); err != nil {
		t.Fatal(err)
	}
	if res := c.run(t, creationAttempt(1)); res.Outcome != CreationBuilt {
		t.Fatalf("outcome = %v, want built", res.Outcome)
	}
	if len(c.st.states) != 1 || len(c.box.pending) != 1 {
		t.Fatalf("works = %d, requests = %d", len(c.st.states), len(c.box.pending))
	}
}

// TestMalformedCreationIsAnError checks that a creation with no work, attempt or revision is an error and changes nothing.
func TestMalformedCreationIsAnError(t *testing.T) {
	c := newCreationRig(t, chatAssembly())
	for _, cr := range []ports.WorkCreation{{Attempt: 1, AssemblyRevisionID: "a"}, {WorkID: "w", AssemblyRevisionID: "a"}, {WorkID: "w", Attempt: 1}} {
		if _, err := c.proc.Execute(context.Background(), cr, "owner"); !errors.Is(err, work.ErrInvalid) {
			t.Fatalf("creation %+v: err = %v, want invalid", cr, err)
		}
	}
}

// blockingAssemblies counts the fetches in flight and holds each for a moment, so overlapping builds of one work show.
type blockingAssemblies struct {
	inner    *fakeAssemblies
	inFlight atomic.Int32
	maxSeen  atomic.Int32
}

// Assembly fetches the revision and notes how many fetches overlap.
func (b *blockingAssemblies) Assembly(ctx context.Context, workID, revision string) (workbridgev1.AssemblyResponse, error) {
	n := b.inFlight.Add(1)
	defer b.inFlight.Add(-1)
	for {
		seen := b.maxSeen.Load()
		if n <= seen || b.maxSeen.CompareAndSwap(seen, n) {
			break
		}
	}
	time.Sleep(5 * time.Millisecond)
	return b.inner.Assembly(ctx, workID, revision)
}

// TestCreationsOfOneWorkRunOneAtATime checks R3-2: the redelivered creations of one work id, processed at the same
// moment, build the local work once and never overlap.
func TestCreationsOfOneWorkRunOneAtATime(t *testing.T) {
	uc, r, src, folders, _ := assemblyRig(t, chatAssembly())
	slow := &blockingAssemblies{inner: src}
	memo := newMemMemo()
	core := &scriptRegistrar{}
	creation := NewCreationRegistrar(core, memo, memo)
	register := NewRegisterAssembly(slow, r.reg, r.st, folders, uc.policy)
	proc := NewProcessCreation(memo, memo, r.st, NewCreateFromRevision(slow, register, folders, nil), creation, &fakeReporter{})
	var wg sync.WaitGroup
	outcomes := make(chan CreationOutcome, 8)
	for range 8 {
		wg.Go(func() {
			res, err := proc.Execute(context.Background(), creationAttempt(1), "owner")
			if err != nil {
				t.Errorf("process creation: %v", err)
			}
			outcomes <- res.Outcome
		})
	}
	wg.Wait()
	close(outcomes)
	built := 0
	for o := range outcomes {
		if o == CreationBuilt {
			built++
		}
	}
	if built != 1 || len(r.box.pending) != 1 {
		t.Fatalf("built = %d, requests = %d; want one of each", built, len(r.box.pending))
	}
	if slow.maxSeen.Load() != 1 {
		t.Fatalf("%d fetches of one work overlapped", slow.maxSeen.Load())
	}
}

// TestCreationRegistrar checks the registrar around Core: no memo and a registered memo pass through; an abandoned memo
// is refused without a call; an open attempt is marked registered on success.
func TestCreationRegistrar(t *testing.T) {
	ctx := context.Background()
	w := work.Work{ID: "w1"}
	t.Run("no memo", func(t *testing.T) {
		core, memo := &scriptRegistrar{}, newMemMemo()
		if err := NewCreationRegistrar(core, memo, memo).Register(ctx, w); err != nil || len(core.calls) != 1 {
			t.Fatalf("err = %v, calls = %d", err, len(core.calls))
		}
	})
	t.Run("a registered work failing stays a plain failure", func(t *testing.T) {
		core, memo := &scriptRegistrar{errs: []error{errors.Join(workstate.ErrBoundElsewhere)}}, newMemMemo()
		_, _ = memo.BeginCreation(ctx, "w1", 1, "r", false)
		_ = memo.RegisteredCreation(ctx, "w1", 1)
		if err := NewCreationRegistrar(core, memo, memo).Register(ctx, w); !errors.Is(err, workstate.ErrBoundElsewhere) {
			t.Fatalf("err = %v, want the bound-elsewhere failure unchanged", err)
		}
		if got, _, _ := memo.CreationMemo(ctx, "w1"); got.State != ports.CreationRegistered {
			t.Fatalf("a registered work was abandoned: %+v", got)
		}
	})
	t.Run("abandoned", func(t *testing.T) {
		core, memo := &scriptRegistrar{}, newMemMemo()
		_, _ = memo.BeginCreation(ctx, "w1", 1, "r", false)
		_ = memo.AbandonCreation(ctx, "w1", 1)
		err := NewCreationRegistrar(core, memo, memo).Register(ctx, w)
		if refused, ok := errors.AsType[*workstate.RefusedError](err); !ok || refused.Reason != "creation_closed" || len(core.calls) != 0 {
			t.Fatalf("err = %v, calls = %d", err, len(core.calls))
		}
	})
	t.Run("transient failure keeps the attempt open", func(t *testing.T) {
		core, memo := &scriptRegistrar{errs: []error{errors.New("down")}}, newMemMemo()
		_, _ = memo.BeginCreation(ctx, "w1", 1, "r", false)
		if err := NewCreationRegistrar(core, memo, memo).Register(ctx, w); err == nil {
			t.Fatal("a failed registration was confirmed")
		}
		if got, _, _ := memo.CreationMemo(ctx, "w1"); got.State != ports.CreationOpen {
			t.Fatalf("memo = %+v", got)
		}
	})
}
