package workapi

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// fakeAssemblies records the assembly registrations and answers with a fixed result or error.
type fakeAssemblies struct {
	mu   sync.Mutex
	seen []workruntime.RegisterAssemblyRequest
	err  error
}

func (f *fakeAssemblies) Execute(_ context.Context, req workruntime.RegisterAssemblyRequest) (workruntime.CommandResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seen = append(f.seen, req)
	if f.err != nil {
		return workruntime.CommandResult{}, f.err
	}
	return workruntime.CommandResult{Receipt: workstate.Receipt{WorkID: req.WorkID, CommandID: req.CommandID, Applied: true}}, nil
}

// fakeDuties records the duty events.
type fakeDuties struct {
	mu   sync.Mutex
	seen []workruntime.DutyRequest
	err  error
}

func (f *fakeDuties) Execute(_ context.Context, req workruntime.DutyRequest) (workruntime.CommandResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seen = append(f.seen, req)
	if f.err != nil {
		return workruntime.CommandResult{}, f.err
	}
	return workruntime.CommandResult{Receipt: workstate.Receipt{WorkID: req.WorkID, CommandID: "duty:" + req.EventID, Applied: true}}, nil
}

// fakeWorkspaces answers the workspace operation with a fixed result or error.
type fakeWorkspaces struct {
	mu   sync.Mutex
	seen []workruntime.WorkspaceRequest
	res  workruntime.WorkspaceResult
	err  error
}

func (f *fakeWorkspaces) Execute(_ context.Context, req workruntime.WorkspaceRequest) (workruntime.WorkspaceResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seen = append(f.seen, req)
	return f.res, f.err
}

// roleDeps returns deps that serve the B4 operations over fakes.
func roleDeps(asm *fakeAssemblies, duty *fakeDuties, ws *fakeWorkspaces) Deps {
	return Deps{
		Commands: &fakeCommands{}, Registrar: &fakeRegistrar{}, States: &fakeStates{}, Catalog: &fakeCatalog{},
		Assemblies: asm, Duty: duty, Workspaces: ws,
	}
}

// TestRegisterWithAnAssemblyPassesTheOwnerRevisionAndFolder checks item 5: the register payload that names an
// assembly reaches the assembly use case with the revision and the folder, and a payload that mixes an assembly with a
// manual composition is refused.
func TestRegisterWithAnAssemblyPassesTheOwnerRevisionAndFolder(t *testing.T) {
	asm := &fakeAssemblies{}
	client := NewClient(startServer(t, roleDeps(asm, nil, nil)), 5*time.Second)
	ctx := context.Background()

	payload, _ := json.Marshal(RegisterPayload("owner", "asm-9", "/work/project", workv1.Limits{MaxAttempts: 5}))
	resp, err := client.Do(ctx, workv1.Request{Op: workv1.OpRegisterWork, WorkID: "w1", CommandID: "r1", Payload: payload})
	if err != nil || resp.Error != nil || resp.Receipt == nil {
		t.Fatalf("register: %+v, %v", resp, err)
	}
	if len(asm.seen) != 1 || asm.seen[0] != (workruntime.RegisterAssemblyRequest{
		WorkID: "w1", CommandID: "r1", OwnerID: "owner", Revision: "asm-9", Workspace: "/work/project", MaxAttempts: 5,
	}) {
		t.Fatalf("assembly request: %+v", asm.seen)
	}

	for name, raw := range map[string]string{
		"manual composition":     `{"owner_id":"o","assembly":"a","participants":[{"id":"p","agent_id":"x"}]}`,
		"no owner":               `{"assembly":"a"}`,
		"folder and no assembly": `{"owner_id":"o","workspace":"/p","participants":[{"id":"p","agent_id":"x"}]}`,
		"unknown field":          `{"owner_id":"o","assembly":"a","path":"/p"}`,
	} {
		bad, err := client.Do(ctx, workv1.Request{Op: workv1.OpRegisterWork, WorkID: "w1", CommandID: "r2", Payload: json.RawMessage(raw)})
		if err != nil || bad.Error == nil || bad.Error.Code != workv1.CodeInvalidRequest {
			t.Errorf("%s: %+v, %v", name, bad, err)
		}
	}

	// Without the link to Core the assembly registration is refused.
	none := NewClient(startServer(t, Deps{Commands: &fakeCommands{}, Registrar: &fakeRegistrar{}, States: &fakeStates{}, Catalog: &fakeCatalog{}}), 5*time.Second)
	refused, err := none.Do(ctx, workv1.Request{Op: workv1.OpRegisterWork, WorkID: "w1", CommandID: "r3", Payload: payload})
	if err != nil || refused.Error == nil || refused.Error.Code != workv1.CodeInvalidRequest {
		t.Fatalf("assembly without Core: %+v, %v", refused, err)
	}
}

// TestAssemblyRegistrationRefusalsNameNoPath checks that a refused folder and a refusal of Core come back with a code and
// a fixed sentence, and that the folder path of the request is in neither.
func TestAssemblyRegistrationRefusalsNameNoPath(t *testing.T) {
	asm := &fakeAssemblies{err: &workruntime.FolderError{Reason: workruntime.FolderProtected}}
	client := NewClient(startServer(t, roleDeps(asm, nil, nil)), 5*time.Second)
	payload, _ := json.Marshal(RegisterPayload("owner", "asm-9", "/Users/secret/.ssh", workv1.Limits{}))
	resp, err := client.Do(context.Background(), workv1.Request{Op: workv1.OpRegisterWork, WorkID: "w1", CommandID: "r1", Payload: payload})
	if err != nil || resp.Error == nil || resp.Error.Code != CodeWorkspaceUnusable || !strings.Contains(resp.Error.Message, workruntime.FolderProtected) {
		t.Fatalf("folder refusal: %+v, %v", resp, err)
	}
	raw, _ := json.Marshal(resp)
	if strings.Contains(string(raw), "secret") {
		t.Fatalf("the answer names the path: %s", raw)
	}

	asm.err = &workstate.RefusedError{Reason: "forbidden"}
	resp, err = client.Do(context.Background(), workv1.Request{Op: workv1.OpRegisterWork, WorkID: "w1", CommandID: "r2", Payload: payload})
	if err != nil || resp.Error == nil || resp.Error.Code != "forbidden" {
		t.Fatalf("Core refusal: %+v, %v", resp, err)
	}
}

// TestDutyOperation checks N7 over the socket: the event reaches the duty use case, and a work without a duty slot gets
// the clear code.
func TestDutyOperation(t *testing.T) {
	duty := &fakeDuties{}
	client := NewClient(startServer(t, roleDeps(nil, duty, nil)), 5*time.Second)
	ctx := context.Background()
	payload, _ := json.Marshal(DutyPayload("alert-1", "disk is full"))
	resp, err := client.Do(ctx, workv1.Request{Op: OpDuty, WorkID: "w1", Payload: payload})
	if err != nil || resp.Error != nil || resp.Receipt == nil || resp.Receipt.CommandID != "duty:alert-1" {
		t.Fatalf("duty: %+v, %v", resp, err)
	}
	if len(duty.seen) != 1 || duty.seen[0] != (workruntime.DutyRequest{WorkID: "w1", EventID: "alert-1", Text: "disk is full"}) {
		t.Fatalf("duty request: %+v", duty.seen)
	}

	duty.err = workruntime.ErrNoDuty
	resp, err = client.Do(ctx, workv1.Request{Op: OpDuty, WorkID: "w1", Payload: payload})
	if err != nil || resp.Error == nil || resp.Error.Code != CodeNoDuty {
		t.Fatalf("no duty slot: %+v, %v", resp, err)
	}
	bad, err := client.Do(ctx, workv1.Request{Op: OpDuty, WorkID: "w1", Payload: json.RawMessage(`{"event_id":"e","text":"t","extra":1}`)})
	if err != nil || bad.Error == nil || bad.Error.Code != workv1.CodeInvalidRequest {
		t.Fatalf("unknown field: %+v, %v", bad, err)
	}
}

// TestWorkspaceOperation checks N6: the host worker's client gets the real path and the mode, a folder that fails its
// check is refused with a reason and no path, an unknown work is unknown, and the request needs a container or a work.
func TestWorkspaceOperation(t *testing.T) {
	ws := &fakeWorkspaces{res: workruntime.WorkspaceResult{RealPath: "/work/project", Mode: workbridgev1.WorkspaceWrite}}
	client := NewClient(startServer(t, roleDeps(nil, nil, ws)), 5*time.Second)
	ctx := context.Background()

	got, err := client.Workspace(ctx, "container-1")
	if err != nil || got != (workv1.WorkspaceAnswer{RealPath: "/work/project", Mode: "write"}) {
		t.Fatalf("workspace: %+v, %v", got, err)
	}
	if len(ws.seen) != 1 || ws.seen[0] != (workruntime.WorkspaceRequest{ContainerID: "container-1"}) {
		t.Fatalf("workspace request: %+v", ws.seen)
	}

	ws.res, ws.err = workruntime.WorkspaceResult{}, &workruntime.FolderError{Reason: workruntime.FolderProtected}
	_, err = client.Workspace(ctx, "container-1")
	var remote *RemoteError
	if !errors.As(err, &remote) || remote.Code != CodeWorkspaceUnusable || !strings.Contains(remote.Message, workruntime.FolderProtected) {
		t.Fatalf("unusable folder: %v", err)
	}

	ws.err = workruntime.ErrNoFolder
	if _, err = client.Workspace(ctx, "nobody"); !errors.As(err, &remote) || remote.Code != workv1.CodeUnknownWork {
		t.Fatalf("unknown work: %v", err)
	}
	if _, err = client.Workspace(ctx, ""); !errors.As(err, &remote) || remote.Code != workv1.CodeInvalidRequest {
		t.Fatalf("no container: %v", err)
	}
	ws.err = nil
	ws.res = workruntime.WorkspaceResult{Mode: workbridgev1.WorkspaceNone}
	if got, err = client.Workspace(ctx, "container-2"); err != nil || got.Mode != "none" || got.RealPath != "" {
		t.Fatalf("a work without a folder: %+v, %v", got, err)
	}
}

// TestWorkspaceOperationIsRefusedToAForeignPeer checks that the workspace operation goes through the peer check of every
// connection: the server expects another uid than the one of the caller, so it answers unauthorized, with no path, and
// the use case is not reached.
func TestWorkspaceOperationIsRefusedToAForeignPeer(t *testing.T) {
	ws := &fakeWorkspaces{res: workruntime.WorkspaceResult{RealPath: "/work/project", Mode: workbridgev1.WorkspaceWrite}}
	path := filepath.Join(shortDir(t), "workcore.sock")
	ctx, cancel := context.WithCancel(context.Background())
	srv, err := Listen(ctx, path, roleDeps(nil, nil, ws), 5*time.Second)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	srv.owner++ // the caller is now a foreign uid
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		_ = srv.Close()
		if err := <-done; err != nil {
			t.Logf("serve ended with: %v", err)
		}
	})
	got, err := NewClient(path, 5*time.Second).Workspace(ctx, "container-1")
	var remote *RemoteError
	if !errors.As(err, &remote) || remote.Code != workv1.CodeUnauthorized || got.RealPath != "" || len(ws.seen) != 0 {
		t.Fatalf("foreign peer: %+v, %v, use case reached %d times", got, err, len(ws.seen))
	}
}

// TestRolePayloadReachesTheCommand checks that the role of a command reaches the domain input and that a role beyond
// its bound is refused.
func TestRolePayloadReachesTheCommand(t *testing.T) {
	cmds := &fakeCommands{res: workruntime.CommandResult{Receipt: workstate.Receipt{CommandID: "c", Applied: true}}}
	client := NewClient(startServer(t, Deps{Commands: cmds, Registrar: &fakeRegistrar{}, States: &fakeStates{}, Catalog: &fakeCatalog{}}), 5*time.Second)
	ctx := context.Background()
	if resp, err := client.Do(ctx, workv1.Request{
		Op: workv1.OpAcceptMessage, WorkID: "w1", CommandID: "c1", Actor: "owner",
		Payload: json.RawMessage(`{"item_id":"i1","message_id":"m1","text":"t","addressed_to":"dev","role":"analyst"}`),
	}); err != nil || resp.Error != nil {
		t.Fatalf("accept: %+v, %v", resp, err)
	}
	if in, ok := cmds.last().Op.(work.AcceptMessageInput); !ok || in.Role != "analyst" {
		t.Fatalf("input: %#v", cmds.last().Op)
	}
	long := `{"item_id":"i1","assignee_id":"dev","role":"` + strings.Repeat("r", work.MaxRoleKeyBytes+1) + `"}`
	if resp, err := client.Do(ctx, workv1.Request{Op: workv1.OpAssign, WorkID: "w1", CommandID: "c2", Actor: "owner", Payload: json.RawMessage(long)}); err != nil || resp.Error == nil {
		t.Fatalf("a long role: %+v, %v", resp, err)
	}
}

// TestStateShowsRolesReviewLinksAndTheHeldReason checks that the state page carries the role, the review links and the
// wait detail of an item, and that a running item whose attempt the executor holds shows the reason the executor gave,
// while an item the domain gives a detail keeps the domain's.
func TestStateShowsRolesReviewLinksAndTheHeldReason(t *testing.T) {
	st := work.State{
		Work: work.Work{ID: "w1", OwnerID: "owner"},
		Items: []work.Item{
			{ID: "i1", State: work.ItemRunning, Generation: 1, Role: "executor", AcceptedSeq: 1},
			{ID: "i2", State: work.ItemSubmitted, Role: "reviewer", ReviewOf: "i1", AcceptedSeq: 2},
			{ID: "i3", State: work.ItemWaiting, WaitReason: work.WaitReview, WaitDetail: work.WaitDetailReviewExhausted, Role: "executor", FixOf: "i1", AcceptedSeq: 3},
			{ID: "i4", State: work.ItemRunning, Generation: 1, AcceptedSeq: 4},
		},
		Attempts: []work.Attempt{
			{ID: "a1", ItemID: "i1", Generation: 1, ExecutionRequestID: "ex-1"},
			{ID: "a4", ItemID: "i4", Generation: 1, ExecutionRequestID: "ex-4"},
		},
		NextSeq: 5,
	}
	notes := workruntime.NewNotes()
	notes.Set("ex-1", "capability_missing:workspace.write")
	deps := Deps{Commands: &fakeCommands{}, Registrar: &fakeRegistrar{}, States: &fakeStates{st: st}, Catalog: &fakeCatalog{}, Notes: notes}
	resp, err := NewClient(startServer(t, deps), 5*time.Second).Do(context.Background(), workv1.Request{Op: workv1.OpLoad, WorkID: "w1"})
	if err != nil || resp.Error != nil || resp.State == nil {
		t.Fatalf("load: %+v, %v", resp, err)
	}
	byID := map[string]workv1.Item{}
	for _, it := range resp.State.Items {
		byID[it.ID] = it
	}
	if i := byID["i1"]; i.Role != "executor" || i.WaitDetail != "capability_missing:workspace.write" {
		t.Errorf("i1 = %+v", i)
	}
	if i := byID["i2"]; i.Role != "reviewer" || i.ReviewOf != "i1" {
		t.Errorf("i2 = %+v", i)
	}
	if i := byID["i3"]; i.FixOf != "i1" || i.WaitDetail != work.WaitDetailReviewExhausted {
		t.Errorf("i3 = %+v", i)
	}
	if i := byID["i4"]; i.Role != "" || i.WaitDetail != "" {
		t.Errorf("i4 (no role, no note) = %+v", i)
	}
}
