package hostworker

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync"
	"testing"
	"time"

	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

type registryOnlyLink struct{ in, out chan ws1.Frame }

func (c registryOnlyLink) Read(ctx context.Context) (ws1.Frame, error) {
	select {
	case f := <-c.in:
		return f, nil
	case <-ctx.Done():
		return ws1.Frame{}, ctx.Err()
	}
}

func (c registryOnlyLink) Write(ctx context.Context, f ws1.Frame) error {
	select {
	case c.out <- f:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (registryOnlyLink) Close(string) error { return nil }

type localRegistry struct{}

func (localRegistry) Report() (int, []ws1.Variable, error) {
	return 9, []ws1.Variable{{Name: "SERVICE_TOKEN"}}, nil
}

func (localRegistry) Handle(_ context.Context, in ws1.VariablesRequest) ws1.VariablesReply {
	if in.Op != ws1.VariablesStatus {
		return ws1.VariablesReply{Refusal: "invalid"}
	}
	return ws1.VariablesReply{Revision: 9}
}

func TestComputerVariableLinkWithoutTerminal(t *testing.T) {
	m := NewDeviceLink(nil, t.TempDir(), slog.Default())
	m.UseDevices(everyAccess{})
	if new(WorkSessions).UseVariables(localRegistry{}) {
		t.Fatal("registry announced on a disallowed link")
	}
	if !m.UseVariables(localRegistry{}) {
		t.Fatal("registry missing on a device-only link")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	c := registryOnlyLink{make(chan ws1.Frame, 2), make(chan ws1.Frame, 4)}
	done := make(chan struct{})
	go func() { defer close(done); m.serve(ctx, c) }()
	defer func() { cancel(); <-done; m.tracked.Wait() }()
	raw, err := json.Marshal(ws1.VariablesRequest{Op: ws1.VariablesStatus})
	if err != nil {
		t.Fatal(err)
	}
	c.in <- ws1.Frame{Type: ws1.FrameInput}
	c.in <- ws1.Frame{Type: ws1.FrameVariables, CommandID: "request", Data: string(raw)}
	ready, reported, answered := false, false, false
	for !ready || !reported || !answered {
		select {
		case <-ctx.Done():
			t.Fatal("missing registry response")
		case f := <-c.out:
			if !ready && f.Type != ws1.FrameRegistryReady {
				t.Fatal("registry readiness must precede all other traffic")
			}
			switch f.Type {
			case ws1.FrameRegistryReady:
				ready = f.Variables && f.Devices
			case ws1.FrameVariableReport:
				var r ws1.VariableReport
				reported = json.Unmarshal([]byte(f.Data), &r) == nil && r.Revision == 9 && len(r.Variables) == 1 && r.Variables[0].Name == "SERVICE_TOKEN"
			case ws1.FrameVariables:
				var r ws1.VariablesReply
				answered = f.CommandID == "request" && json.Unmarshal([]byte(f.Data), &r) == nil && r.Revision == 9
			default:
				t.Fatalf("unexpected terminal traffic %s", f.Type)
			}
		}
	}
}

type waitingRegistry struct {
	localRegistry
	started, cancelled, release chan struct{}
}

func (r waitingRegistry) Handle(ctx context.Context, in ws1.VariablesRequest) ws1.VariablesReply {
	if in.Op != ws1.VariablesSet {
		return r.localRegistry.Handle(ctx, in)
	}
	close(r.started)
	<-ctx.Done()
	close(r.cancelled)
	<-r.release
	return ws1.VariablesReply{Refusal: ws1.DevicesRefusedStore}
}

func TestComputerVariableCancellationAcknowledgesOnlyAfterSettlement(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	r := waitingRegistry{localRegistry{}, make(chan struct{}), make(chan struct{}), make(chan struct{})}
	m := NewDeviceLink(nil, t.TempDir(), slog.Default())
	m.UseVariables(r)
	m.out = make(chan ws1.Frame, 2)
	var requests variableRequests
	var wg sync.WaitGroup
	defer wg.Wait()
	defer close(r.release)
	defer cancel()
	requests.handle(ctx, m, ws1.Frame{Type: ws1.FrameVariables, CommandID: "write", Data: `{"op":"set"}`}, &wg, cancel)
	select {
	case <-r.started:
	case <-ctx.Done():
		t.Fatal("write did not start")
	}
	requests.handle(ctx, m, ws1.Frame{Type: ws1.FrameVariableCancel, CommandID: "write"}, &wg, cancel)
	select {
	case <-r.cancelled:
	case <-ctx.Done():
		t.Fatal("no request cancellation")
	}
	requests.handle(ctx, m, ws1.Frame{Type: ws1.FrameVariables, CommandID: "status", Data: `{"op":"status"}`}, &wg, cancel)
	select {
	case f := <-m.out:
		if f.CommandID != "status" {
			t.Fatal("early acknowledgement")
		}
	case <-ctx.Done():
		t.Fatal("unrelated request cancelled")
	}
	r.release <- struct{}{}
	select {
	case f := <-m.out:
		if f.CommandID != "write" {
			t.Fatal("missing final acknowledgement")
		}
	case <-ctx.Done():
		t.Fatal("no write response")
	}
}
