package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/clock"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// routeSigner marks the route class of a request, the way the personal signer does for the test server.
type routeSigner struct{}

// Sign sets the route class as a header.
func (routeSigner) Sign(r *http.Request, route string) error {
	r.Header.Set("X-Route", route)
	return nil
}

// recordedCall is one request the fake Core received.
type recordedCall struct {
	path string
	body string
}

// fakeCore records the requests and answers a registration with its own work and revision, and an assembly fetch with
// the answer the test sets.
type fakeCore struct {
	mu       sync.Mutex
	calls    []recordedCall
	assembly func(w http.ResponseWriter)
	// capabilities are the protocol capabilities the answer to a registration names.
	capabilities []string
}

// serve starts the test server.
func (f *fakeCore) serve(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.calls = append(f.calls, recordedCall{path: r.URL.Path, body: string(raw)})
		f.mu.Unlock()
		if strings.HasSuffix(r.URL.Path, "work:assembly") {
			f.assembly(w)
			return
		}
		var req workbridgev1.RegisterBody
		_ = json.Unmarshal(raw, &req)
		machinehttp.WriteJSON(w, http.StatusOK, workbridgev1.RegisterResponse{Header: wire.V1(), WorkID: req.WorkID, ConfigRevision: req.ConfigRevision, ContainerID: "container-" + req.WorkID, CoreCapabilities: f.capabilities})
	}))
	t.Cleanup(srv.Close)
	return srv
}

// registerBody returns the decoded body of the last registration the Core received.
func (f *fakeCore) registerBody(t *testing.T) map[string]any {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	var body map[string]any
	if err := json.Unmarshal([]byte(f.calls[len(f.calls)-1].body), &body); err != nil {
		t.Fatal(err)
	}
	return body
}

// TestRegistrationCarriesTheStoredFolderModeAndNeverThePath checks item 10 and F7: each work registers with the mode its
// store row holds, a work with no row registers with no mode as it did before B4, and no request body names a path.
func TestRegistrationCarriesTheStoredFolderModeAndNeverThePath(t *testing.T) {
	ctx := context.Background()
	store, err := worksqlite.Open(ctx, t.TempDir()+"/data", clock.NewSystem())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	const secret = "/Users/someone/secret-project"
	for id, mode := range map[string]string{"w-write": "write", "w-read": "read", "w-none": "none"} {
		path := secret
		if mode == "none" {
			path = ""
		}
		if err := store.SetFolder(ctx, id, path, mode); err != nil {
			t.Fatal(err)
		}
	}
	core := &fakeCore{}
	srv := core.serve(t)
	bridge, err := newModeBridge(machinehttp.NewClient(srv.URL, 2*time.Second, routeSigner{}), "host-1", store, store)
	if err != nil {
		t.Fatal(err)
	}

	for id, want := range map[string]any{"w-write": "write", "w-read": "read", "w-none": "none", "w-legacy": nil} {
		w := work.Work{
			ID: id, OwnerID: "owner", RepresentativeID: "alice", ConfigRevision: "rev-1",
			Participants: []work.Participant{{ID: "alice", AgentID: "agent-a"}},
		}
		if err := bridge.Register(ctx, w); err != nil {
			t.Fatalf("register %s: %v", id, err)
		}
		if got := core.registerBody(t)["workspaceMode"]; got != want {
			t.Errorf("%s registered with mode %v, want %v", id, got, want)
		}
		if found, ok, err := store.WorkByContainer(ctx, "container-"+id); err != nil || !ok || found != id {
			t.Errorf("%s: the container id of the answer was not stored (%q, %v, %v)", id, found, ok, err)
		}
	}
	if err := bridge.Rebind(ctx, work.Work{ID: "w-read", OwnerID: "owner", RepresentativeID: "alice", ConfigRevision: "rev-1", Participants: []work.Participant{{ID: "alice", AgentID: "agent-a"}}}); err != nil {
		t.Fatal(err)
	}
	if body := core.registerBody(t); body["workspaceMode"] != "read" || body["rebind"] != true {
		t.Errorf("rebind body: %v", body)
	}
	core.mu.Lock()
	defer core.mu.Unlock()
	for _, c := range core.calls {
		if strings.Contains(c.body, "someone") || strings.Contains(c.body, "secret-project") {
			t.Errorf("a request body names the folder path: %s", c.body)
		}
	}
}

// TestAssemblyClientAsksTheHostRouteAndMapsRefusals checks the fetch of the assembly revision: the revision goes in the
// body of the host route, the answer is decoded, a refusal of Core that will not change is a final refusal with its
// code, and a server error is not final.
func TestAssemblyClientAsksTheHostRouteAndMapsRefusals(t *testing.T) {
	ctx := context.Background()
	core := &fakeCore{assembly: func(w http.ResponseWriter) {
		machinehttp.WriteJSON(w, http.StatusOK, workbridgev1.AssemblyResponse{Header: wire.V1(), Revision: "asm-1", RepresentativeID: "lead", MaxReviewRounds: 1})
	}}
	srv := core.serve(t)
	client := &assemblyClient{client: machinehttp.NewClient(srv.URL, 2*time.Second, routeSigner{}), host: "host-1"}

	resp, err := client.Assembly(ctx, "", "asm-1")
	if err != nil || resp.Revision != "asm-1" || resp.RepresentativeID != "lead" || resp.MaxReviewRounds != 1 {
		t.Fatalf("assembly: %+v, %v", resp, err)
	}
	if got := core.calls[0]; !strings.HasSuffix(got.path, "/hosts/host-1/work:assembly") || !strings.Contains(got.body, `"revision":"asm-1"`) || strings.Contains(got.body, "workId") {
		t.Fatalf("request: %+v", got)
	}
	// A fetch that names its work sends the work id in the body (IMPL-071, D-138), beside the revision.
	if resp, err := client.Assembly(ctx, "work-1", "asm-1"); err != nil || resp.Revision != "asm-1" {
		t.Fatalf("named work: %+v, %v", resp, err)
	}
	if got := core.calls[1]; !strings.Contains(got.body, `"workId":"work-1"`) || !strings.Contains(got.body, `"revision":"asm-1"`) {
		t.Fatalf("named work request: %+v", got)
	}

	core.assembly = func(w http.ResponseWriter) {
		machinehttp.WriteError(w, wire.NewError(wire.CodeNotFound, "no such revision"))
	}
	_, err = client.Assembly(ctx, "", "other")
	if refused, ok := errors.AsType[*workstate.RefusedError](err); !ok || refused.Reason != string(wire.CodeNotFound) {
		t.Fatalf("a missing revision: %v", err)
	}
	core.assembly = func(w http.ResponseWriter) {
		machinehttp.WriteError(w, wire.NewError(wire.CodeInternal, ""))
	}
	_, err = client.Assembly(ctx, "", "other")
	if _, final := errors.AsType[*workstate.RefusedError](err); err == nil || final {
		t.Fatalf("a server error: %v (must not be final)", err)
	}
}

// TestRegistrationRecordsTheCooperationOfCoreForTheWork checks K117: the capability named in the answer to the registration
// of a work is stored for that work and for no other, a Core that names none leaves it off, and a later answer without it
// does not take it back.
func TestRegistrationRecordsTheCooperationOfCoreForTheWork(t *testing.T) {
	ctx := context.Background()
	store, err := worksqlite.Open(ctx, t.TempDir()+"/data", clock.NewSystem())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	register := workruntime.NewRegisterWork(store)
	works := map[string]work.Work{}
	for _, id := range []string{"w-coop", "w-plain"} {
		w := work.Work{
			ID: id, OwnerID: "owner", RepresentativeID: "alice", ConfigRevision: "rev-1",
			Participants: []work.Participant{{ID: "alice", AgentID: "agent-a"}},
			Limits:       work.Limits{MaxParallelPerParticipant: 1, MaxAttempts: 2},
		}
		works[id] = w
		if _, err := register.Execute(ctx, workruntime.RegisterWorkRequest{CommandID: "reg-" + id, Origin: threadcore.OriginSystem, Work: w}); err != nil {
			t.Fatal(err)
		}
	}
	core := &fakeCore{capabilities: []string{workbridgev1.CapabilityWorkCoop}}
	srv := core.serve(t)
	bridge, err := newModeBridge(machinehttp.NewClient(srv.URL, 2*time.Second, routeSigner{}), "host-1", store, store)
	if err != nil {
		t.Fatal(err)
	}
	if err := bridge.Register(ctx, works["w-coop"]); err != nil {
		t.Fatal(err)
	}
	core.capabilities = nil
	if err := bridge.Register(ctx, works["w-plain"]); err != nil {
		t.Fatal(err)
	}
	if err := bridge.Register(ctx, works["w-coop"]); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]bool{"w-coop": true, "w-plain": false} {
		st, err := store.Load(ctx, id)
		if err != nil || st.Work.Coop != want {
			t.Errorf("%s: coop %v (%v), want %v", id, st.Work.Coop, err, want)
		}
	}
}
