package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// orchestratorStub is the Orchestrator side of the host routes: one pending creation, the assembly revision, and the
// failure reports it receives.
type orchestratorStub struct {
	mu       sync.Mutex
	assembly workbridgev1.AssemblyResponse
	// known and caps are the capabilities Core hands out with the creation, as it reads them from the registration of the host.
	known bool
	caps  []string
	// loginKnown, required and loggedIn are the provider reading Core hands out; loginKnown false is a Core that cannot read it.
	loginKnown bool
	required   []string
	loggedIn   []string
	failed     []workbridgev1.CreationFailBody
	paths      []string
}

// ServeHTTP answers the three host routes the creation loop uses.
func (o *orchestratorStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.paths = append(o.paths, r.URL.Path)
	raw, _ := io.ReadAll(r.Body)
	switch {
	case strings.HasSuffix(r.URL.Path, "/work:creations:fail"):
		var body workbridgev1.CreationFailBody
		_ = json.Unmarshal(raw, &body)
		o.failed = append(o.failed, body)
		machinehttp.WriteJSON(w, http.StatusOK, workbridgev1.CreationFailResponse{Header: wire.V1(), WorkID: body.WorkID, Attempt: body.Attempt, State: "failed"})
	case strings.HasSuffix(r.URL.Path, "/work:creations"):
		machinehttp.WriteJSON(w, http.StatusOK, workbridgev1.CreationsResponse{Header: wire.V1(), Creations: []workbridgev1.Creation{
			{
				WorkID: "work-1", Attempt: 1, AssemblyRevisionID: "asm-1", ContainerID: "c-1", OwnerID: "owner-7", LeaseUntil: "2026-11-03T10:00:00Z", CapabilitiesKnown: o.known, Capabilities: o.caps,
				LoginKnown: o.loginKnown, RequiredProviders: o.required, LoggedInProviders: o.loggedIn,
			},
		}})
	case strings.HasSuffix(r.URL.Path, "/work:assembly"):
		resp := o.assembly
		resp.Header = wire.V1()
		resp.Revision = "asm-1"
		machinehttp.WriteJSON(w, http.StatusOK, resp)
	default:
		machinehttp.WriteError(w, wire.NewError(wire.CodeNotFound, "no route"))
	}
}

// productionLoop builds the creation loop the way serve does: coreExecutor over the signed client and creationsOf, against
// the Orchestrator stub, which hands out the creation with the capabilities given (known false: Core could not read them).
func productionLoop(t *testing.T, asm workbridgev1.AssemblyResponse, known bool, caps ...string) (*creationLoop, *orchestratorStub, *worksqlite.Store) {
	t.Helper()
	stub := &orchestratorStub{assembly: asm, known: known, caps: caps, loginKnown: true}
	srv := httptest.NewServer(stub)
	t.Cleanup(srv.Close)
	h := openCreationHost(t, secureDir(t), stubAssemblies{})
	cfg := config.WorkCoreConfig{HostID: "host-1", OrchURL: srv.URL, BridgeTimeout: 2 * time.Second}
	link, err := coreExecutor(routeSigner{}, cfg, h.store)
	if err != nil {
		t.Fatal(err)
	}
	assemblies := workruntime.NewRegisterAssembly(link.asm, workruntime.NewRegisterWork(h.store), h.store, h.store, workruntime.FolderPolicy{UID: os.Getuid()})
	loop, err := creationsOf(link, cfg, time.Second, h.store, assemblies, slog.New(slog.DiscardHandler))
	if err != nil || loop == nil {
		t.Fatalf("creations loop: %v (nil %v)", err, loop == nil)
	}
	return loop, stub, h.store
}

// writeAssembly is an assembly whose executor role writes in a folder.
func writeAssembly() workbridgev1.AssemblyResponse {
	return workbridgev1.AssemblyResponse{
		RepresentativeID: "lead",
		Participants:     []workbridgev1.AssemblyParticipant{{ParticipantID: "lead", AgentID: "agent-l", Roles: []string{"executor"}, DefaultRole: "executor"}},
		Roles:            []workbridgev1.AssemblyRole{{Key: "executor", Workspace: workbridgev1.WorkspaceWrite}},
	}
}

// TestProductionCompositionFailsACreationWhoseCapabilityIsMissing runs the composition of serve against the host routes:
// the revision needs workspace.write, Core says the host announced workspace.read only, and the result is a failure report
// capability_missing sent to the Orchestrator, with no work built.
func TestProductionCompositionFailsACreationWhoseCapabilityIsMissing(t *testing.T) {
	ctx := context.Background()
	loop, stub, store := productionLoop(t, writeAssembly(), true, workbridgev1.CapabilityWorkspaceRead)
	loop.pass(ctx, slog.New(slog.DiscardHandler))
	if len(stub.failed) != 1 || stub.failed[0] != (workbridgev1.CreationFailBody{WorkID: "work-1", Attempt: 1, Code: workbridgev1.CreationFailCapabilityMissing}) {
		t.Fatalf("reported %+v on %v", stub.failed, stub.paths)
	}
	if _, err := store.Load(ctx, "work-1"); !errors.Is(err, workstate.ErrUnknownWork) {
		t.Fatalf("a work was built on a computer without the capability: %v", err)
	}
}

// TestProductionCompositionWaitsWhileTheCapabilitiesAreUnknown checks the fail-closed side: when Core could not read
// the announcement of the host, a creation that needs a folder capability is neither built nor reported failed, so it is asked again.
func TestProductionCompositionWaitsWhileTheCapabilitiesAreUnknown(t *testing.T) {
	ctx := context.Background()
	loop, stub, store := productionLoop(t, writeAssembly(), false)
	loop.pass(ctx, slog.New(slog.DiscardHandler))
	if len(stub.failed) != 0 {
		t.Fatalf("a creation was failed on unknown capabilities: %+v", stub.failed)
	}
	if _, err := store.Load(ctx, "work-1"); !errors.Is(err, workstate.ErrUnknownWork) {
		t.Fatalf("a work was built on unknown capabilities: %v", err)
	}
}

// TestProductionCompositionBuildsACreationThatNeedsNoCapability checks that an assembly with no folder role is built
// without Core knowing the announcement, for the owner Core named.
func TestProductionCompositionBuildsACreationThatNeedsNoCapability(t *testing.T) {
	ctx := context.Background()
	chat := writeAssembly()
	chat.Roles[0].Workspace = workbridgev1.WorkspaceNone
	loop, stub, store := productionLoop(t, chat, false)
	loop.pass(ctx, slog.New(slog.DiscardHandler))
	st, err := store.Load(ctx, "work-1")
	if err != nil || st.Work.OwnerID != "owner-7" || len(stub.failed) != 0 {
		t.Fatalf("work %+v err %v reported %+v", st.Work, err, stub.failed)
	}
}

// TestProductionCompositionBuildsWhenTheCapabilityIsAnnouncedAndTheFolderChosen checks the whole path of a folder
// assembly: Core says the host announced workspace.write, the owner chose the folder, and the creation builds with it.
func TestProductionCompositionBuildsWhenTheCapabilityIsAnnouncedAndTheFolderChosen(t *testing.T) {
	ctx := context.Background()
	loop, stub, store := productionLoop(t, writeAssembly(), true, workbridgev1.CapabilityWorkspaceWrite)
	folder, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetFolder(ctx, "work-1", folder, workbridgev1.WorkspaceWrite); err != nil {
		t.Fatal(err)
	}
	loop.pass(ctx, slog.New(slog.DiscardHandler))
	if _, err := store.Load(ctx, "work-1"); err != nil || len(stub.failed) != 0 {
		t.Fatalf("work err %v, reported %+v", err, stub.failed)
	}
}

// TestProductionCompositionFailsACreationWhoseProviderHasNoLogin checks the provider login through the composition: Core
// reads that the assembly needs codex and the computer is logged in to claude only, so the fail route gets
// provider_login_missing and nothing is built.
func TestProductionCompositionFailsACreationWhoseProviderHasNoLogin(t *testing.T) {
	ctx := context.Background()
	chat := writeAssembly()
	chat.Roles[0].Workspace = workbridgev1.WorkspaceNone
	loop, stub, store := productionLoop(t, chat, true)
	// The assembly needs codex alone; a mixed team with a login for one of its providers is built (IMPL-067 F-023).
	stub.required, stub.loggedIn = []string{"codex"}, []string{"claude"}
	loop.pass(ctx, slog.New(slog.DiscardHandler))
	if len(stub.failed) != 1 || stub.failed[0] != (workbridgev1.CreationFailBody{WorkID: "work-1", Attempt: 1, Code: workbridgev1.CreationFailProviderLogin}) {
		t.Fatalf("reported %+v on %v", stub.failed, stub.paths)
	}
	if _, err := store.Load(ctx, "work-1"); !errors.Is(err, workstate.ErrUnknownWork) {
		t.Fatalf("a work was built without the provider login: %v", err)
	}
}

// TestProductionCompositionWaitsWhenCoreCannotReadTheLogin checks that a Core which does not know the login state, and
// an old Core that sends none of the new fields, leave the creation waiting: nothing is built and nothing is sent.
func TestProductionCompositionWaitsWhenCoreCannotReadTheLogin(t *testing.T) {
	ctx := context.Background()
	chat := writeAssembly()
	chat.Roles[0].Workspace = workbridgev1.WorkspaceNone
	for name, legacy := range map[string]bool{"login unknown": false, "old Core without the fields": true} {
		t.Run(name, func(t *testing.T) {
			loop, stub, store := productionLoop(t, chat, !legacy)
			stub.loginKnown = false
			stub.required, stub.loggedIn = []string{"codex"}, nil
			loop.pass(ctx, slog.New(slog.DiscardHandler))
			if len(stub.failed) != 0 {
				t.Fatalf("a creation was failed on an unknown login: %+v", stub.failed)
			}
			if _, err := store.Load(ctx, "work-1"); !errors.Is(err, workstate.ErrUnknownWork) {
				t.Fatalf("a work was built on an unknown login: %v", err)
			}
		})
	}
}

// TestProductionCompositionBuildsWhenEveryProviderIsLoggedIn checks that all required providers logged in, and a role that
// needs no provider, pass the check.
func TestProductionCompositionBuildsWhenEveryProviderIsLoggedIn(t *testing.T) {
	ctx := context.Background()
	chat := writeAssembly()
	chat.Roles[0].Workspace = workbridgev1.WorkspaceNone
	for name, required := range map[string][]string{"all logged in": {"claude", "codex"}, "no provider needed": nil} {
		t.Run(name, func(t *testing.T) {
			loop, stub, store := productionLoop(t, chat, true)
			stub.required, stub.loggedIn = required, []string{"claude", "codex"}
			loop.pass(ctx, slog.New(slog.DiscardHandler))
			if _, err := store.Load(ctx, "work-1"); err != nil || len(stub.failed) != 0 {
				t.Fatalf("work err %v, reported %+v", err, stub.failed)
			}
		})
	}
}
