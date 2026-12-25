package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/clock"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/workapi"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
)

// staticAssembly answers every fetch with one development assembly: a coordinator on duty, an executor that writes in
// the folder and a reviewer that reads it.
type staticAssembly struct{ noDuty bool }

// Assembly returns the assembly for the revision.
func (a staticAssembly) Assembly(_ context.Context, _, revision string) (workbridgev1.AssemblyResponse, error) {
	if revision == "missing" {
		return workbridgev1.AssemblyResponse{}, errors.New("core does not know the revision")
	}
	resp := workbridgev1.AssemblyResponse{
		Header: wire.V1(), Revision: revision, RepresentativeID: "lead", MaxReviewRounds: 2,
		Participants: []workbridgev1.AssemblyParticipant{
			{ParticipantID: "lead", AgentID: "agent-l", Roles: []string{"coordinator"}, DefaultRole: "coordinator"},
			{ParticipantID: "dev", AgentID: "agent-d", Roles: []string{"executor"}, DefaultRole: "executor"},
			{ParticipantID: "rev", AgentID: "agent-r", Roles: []string{"reviewer"}, DefaultRole: "reviewer"},
		},
		Roles: []workbridgev1.AssemblyRole{
			{Key: "coordinator", Workspace: "none", Duty: !a.noDuty},
			{Key: "executor", Workspace: "write", ReviewBy: "reviewer"},
			{Key: "reviewer", Workspace: "read"},
		},
	}
	return resp, nil
}

// coreRig is a work core with a real store, the real use cases and a socket, started in a private data directory with a
// fake home directory, so the CLI commands run against the whole local stack.
type coreRig struct {
	notes  *workruntime.Notes
	store  *worksqlite.Store
	client *workapi.Client
	home   string
}

// startCore opens the store in a new data directory, serves the socket with the assembly source and points the CLI at it.
func startCore(t *testing.T, asm workruntime.AssemblySource) coreRig {
	t.Helper()
	return startCoreAt(t, asm, true)
}

// startCoreAt is startCore with the choice whether the work core finds the home directory of the rig.
func startCoreAt(t *testing.T, asm workruntime.AssemblySource, homeKnown bool) coreRig {
	t.Helper()
	// The folders of the rig lie under the temporary directory of the machine, which is a system directory on macOS.
	return startCoreWith(t, asm, homeKnown, []string{})
}

// startCoreWith is startCoreAt with the system directories of the folder policy.
func startCoreWith(t *testing.T, asm workruntime.AssemblySource, homeKnown bool, systemRoots []string) coreRig {
	t.Helper()
	// The socket path of a Unix socket is short-bound, so the data directory is a short one.
	data, err := os.MkdirTemp("", "wcd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(data) })
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, "home")
	for _, d := range []string{"proj", ".ssh"} {
		if err := os.MkdirAll(filepath.Join(home, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	prevHome := lookupHome
	lookupHome = func() string {
		if !homeKnown {
			return ""
		}
		return home
	}
	t.Cleanup(func() { lookupHome = prevHome })
	prevRoots := lookupSystemRoots
	lookupSystemRoots = func() []string { return systemRoots }
	t.Cleanup(func() { lookupSystemRoots = prevRoots })
	t.Setenv("WORKCORE_DATA_DIR", data)
	t.Chdir(home)
	cfg, err := loadConfig("")
	if err != nil {
		t.Fatal(err)
	}
	store, err := worksqlite.Open(context.Background(), cfg.DataDir, clock.NewSystem())
	if err != nil {
		t.Fatal(err)
	}
	notes := workruntime.NewNotes()
	ctx, cancel := context.WithCancel(context.Background())
	server, err := workapi.Listen(ctx, cfg.SocketPath(), socketDeps(store, nil, asm, cfg, notes), 5*time.Second)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- server.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		_ = server.Close()
		if err := <-done; err != nil {
			t.Logf("serve ended with: %v", err)
		}
		_ = store.Close()
	})
	return coreRig{notes: notes, store: store, client: workapi.NewClient(cfg.SocketPath(), 5*time.Second), home: home}
}

// runCLI runs one workcore command and returns its exit code and both outputs.
func runCLI(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code = run(context.Background(), args, &out, &errOut)
	return code, out.String(), errOut.String()
}

// answerOf decodes the JSON answer a command printed.
func answerOf(t *testing.T, stdout string) workv1.Response {
	t.Helper()
	var resp workv1.Response
	if err := json.Unmarshal([]byte(stdout), &resp); err != nil {
		t.Fatalf("answer %q: %v", stdout, err)
	}
	return resp
}

// TestRegisterAssemblyFromTheCLIKeepsThePathOnTheComputer registers a work with --assembly and a relative --workspace and
// checks that the roles of the assembly are stored, that the folder is stored with its real path and the widest mode, and
// that neither the answer nor the messages of the command name the path.
func TestRegisterAssemblyFromTheCLIKeepsThePathOnTheComputer(t *testing.T) {
	rig := startCore(t, staticAssembly{})
	code, stdout, stderr := runCLI(t, "register", "--assembly", "asm-1", "--work", "w1", "--owner", "owner", "--workspace", "proj", "--command-id", "r1")
	if code != exitOK {
		t.Fatalf("register: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	for _, text := range []string{stdout, stderr} {
		if strings.Contains(text, rig.home) {
			t.Fatalf("the output names the folder path: %q", text)
		}
	}
	st, err := rig.store.Load(context.Background(), "w1")
	if err != nil || st.Work.ConfigRevision != "asm-1" || len(st.Work.Participants) != 3 || st.Work.Participants[1].DefaultRole != "executor" || st.Work.Limits.MaxReviewRounds != 2 {
		t.Fatalf("stored work: %+v, %v", st.Work, err)
	}
	path, mode, found, err := rig.store.Folder(context.Background(), "w1")
	if err != nil || !found || mode != "write" || path != filepath.Join(rig.home, "proj") {
		t.Fatalf("stored folder: %q %q %v %v", path, mode, found, err)
	}
	if code, out, _ := runCLI(t, "register", "--assembly", "asm-1", "--work", "w1", "--owner", "owner", "--workspace", "proj", "--command-id", "r1"); code != exitOK || !answerOf(t, out).Receipt.Replayed {
		t.Fatalf("the same registration again: exit %d, %q", code, out)
	}

	mode2, err := rig.store.WorkspaceMode(context.Background(), "w1")
	if err != nil || mode2 != workbridgev1.WorkspaceWrite {
		t.Fatalf("the mode the bridge registers with: %q, %v", mode2, err)
	}
}

// TestRegisterRefusalsOfTheCLI checks the usage errors and the refusals of the folder and of Core.
func TestRegisterRefusalsOfTheCLI(t *testing.T) {
	rig := startCore(t, staticAssembly{})
	for name, args := range map[string][]string{
		"no work":           {"register", "--assembly", "a", "--owner", "o"},
		"no owner":          {"register", "--assembly", "a", "--work", "w"},
		"assembly and file": {"register", "--assembly", "a", "--work", "w", "--owner", "o", "--file", "x.json"},
		"folder and file":   {"register", "--file", "x.json", "--workspace", "proj"},
		"nothing":           {"register"},
	} {
		if code, _, _ := runCLI(t, args...); code != exitUsage {
			t.Errorf("%s: exit %d, want usage", name, code)
		}
	}

	// A folder that is not allowed: the home directory, a protected one, and a path that is not there.
	for name, ws := range map[string]string{"home": ".", "ssh": ".ssh", "missing": "nowhere"} {
		code, stdout, stderr := runCLI(t, "register", "--assembly", "asm-1", "--work", "w-"+name, "--owner", "owner", "--workspace", ws)
		resp := answerOf(t, stdout)
		if code != exitRefused || resp.Error == nil || resp.Error.Code != workapi.CodeWorkspaceUnusable {
			t.Errorf("%s: exit %d, answer %+v", name, code, resp.Error)
		}
		if strings.Contains(stdout+stderr, rig.home) {
			t.Errorf("%s: the output names the path", name)
		}
		if _, err := rig.store.Load(context.Background(), "w-"+name); err == nil {
			t.Errorf("%s: a work was registered with a refused folder", name)
		}
	}
	if code, _, _ := runCLI(t, "register", "--assembly", "missing", "--work", "w9", "--owner", "owner"); code != exitFailure {
		t.Errorf("a failing fetch: exit %d, want failure", code)
	}
}

// TestDutyFromTheCLIIsIdempotentAndNeedsASlot checks N7 through the CLI and the socket: the event reaches the duty slot
// once also when sent again, and a work without a duty role is refused with its code.
func TestDutyFromTheCLIIsIdempotentAndNeedsASlot(t *testing.T) {
	rig := startCore(t, staticAssembly{})
	ctx := context.Background()
	if code, out, errOut := runCLI(t, "register", "--assembly", "asm-1", "--work", "w1", "--owner", "owner"); code != exitOK {
		t.Fatalf("register: %d %s %s", code, out, errOut)
	}
	for i := range 2 {
		code, out, errOut := runCLI(t, "duty", "--work", "w1", "--event-id", "alert-1", "--text", "disk is full")
		if code != exitOK {
			t.Fatalf("duty %d: exit %d, %s %s", i, code, out, errOut)
		}
		if replayed := answerOf(t, out).Receipt.Replayed; replayed != (i == 1) {
			t.Fatalf("duty %d: replayed=%v", i, replayed)
		}
	}
	st, err := rig.store.Load(ctx, "w1")
	if err != nil || len(st.Items) != 1 || st.Items[0].AssigneeID != "lead" || st.Items[0].Role != "coordinator" || st.Items[0].AuthorID != workruntime.DutyAuthorID {
		t.Fatalf("items after two sends: %+v, %v", st.Items, err)
	}

	if code, _, _ := runCLI(t, "duty", "--work", "w1", "--event-id", "x"); code != exitUsage {
		t.Fatalf("duty without a text: exit %d", code)
	}
	other := startCore(t, staticAssembly{noDuty: true})
	if code, _, _ := runCLI(t, "register", "--assembly", "asm-2", "--work", "w2", "--owner", "owner"); code != exitOK {
		t.Fatal("register without a duty role")
	}
	code, out, _ := runCLI(t, "duty", "--work", "w2", "--event-id", "alert-1", "--text", "x")
	if resp := answerOf(t, out); code != exitRefused || resp.Error == nil || resp.Error.Code != workapi.CodeNoDuty {
		t.Fatalf("duty without a slot: exit %d, %+v", code, resp.Error)
	}
	if st, _ := other.store.Load(ctx, "w2"); len(st.Items) != 0 {
		t.Fatal("a refused duty event created an item")
	}
}

// TestWorkspaceAnswersByTheContainerIDOfTheRegistration checks N6 over the whole path: the CLI registers a work with a
// folder, the delivery confirms the registration with Core through the mode bridge and stores the container id of the
// answer, and the host worker's call by that container id returns the real path and the mode. A folder swapped for a
// link to a protected directory afterwards is refused at the next call.
func TestWorkspaceAnswersByTheContainerIDOfTheRegistration(t *testing.T) {
	rig := startCore(t, staticAssembly{})
	ctx := context.Background()
	if code, out, errOut := runCLI(t, "register", "--assembly", "asm-1", "--work", "w1", "--owner", "owner", "--workspace", "proj"); code != exitOK {
		t.Fatalf("register: %d %s %s", code, out, errOut)
	}
	proj := filepath.Join(rig.home, "proj")
	if _, err := rig.client.Workspace(ctx, "container-w1"); err == nil {
		t.Fatal("the container was known before Core confirmed the registration")
	}

	core := &fakeCore{}
	srv := core.serve(t)
	bridge, err := newModeBridge(machinehttp.NewClient(srv.URL, 2*time.Second, routeSigner{}), "host-1", rig.store, rig.store)
	if err != nil {
		t.Fatal(err)
	}
	deliver := workruntime.NewDeliver(rig.store, rig.store, bridge, nil, workruntime.NewRecordResult(rig.store))
	if res, err := deliver.Execute(ctx); err != nil || len(res.Failed) != 0 {
		t.Fatalf("deliver: failed %+v, err %v", res.Failed, err)
	}
	if got := core.registerBody(t); got["workspaceMode"] != "write" {
		t.Fatalf("registered with %v, want write", got)
	}
	got, err := rig.client.Workspace(ctx, "container-w1")
	if err != nil || got.RealPath != proj || got.Mode != workbridgev1.WorkspaceWrite {
		t.Fatalf("workspace: %+v, %v", got, err)
	}

	// The registered folder is replaced by a link to ~/.ssh between two runs.
	if err := os.Rename(proj, proj+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(rig.home, ".ssh"), proj); err != nil {
		t.Fatal(err)
	}
	_, err = rig.client.Workspace(ctx, "container-w1")
	var remote *workapi.RemoteError
	if !errors.As(err, &remote) || remote.Code != workapi.CodeWorkspaceUnusable || strings.Contains(err.Error(), rig.home) {
		t.Fatalf("workspace after the swap: %v", err)
	}
}

// TestStateCommandShowsTheRoleAndTheHeldReason checks that `workcore state` prints the role of an item and, for a running
// item the executor holds, the reason of the executor.
func TestStateCommandShowsTheRoleAndTheHeldReason(t *testing.T) {
	rig := startCore(t, staticAssembly{})
	if code, out, errOut := runCLI(t, "register", "--assembly", "asm-1", "--work", "w1", "--owner", "owner"); code != exitOK {
		t.Fatalf("register: %d %s %s", code, out, errOut)
	}
	if code, out, errOut := runCLI(t, "duty", "--work", "w1", "--event-id", "e1", "--text", "look at the disk"); code != exitOK {
		t.Fatalf("duty: %d %s %s", code, out, errOut)
	}
	ctx := context.Background()
	if _, err := testSchedule(rig.store).Execute(ctx, workruntime.ScheduleRequest{WorkID: "w1", Origin: threadcore.OriginSystem}); err != nil {
		t.Fatal(err)
	}
	st, _ := rig.store.Load(ctx, "w1")
	if len(st.Attempts) != 1 {
		t.Fatalf("attempts: %d", len(st.Attempts))
	}
	rig.notes.Set(st.Attempts[0].ExecutionRequestID, "capability_missing:mcp:devops:logs.read")
	code, out, _ := runCLI(t, "state", "--work", "w1")
	resp := answerOf(t, out)
	if code != exitOK || resp.State == nil || len(resp.State.Items) != 1 {
		t.Fatalf("state: exit %d, %s", code, out)
	}
	if it := resp.State.Items[0]; it.Role != "coordinator" || it.State != "running" || it.WaitDetail != "capability_missing:mcp:devops:logs.read" {
		t.Fatalf("item = %+v", it)
	}
	if !strings.Contains(out, `"role": "coordinator"`) || !strings.Contains(out, "capability_missing:mcp:devops:logs.read") {
		t.Fatalf("the printed state does not show them: %s", out)
	}
}

// TestUsageNamesTheNewCommands checks that the help text names the assembly registration and the duty command.
func TestUsageNamesTheNewCommands(t *testing.T) {
	code, out, _ := runCLI(t, "help")
	if code != exitOK || !strings.Contains(out, "--assembly REV") || !strings.Contains(out, "duty      send a duty event") {
		t.Fatalf("help: exit %d", code)
	}
}
