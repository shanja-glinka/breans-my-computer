package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"sync"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/clock"
	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// stubFeed lists the same creations on every poll, as Core does until the attempt is registered or closed.
type stubFeed struct {
	mu        sync.Mutex
	creations []ports.WorkCreation
	err       error
}

// PollCreations returns the creations, or the error.
func (f *stubFeed) PollCreations(context.Context, int) ([]ports.WorkCreation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]ports.WorkCreation(nil), f.creations...), f.err
}

// stubReporter records the failures reported to Core.
type stubReporter struct{ failed []string }

// FailCreation records the code.
func (r *stubReporter) FailCreation(_ context.Context, _ string, _ int64, code string) error {
	r.failed = append(r.failed, code)
	return nil
}

// stubAssemblies answers every revision with a chat assembly (no work folder), or fails.
type stubAssemblies struct{ err error }

// Assembly returns the assembly of the revision.
func (s stubAssemblies) Assembly(_ context.Context, _, revision string) (workbridgev1.AssemblyResponse, error) {
	if s.err != nil {
		return workbridgev1.AssemblyResponse{}, s.err
	}
	return workbridgev1.AssemblyResponse{
		Header: wire.V1(), Revision: revision, RepresentativeID: "lead",
		Participants: []workbridgev1.AssemblyParticipant{{ParticipantID: "lead", AgentID: "agent-l", Roles: []string{"coordinator"}, DefaultRole: "coordinator"}},
		Roles:        []workbridgev1.AssemblyRole{{Key: "coordinator", Workspace: workbridgev1.WorkspaceNone, Duty: true}},
	}, nil
}

// scriptedCore answers the registrations with the queued errors, then confirms.
type scriptedCore struct {
	errs  []error
	calls int
}

// Register returns the next queued error, or nil.
func (c *scriptedCore) Register(context.Context, work.Work) error {
	c.calls++
	if len(c.errs) == 0 {
		return nil
	}
	err := c.errs[0]
	c.errs = c.errs[1:]
	return err
}

// creationHost is a work core over a real SQLite store, a stub of Core and the creation loop.
type creationHost struct {
	store    *worksqlite.Store
	feed     *stubFeed
	reporter *stubReporter
	core     *scriptedCore
	loop     *creationLoop
	deliver  *workruntime.Deliver
	logger   *slog.Logger
}

// openCreationHost opens the store in dir and wires the loop the way serve does, over stubs of Core.
func openCreationHost(t *testing.T, dir string, asm workruntime.AssemblySource) *creationHost {
	t.Helper()
	store, err := worksqlite.Open(context.Background(), dir, clock.NewSystem())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	h := &creationHost{store: store, feed: &stubFeed{}, reporter: &stubReporter{}, core: &scriptedCore{}, logger: slog.New(slog.DiscardHandler)}
	registrar := workruntime.NewCreationRegistrar(h.core, store, store)
	assemblies := workruntime.NewRegisterAssembly(asm, workruntime.NewRegisterWork(store), store, store, workruntime.FolderPolicy{})
	create := workruntime.NewCreateFromRevision(asm, assemblies, store, nil)
	h.loop = &creationLoop{feed: h.feed, proc: workruntime.NewProcessCreation(store, store, store, create, registrar, h.reporter), fallback: hostOwnerPrefix + "host-1"}
	h.deliver = workruntime.NewDeliver(store, store, registrar, nil, workruntime.NewRecordResult(store))
	return h
}

// secureDir returns a data directory the store accepts: the test directory itself is 0755.
func secureDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

// pendingRequests counts the undelivered requests of the outbox.
func pendingRequests(t *testing.T, store *worksqlite.Store) int {
	t.Helper()
	p, err := store.Pending(context.Background(), 64)
	if err != nil {
		t.Fatal(err)
	}
	return len(p)
}

func oneCreation(attempt int64) []ports.WorkCreation {
	return []ports.WorkCreation{{WorkID: "work-1", Attempt: attempt, AssemblyRevisionID: "asm-1", ContainerID: "c-1"}}
}

// TestCreationLoopBuildsOnceAndRegistersWithTheAttempt runs the loop over a real store: the redelivered creation builds
// the work once, the delivery registers it as the success of the attempt, and nothing is built after that.
func TestCreationLoopBuildsOnceAndRegistersWithTheAttempt(t *testing.T) {
	ctx := context.Background()
	h := openCreationHost(t, secureDir(t), stubAssemblies{})
	h.feed.creations = oneCreation(1)
	h.loop.pass(ctx, h.logger)
	h.loop.pass(ctx, h.logger)
	if n := pendingRequests(t, h.store); n != 1 {
		t.Fatalf("outbox = %d requests after the redelivery, want 1", n)
	}
	st, err := h.store.Load(ctx, "work-1")
	if err != nil || st.Work.ConfigRevision != "asm-1" || st.Work.OwnerID != "host:host-1" {
		t.Fatalf("work = %+v err = %v", st.Work, err)
	}
	if res, err := h.deliver.Execute(ctx); err != nil || res.Acked != 1 || len(res.Failed) != 0 {
		t.Fatalf("delivery = %+v err = %v", res, err)
	}
	h.loop.pass(ctx, h.logger)
	memo, _, _ := h.store.CreationMemo(ctx, "work-1")
	if memo.State != ports.CreationRegistered || memo.Attempt != 1 || h.core.calls != 1 || pendingRequests(t, h.store) != 0 {
		t.Fatalf("memo = %+v, registrations = %d", memo, h.core.calls)
	}
	if attempt, open, _ := h.store.CreationAttempt(ctx, "work-1"); open || attempt != 0 {
		t.Fatalf("a registered work still names the attempt %d", attempt)
	}
}

// TestCreationLoopAbandonsAClosedAttemptAndKeepsTheWorkAcrossRestarts runs R3-2 over a real store and a restart: Core
// closes the attempt on the registration, the work is marked abandoned and kept, and a new attempt on the same host
// registers it again with the same revision.
func TestCreationLoopAbandonsAClosedAttemptAndKeepsTheWorkAcrossRestarts(t *testing.T) {
	ctx := context.Background()
	dir := secureDir(t)
	h := openCreationHost(t, dir, stubAssemblies{})
	h.core.errs = []error{wire.NewError(workbridgev1.CodeCreationClosed, "closed")}
	h.feed.creations = oneCreation(1)
	h.loop.pass(ctx, h.logger)
	if res, err := h.deliver.Execute(ctx); err != nil || res.Acked != 1 {
		t.Fatalf("delivery = %+v err = %v", res, err)
	}
	if memo, _, _ := h.store.CreationMemo(ctx, "work-1"); memo.State != ports.CreationAbandoned {
		t.Fatalf("memo = %+v, want abandoned", memo)
	}
	if err := h.store.Close(); err != nil {
		t.Fatal(err)
	}

	h = openCreationHost(t, dir, stubAssemblies{})
	h.feed.creations = oneCreation(1)
	h.loop.pass(ctx, h.logger)
	if h.core.calls != 0 || pendingRequests(t, h.store) != 0 {
		t.Fatalf("the closed attempt was retried after the restart: %d registrations", h.core.calls)
	}
	h.feed.creations = oneCreation(2)
	h.loop.pass(ctx, h.logger)
	memo, _, _ := h.store.CreationMemo(ctx, "work-1")
	if memo.Attempt != 2 || memo.State != ports.CreationRegistered || memo.Revision != "asm-1" || h.core.calls != 1 {
		t.Fatalf("memo = %+v, registrations = %d", memo, h.core.calls)
	}
	if _, err := h.store.Load(ctx, "work-1"); err != nil {
		t.Fatalf("the work was lost: %v", err)
	}
}

// TestCreationLoopReportsAFolderRequirementAndBuildsNothing checks R3-5b through the loop over a real store: an assembly
// whose role needs a folder, with no folder chosen locally, is reported as workspace_required and leaves nothing.
func TestCreationLoopReportsAFolderRequirementAndBuildsNothing(t *testing.T) {
	ctx := context.Background()
	h := openCreationHost(t, secureDir(t), writingAssemblies{})
	h.feed.creations = oneCreation(1)
	h.loop.pass(ctx, h.logger)
	if len(h.reporter.failed) != 1 || h.reporter.failed[0] != workbridgev1.CreationFailWorkspaceRequired {
		t.Fatalf("reported %v", h.reporter.failed)
	}
	if _, err := h.store.Load(ctx, "work-1"); !errors.Is(err, workstate.ErrUnknownWork) {
		t.Fatalf("a refused creation left a work: %v", err)
	}
	if _, _, found, _ := h.store.Folder(ctx, "work-1"); found || pendingRequests(t, h.store) != 0 {
		t.Fatalf("a refused creation left a folder or a request (folder %v)", found)
	}
}

// writingAssemblies answers an assembly whose role writes in a folder.
type writingAssemblies struct{}

// Assembly returns the assembly of the revision.
func (writingAssemblies) Assembly(ctx context.Context, workID, revision string) (workbridgev1.AssemblyResponse, error) {
	asm, err := stubAssemblies{}.Assembly(ctx, workID, revision)
	asm.Roles[0].Workspace = workbridgev1.WorkspaceWrite
	return asm, err
}

// TestCreationLoopSurvivesFailures checks that a failed poll and a creation that cannot be finished are logged and
// asked again, and that the other creations of the poll are still handled.
func TestCreationLoopSurvivesFailures(t *testing.T) {
	ctx := context.Background()
	h := openCreationHost(t, secureDir(t), stubAssemblies{})
	h.feed.err = errors.New("orchestrator unreachable")
	h.loop.pass(ctx, h.logger)
	h.feed.err = nil
	h.feed.creations = []ports.WorkCreation{
		{WorkID: "bad", Attempt: 0, AssemblyRevisionID: "asm-1"},
		{WorkID: "work-1", Attempt: 1, AssemblyRevisionID: "asm-1"},
	}
	h.loop.pass(ctx, h.logger)
	if _, err := h.store.Load(ctx, "work-1"); err != nil {
		t.Fatalf("the creation after a failed one was not handled: %v", err)
	}
}

// TestCreationOwnerIsTheOwnerCoreNamedOrTheHostFallback checks that the local work belongs to the owner the creation
// names, and to the stable owner of the host only when an older Core names none.
func TestCreationOwnerIsTheOwnerCoreNamedOrTheHostFallback(t *testing.T) {
	ctx := context.Background()
	h := openCreationHost(t, secureDir(t), stubAssemblies{})
	h.feed.creations = []ports.WorkCreation{
		{WorkID: "named", Attempt: 1, AssemblyRevisionID: "asm-1", OwnerID: "owner-7"},
		{WorkID: "legacy", Attempt: 1, AssemblyRevisionID: "asm-1"},
	}
	h.loop.pass(ctx, h.logger)
	for id, want := range map[string]string{"named": "owner-7", "legacy": "host:host-1"} {
		st, err := h.store.Load(ctx, id)
		if err != nil || st.Work.OwnerID != want {
			t.Fatalf("work %q: owner %q (err %v), want %q", id, st.Work.OwnerID, err, want)
		}
	}
	if got := h.loop.ownerOf(ports.WorkCreation{OwnerID: "o"}); got != "o" {
		t.Fatalf("ownerOf = %q", got)
	}
}
