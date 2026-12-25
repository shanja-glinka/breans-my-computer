package workapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// fakeCommands records the command requests and answers with a fixed result.
type fakeCommands struct {
	mu   sync.Mutex
	seen []workruntime.CommandRequest
	res  workruntime.CommandResult
	err  error
}

func (f *fakeCommands) Execute(_ context.Context, req workruntime.CommandRequest) (workruntime.CommandResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seen = append(f.seen, req)
	return f.res, f.err
}

func (f *fakeCommands) last() workruntime.CommandRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.seen) == 0 {
		return workruntime.CommandRequest{}
	}
	return f.seen[len(f.seen)-1]
}

// fakeRegistrar records the registrations and echoes the work as the state.
type fakeRegistrar struct {
	mu   sync.Mutex
	seen []workruntime.RegisterWorkRequest
}

func (f *fakeRegistrar) Execute(_ context.Context, req workruntime.RegisterWorkRequest) (workruntime.CommandResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seen = append(f.seen, req)
	return workruntime.CommandResult{
		Receipt: workstate.Receipt{WorkID: req.Work.ID, CommandID: req.CommandID, Applied: true},
		State:   work.State{Work: req.Work},
	}, nil
}

func (f *fakeRegistrar) registered() []workruntime.RegisterWorkRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]workruntime.RegisterWorkRequest(nil), f.seen...)
}

// fakeStates answers Load and Projection for one work and refuses any other id as unregistered. Its projection is
// the one the test sets, and the active state when it sets none.
type fakeStates struct {
	st   work.State
	proj workstate.ProjectionStatus
}

func (f *fakeStates) Load(_ context.Context, workID string) (work.State, error) {
	if workID != f.st.Work.ID {
		return work.State{}, workstate.ErrUnknownWork
	}
	return f.st, nil
}

func (f *fakeStates) Projection(_ context.Context, workID string) (workstate.ProjectionStatus, error) {
	if workID != f.st.Work.ID {
		return workstate.ProjectionStatus{}, workstate.ErrUnknownWork
	}
	return f.proj, nil
}

// fakeCatalog lists fixed ids and counts the calls, so a test can prove that a use case was not reached.
type fakeCatalog struct {
	mu    sync.Mutex
	ids   []string
	calls int
}

func (f *fakeCatalog) Works(_ context.Context) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return f.ids, nil
}

func (f *fakeCatalog) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// startServer serves deps on a socket in a private temporary directory and returns the socket path.
// The cleanup closes the server and waits for Serve to return.
func startServer(t *testing.T, deps Deps) string {
	t.Helper()
	dir := shortDir(t)
	path := filepath.Join(dir, "workcore.sock")
	ctx, cancel := context.WithCancel(context.Background())
	srv, err := Listen(ctx, path, deps, 5*time.Second)
	if err != nil {
		cancel()
		t.Fatalf("listen: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		_ = srv.Close()
		if err := <-done; err != nil {
			t.Errorf("serve: %v", err)
		}
	})
	return path
}

func TestRoundTripCommandLoadAndWorks(t *testing.T) {
	at := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	cmds := &fakeCommands{res: workruntime.CommandResult{
		Receipt: workstate.Receipt{WorkID: "w1", CommandID: "c1", Applied: true, FirstSeq: 1, LastSeq: 1, At: at},
		State:   work.State{Work: work.Work{ID: "w1", OwnerID: "owner"}, NextSeq: 2},
	}}
	catalog := &fakeCatalog{ids: []string{"w1", "w2"}}
	path := startServer(t, Deps{
		Commands:  cmds,
		Registrar: &fakeRegistrar{},
		States:    &fakeStates{st: work.State{Work: work.Work{ID: "w1", OwnerID: "owner"}, NextSeq: 1}},
		Catalog:   catalog,
	})
	client := NewClient(path, 5*time.Second)
	ctx := context.Background()

	resp, err := client.Do(ctx, workv1.Request{
		Op: "assign", WorkID: "w1", CommandID: "c1", Actor: "owner",
		Payload: json.RawMessage(`{"item_id":"i1","assignee_id":"alice","expected_revision":3}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Error != nil || resp.Receipt == nil || !resp.Receipt.Applied || resp.Receipt.At == "" {
		t.Fatalf("command answer: %+v", resp)
	}
	got := cmds.last()
	in, ok := got.Op.(work.AssignInput)
	if !ok || in.ItemID != "i1" || in.AssigneeID != "alice" || in.ExpectedRevision != 3 {
		t.Fatalf("assign input: %#v", got.Op)
	}
	if got.WorkID != "w1" || got.CommandID != "c1" || got.Actor != "owner" || got.Origin != threadcore.OriginHuman {
		t.Fatalf("command request: %+v", got)
	}

	load, err := client.Do(ctx, workv1.Request{Op: workv1.OpLoad, WorkID: "w1"})
	if err != nil || load.Error != nil || load.State == nil || load.State.Work.OwnerID != "owner" {
		t.Fatalf("load: %+v, %v", load, err)
	}

	list, err := client.Do(ctx, workv1.Request{Op: workv1.OpWorks})
	if err != nil || list.Error != nil || len(list.Works) != 2 || list.Works[1] != "w2" {
		t.Fatalf("works: %+v, %v", list, err)
	}
}

func TestRegisterWorkTakesTheWorkIDAndPayload(t *testing.T) {
	reg := &fakeRegistrar{}
	client := NewClient(startServer(t, Deps{Commands: &fakeCommands{}, Registrar: reg, States: &fakeStates{}, Catalog: &fakeCatalog{}}), 5*time.Second)
	ctx := context.Background()

	resp, err := client.Do(ctx, workv1.Request{
		Op: workv1.OpRegisterWork, WorkID: "w1", CommandID: "r1",
		Payload: json.RawMessage(`{"owner_id":"owner","participants":[{"id":"alice","agent_id":"a"}],"limits":{"max_parallel_per_participant":1,"max_attempts":3}}`),
	})
	if err != nil || resp.Error != nil || resp.Receipt == nil {
		t.Fatalf("register: %+v, %v", resp, err)
	}
	regs := reg.registered()
	if len(regs) != 1 || regs[0].Work.ID != "w1" || regs[0].Work.OwnerID != "owner" || len(regs[0].Work.Participants) != 1 || regs[0].Work.Limits.MaxAttempts != 3 || regs[0].CommandID != "r1" {
		t.Fatalf("registered: %+v", regs)
	}

	bad, err := client.Do(ctx, workv1.Request{Op: workv1.OpRegisterWork, WorkID: "w1", CommandID: "r2", Payload: json.RawMessage(`{"id":"w9","owner_id":"owner"}`)})
	if err != nil || bad.Error == nil || bad.Error.Code != workv1.CodeInvalidRequest {
		t.Fatalf("payload id of another work: %+v, %v", bad, err)
	}
}

func TestUnknownVersionIsRefusedBeforeAnyOperation(t *testing.T) {
	catalog := &fakeCatalog{ids: []string{"w1"}}
	path := startServer(t, Deps{Commands: &fakeCommands{}, Registrar: &fakeRegistrar{}, States: &fakeStates{}, Catalog: catalog})
	resp, err := NewClient(path, 5*time.Second).Do(context.Background(), workv1.Request{V: workv1.Version + 1, Op: workv1.OpWorks})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Error == nil || resp.Error.Code != workv1.CodeUnsupportedContract {
		t.Fatalf("version answer: %+v", resp)
	}
	if catalog.count() != 0 {
		t.Fatal("a request of another version reached a use case")
	}
}

func TestRefusalKeepsCodeReceiptAndCurrentState(t *testing.T) {
	cmds := &fakeCommands{
		res: workruntime.CommandResult{
			Receipt: workstate.Receipt{WorkID: "w1", CommandID: "c1", Refusal: "stale_revision"},
			State:   work.State{Work: work.Work{ID: "w1"}, Items: []work.Item{{ID: "i1", Revision: 4}}},
		},
		err: fmt.Errorf("apply: %w", work.StaleRevisionError{Current: work.Item{ID: "i1", Revision: 4}}),
	}
	path := startServer(t, Deps{Commands: cmds, Registrar: &fakeRegistrar{}, States: &fakeStates{}, Catalog: &fakeCatalog{}})
	resp, err := NewClient(path, 5*time.Second).Do(context.Background(), workv1.Request{
		Op: "assign", WorkID: "w1", CommandID: "c1", Actor: "owner",
		Payload: json.RawMessage(`{"item_id":"i1","assignee_id":"alice","expected_revision":3}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Error == nil || resp.Error.Code != "stale_revision" {
		t.Fatalf("error: %+v", resp.Error)
	}
	if resp.Receipt == nil || resp.Receipt.Applied || resp.Receipt.Refusal != "stale_revision" {
		t.Fatalf("receipt: %+v", resp.Receipt)
	}
	if len(resp.Touched) != 1 || resp.Touched[0].ID != "i1" || resp.Touched[0].Revision != 4 || resp.State != nil {
		t.Fatalf("touched items of the refusal: %+v, state %+v", resp.Touched, resp.State)
	}
}

func TestFailureCodesAndHiddenInternalDetail(t *testing.T) {
	cases := []struct {
		name string
		err  error
		code string
	}{
		{"conflict", work.ErrConflict, "conflict"},
		{"invalid", fmt.Errorf("command: %w", work.ErrInvalid), "invalid"},
		{"fingerprint", workstate.ErrFingerprintMismatch, workv1.CodeFingerprintMismatch},
		{"unknown work", workstate.ErrUnknownWork, workv1.CodeUnknownWork},
		{"unknown op", fmt.Errorf("x: %w", errUnknownOp), workv1.CodeUnknownOp},
		{"invalid payload", fmt.Errorf("x: %w", errInvalidPayload), workv1.CodeInvalidRequest},
		{"timeout", context.DeadlineExceeded, workv1.CodeTimeout},
		{"infrastructure", errors.New("open /private/secret/work.db: disk I/O error"), workv1.CodeInternal},
	}
	for _, c := range cases {
		got := failure(c.err)
		if got.Code != c.code {
			t.Errorf("%s: code %q, want %q", c.name, got.Code, c.code)
		}
		if c.code == workv1.CodeInternal && (strings.Contains(got.Message, "secret") || strings.Contains(got.Message, "work.db")) {
			t.Errorf("%s: internal message leaks detail: %q", c.name, got.Message)
		}
	}
}

func TestOversizedRequestIsRefused(t *testing.T) {
	path := startServer(t, Deps{Commands: &fakeCommands{}, Registrar: &fakeRegistrar{}, States: &fakeStates{}, Catalog: &fakeCatalog{}})
	big := strings.Repeat("a", MaxRequestBytes)
	resp, err := NewClient(path, 5*time.Second).Do(context.Background(), workv1.Request{Op: workv1.OpWorks, Payload: json.RawMessage(`"` + big + `"`)})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Error == nil || resp.Error.Code != workv1.CodeRequestTooLarge {
		t.Fatalf("oversized answer: %+v", resp)
	}
}

func TestUnknownOpAndUnknownPayloadFieldAreRefused(t *testing.T) {
	path := startServer(t, Deps{Commands: &fakeCommands{}, Registrar: &fakeRegistrar{}, States: &fakeStates{}, Catalog: &fakeCatalog{}})
	client := NewClient(path, 5*time.Second)
	ctx := context.Background()

	unknown, err := client.Do(ctx, workv1.Request{Op: "explode", WorkID: "w1", CommandID: "c1"})
	if err != nil || unknown.Error == nil || unknown.Error.Code != workv1.CodeUnknownOp {
		t.Fatalf("unknown op: %+v, %v", unknown, err)
	}
	misspelt, err := client.Do(ctx, workv1.Request{Op: "assign", WorkID: "w1", CommandID: "c2", Payload: json.RawMessage(`{"item_id":"i1","assignee":"x"}`)})
	if err != nil || misspelt.Error == nil || misspelt.Error.Code != workv1.CodeInvalidRequest {
		t.Fatalf("unknown payload field: %+v, %v", misspelt, err)
	}
}

func TestNonJSONRequestIsInvalid(t *testing.T) {
	path := startServer(t, Deps{Commands: &fakeCommands{}, Registrar: &fakeRegistrar{}, States: &fakeStates{}, Catalog: &fakeCatalog{}})
	var d net.Dialer
	conn, err := d.DialContext(context.Background(), "unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.Write([]byte("not json")); err != nil {
		t.Fatal(err)
	}
	if err := conn.(*net.UnixConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(conn)
	if err != nil {
		t.Fatal(err)
	}
	var resp workv1.Response
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("answer %q: %v", raw, err)
	}
	if resp.Error == nil || resp.Error.Code != workv1.CodeInvalidRequest {
		t.Fatalf("answer: %+v", resp)
	}
}
