package workbridge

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

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/hostv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// testHost is the host the bridge signs as in every test.
const testHost = "host-1"

// headerSigner marks the route class of a request, the way the personal signer does for the test server.
type headerSigner struct{}

// Sign sets the route class as a header.
func (headerSigner) Sign(r *http.Request, route string) error {
	r.Header.Set("X-Route", route)
	return nil
}

// fixedStates returns one stored state for every work.
type fixedStates struct {
	st  work.State
	err error
}

// Load returns the fixed state or its error.
func (f fixedStates) Load(context.Context, string) (work.State, error) {
	return f.st, f.err
}

// testState is a work whose item-1 has failed once, so its next attempt is the second one.
func testState(revision string) work.State {
	return work.State{
		Work: work.Work{
			ID: "work-1", OwnerID: "owner", RepresentativeID: "alice", ConfigRevision: revision,
			Participants: []work.Participant{{ID: "alice", AgentID: "agent-a"}, {ID: "bob", AgentID: "agent-b"}},
			Limits:       work.Limits{MaxParallelPerParticipant: 1, MaxAttempts: 3},
		},
		Items: []work.Item{{ID: "item-1", WorkID: "work-1", Goal: "write the summary", Attempts: 1, Generation: 2}},
	}
}

// call is one request that the test server received.
type call struct {
	method string
	path   string
	route  string
	body   map[string]any
}

// fakeCore records the requests of one test and answers each with answer.
type fakeCore struct {
	// mu guards calls: a request whose client gave up can still be served while the next one arrives.
	mu     sync.Mutex
	calls  []call
	answer func(w http.ResponseWriter, c call)
}

// newFakeCore starts a test server that records every request and answers it with answer.
func newFakeCore(t *testing.T, answer func(w http.ResponseWriter, c call)) (*httptest.Server, *fakeCore) {
	t.Helper()
	fc := &fakeCore{answer: answer}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read request body: %v", err)
		}
		var body map[string]any
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &body); err != nil {
				t.Errorf("request body is not an object: %v", err)
			}
		}
		c := call{method: r.Method, path: r.URL.Path, route: r.Header.Get("X-Route"), body: body}
		fc.mu.Lock()
		fc.calls = append(fc.calls, c)
		fc.mu.Unlock()
		fc.answer(w, c)
	}))
	t.Cleanup(srv.Close)
	return srv, fc
}

// newBridge returns a bridge that calls srv as testHost and reads states as stored.
func newBridge(t *testing.T, srv *httptest.Server, states StateLoader) *Bridge {
	t.Helper()
	b, err := New(machinehttp.NewClient(srv.URL, 2*time.Second, headerSigner{}), testHost, states)
	if err != nil {
		t.Fatalf("new bridge: %v", err)
	}
	return b
}

// reportAnswer writes a Core report of one execution request.
func reportAnswer(w http.ResponseWriter, id, status, reason string) {
	machinehttp.WriteJSON(w, http.StatusOK, workbridgev1.Report{Header: wire.V1(), ExecutionRequestID: id, Status: status, Reason: reason, Result: "done"})
}

// submitOutgoing is the outbox request of the first attempt of item-1.
func submitOutgoing(execID string) work.Outgoing {
	return work.Outgoing{Kind: work.OutgoingExecute, WorkID: "work-1", ExecutionRequestID: execID, ItemID: "item-1", Generation: 2, ParticipantID: "alice"}
}

func TestSubmitLongProjectInstructionFitsAndIdentifiesTheCompleteSource(t *testing.T) {
	srv, fc := newFakeCore(t, func(w http.ResponseWriter, _ call) {
		reportAnswer(w, "exec-1", workbridgev1.StatusRunning, "")
	})
	st := testState("7")
	st.Items[0].Goal = strings.Repeat("ёж東京", 10_000)
	b := newBridge(t, srv, fixedStates{st: st})
	for range 2 {
		if _, err := b.Start(context.Background(), submitOutgoing("exec-1")); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range fc.calls {
		text, ok := c.body["instruction"].(string)
		if !ok || len(text) > workbridgev1.MaxInstructionBytes || !strings.Contains(text, "item_goal") || text != st.Items[0].DispatchInstruction() {
			t.Fatal("instruction changed on transport, oversized, or missing full-source hint")
		}
	}
}

// TestSubmitSendsTheHostBodyWithoutOwnerOrPayer checks the route, the route class and the body of a submit:
// the body carries the stored goal, revision and attempt, and names no owner, host, payer or authority.
func TestSubmitSendsTheHostBodyWithoutOwnerOrPayer(t *testing.T) {
	srv, fc := newFakeCore(t, func(w http.ResponseWriter, _ call) {
		reportAnswer(w, "exec-1", workbridgev1.StatusRunning, "")
	})
	b := newBridge(t, srv, fixedStates{st: testState("7")})
	rep, err := b.Start(context.Background(), submitOutgoing("exec-1"))
	if err != nil || rep.Status != workstate.ExecutionRunning || rep.ExecutionRequestID != "exec-1" {
		t.Fatalf("start: %+v, %v; want running", rep, err)
	}
	if len(fc.calls) != 1 {
		t.Fatalf("calls %d, want one", len(fc.calls))
	}
	c := fc.calls[0]
	if c.method != http.MethodPost || c.path != "/internal/v1/hosts/host-1/work:submit" || c.route != hostv1.RouteClass {
		t.Fatalf("call %s %s route %q", c.method, c.path, c.route)
	}
	allowed := map[string]bool{"v": true, "executionRequestId": true, "workId": true, "configRevision": true, "itemId": true, "attempt": true, "generation": true, "participantId": true, "instruction": true}
	for key := range c.body {
		if !allowed[key] {
			t.Fatalf("submit body carries %q, which the host route does not allow", key)
		}
	}
	if c.body["configRevision"] != "7" || c.body["attempt"] != float64(2) || c.body["generation"] != float64(2) || c.body["instruction"] != "write the summary" {
		t.Fatalf("submit body %v does not carry the stored revision, attempt, generation and goal", c.body)
	}
}

// TestSubmitRetryReusesTheExecutionRequest checks that a submit which failed on the transport is sent
// again with the same execution request id, and that the retry answers the report of that request.
func TestSubmitRetryReusesTheExecutionRequest(t *testing.T) {
	n := 0
	srv, fc := newFakeCore(t, func(w http.ResponseWriter, _ call) {
		n++
		if n == 1 {
			machinehttp.WriteError(w, wire.NewError(wire.CodeInternal, ""))
			return
		}
		reportAnswer(w, "exec-1", workbridgev1.StatusRunning, "")
	})
	b := newBridge(t, srv, fixedStates{st: testState("7")})
	if _, err := b.Start(context.Background(), submitOutgoing("exec-1")); err == nil {
		t.Fatal("a server error was reported as an answer")
	}
	rep, err := b.Start(context.Background(), submitOutgoing("exec-1"))
	if err != nil || rep.Status != workstate.ExecutionRunning {
		t.Fatalf("retry: %+v, %v; want running", rep, err)
	}
	if len(fc.calls) != 2 || fc.calls[0].body["executionRequestId"] != "exec-1" || fc.calls[1].body["executionRequestId"] != "exec-1" {
		t.Fatalf("calls %+v, want two submits of exec-1", fc.calls)
	}
}

// TestFinalRefusalOfSubmitIsAFailedReportWithItsCode checks that each refusal that will not change on a
// retry becomes a failed report whose reason is the code, so the runtime records it once.
func TestFinalRefusalOfSubmitIsAFailedReportWithItsCode(t *testing.T) {
	for _, code := range []wire.Code{wire.CodeUnauthenticated, wire.CodeForbidden, wire.CodeNotApproved, wire.CodeInvalidRequest, wire.CodeIdempotencyConflict, wire.CodeAgentDisabled} {
		t.Run(string(code), func(t *testing.T) {
			srv, _ := newFakeCore(t, func(w http.ResponseWriter, _ call) {
				machinehttp.WriteError(w, wire.NewError(code, "detail that stays out of the report"))
			})
			b := newBridge(t, srv, fixedStates{st: testState("7")})
			rep, err := b.Start(context.Background(), submitOutgoing("exec-1"))
			if err != nil || rep.Status != workstate.ExecutionFailed || rep.Reason != string(code) || rep.ExecutionRequestID != "exec-1" {
				t.Fatalf("start: %+v, %v; want failed with reason %q", rep, err, code)
			}
		})
	}
}

// TestTransientRefusalOfSubmitIsAnError checks that the codes which may change on a retry, and every server
// error, are errors, so the runtime keeps the request in the outbox.
func TestTransientRefusalOfSubmitIsAnError(t *testing.T) {
	for _, code := range []wire.Code{wire.CodeInternal, wire.CodeUnavailable, wire.CodeAdmissionUnavailable, wire.CodeResourceUnavailable, wire.CodeQuotaUnavailable, wire.CodeMessageRateLimited, wire.CodeNotFound, wire.CodeUnsupportedContract, wire.CodePermitDenied} {
		t.Run(string(code), func(t *testing.T) {
			srv, _ := newFakeCore(t, func(w http.ResponseWriter, _ call) {
				machinehttp.WriteError(w, wire.NewError(code, ""))
			})
			b := newBridge(t, srv, fixedStates{st: testState("7")})
			rep, err := b.Start(context.Background(), submitOutgoing("exec-1"))
			if err == nil {
				t.Fatalf("start answered %+v for %q; want an error", rep, code)
			}
		})
	}
}

// TestPendingSubmitIsNotAcceptedYet checks that a pending or waiting-computer answer keeps the submit in
// the outbox: nothing is accepted until Core has a job, and a waiting computer is retried.
func TestPendingSubmitIsNotAcceptedYet(t *testing.T) {
	for _, status := range []string{workbridgev1.StatusPending, workbridgev1.StatusWaitingComputer, workbridgev1.StatusWaitingCapability} {
		t.Run(status, func(t *testing.T) {
			srv, _ := newFakeCore(t, func(w http.ResponseWriter, _ call) {
				reportAnswer(w, "exec-1", status, "")
			})
			b := newBridge(t, srv, fixedStates{st: testState("7")})
			_, err := b.Start(context.Background(), submitOutgoing("exec-1"))
			if !errors.Is(err, workstate.ErrNotAccepted) {
				t.Fatalf("start error %v, want workstate.ErrNotAccepted", err)
			}
		})
	}
}

// TestStartReportsEveryStatusButPendingAndWaiting checks that a submit answer is a report for every status
// except the two that mean not accepted yet, which stay errors so the request is submitted again.
func TestStartReportsEveryStatusButPendingAndWaiting(t *testing.T) {
	cases := []struct {
		core string
		want workstate.ExecutionStatus
	}{
		{workbridgev1.StatusRunning, workstate.ExecutionRunning},
		{workbridgev1.StatusSucceeded, workstate.ExecutionSucceeded},
		{workbridgev1.StatusFailed, workstate.ExecutionFailed},
		{workbridgev1.StatusUnknownEffect, workstate.ExecutionUnknownEffect},
		{workbridgev1.StatusCancelled, workstate.ExecutionCancelled},
	}
	for _, tc := range cases {
		t.Run(tc.core, func(t *testing.T) {
			srv, _ := newFakeCore(t, func(w http.ResponseWriter, c call) {
				reportAnswer(w, c.body["executionRequestId"].(string), tc.core, "")
			})
			rep, err := newBridge(t, srv, fixedStates{st: testState("7")}).Start(context.Background(), submitOutgoing("exec-1"))
			if err != nil || rep.Status != tc.want || rep.ExecutionRequestID != "exec-1" {
				t.Fatalf("start: %+v, %v; want a report %s", rep, err, tc.want)
			}
		})
	}
}

// TestCancelAnswersTheCurrentViewAndNeverAnErrorForPending checks that a cancel answer that is still running or not
// accepted yet comes back as its report, so the runtime decides whether the stop is confirmed.
func TestCancelAnswersTheCurrentViewAndNeverAnErrorForPending(t *testing.T) {
	cases := []struct {
		core string
		want workstate.ExecutionStatus
	}{
		{workbridgev1.StatusRunning, workstate.ExecutionRunning},
		{workbridgev1.StatusPending, workstate.ExecutionPending},
		{workbridgev1.StatusWaitingComputer, workstate.ExecutionPending},
		{workbridgev1.StatusWaitingCapability, workstate.ExecutionPending},
	}
	for _, tc := range cases {
		t.Run(tc.core, func(t *testing.T) {
			srv, _ := newFakeCore(t, func(w http.ResponseWriter, c call) {
				reportAnswer(w, c.body["executionRequestId"].(string), tc.core, "")
			})
			rep, err := newBridge(t, srv, fixedStates{st: testState("7")}).Cancel(context.Background(), "exec-1")
			if err != nil || rep.Status != tc.want {
				t.Fatalf("cancel: %+v, %v; want %s", rep, err, tc.want)
			}
		})
	}
}

// TestTransportFailureIsAnError checks that a refused connection and a timeout are errors and never a report.
func TestTransportFailureIsAnError(t *testing.T) {
	srv, _ := newFakeCore(t, func(http.ResponseWriter, call) {
		time.Sleep(300 * time.Millisecond)
	})
	slow := machinehttp.NewClient(srv.URL, 50*time.Millisecond, headerSigner{})
	b, err := New(slow, testHost, fixedStates{st: testState("7")})
	if err != nil {
		t.Fatalf("new bridge: %v", err)
	}
	if rep, err := b.Start(context.Background(), submitOutgoing("exec-1")); err == nil {
		t.Fatalf("a timeout was answered %+v", rep)
	}

	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	down, err := New(machinehttp.NewClient(closed.URL, time.Second, headerSigner{}), testHost, fixedStates{st: testState("7")})
	if err != nil {
		t.Fatalf("new bridge: %v", err)
	}
	if rep, err := down.Start(context.Background(), submitOutgoing("exec-1")); err == nil {
		t.Fatalf("a refused connection was answered %+v", rep)
	}
}

// TestOversizeAnswerIsAnError checks that an answer above the machine body bound is an error and is not read
// in full.
func TestOversizeAnswerIsAnError(t *testing.T) {
	srv, _ := newFakeCore(t, func(w http.ResponseWriter, _ call) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"v":1,"executionRequestId":"exec-1","status":"running","reason":"`+strings.Repeat("x", int(machinehttp.MaxBody)+10)+`"}`)
	})
	b := newBridge(t, srv, fixedStates{st: testState("7")})
	if rep, err := b.Start(context.Background(), submitOutgoing("exec-1")); err == nil {
		t.Fatalf("an oversize answer was accepted: %+v", rep)
	}
}

// TestStatusMapsEveryCoreStatus checks the report mapping of the status route for each status of the
// contract, and that an unknown status is an error.
func TestStatusMapsEveryCoreStatus(t *testing.T) {
	cases := []struct {
		core   string
		want   workstate.ExecutionStatus
		reason string
	}{
		{workbridgev1.StatusRunning, workstate.ExecutionRunning, ""},
		{workbridgev1.StatusPending, workstate.ExecutionPending, "waiting for the job"},
		{workbridgev1.StatusWaitingComputer, workstate.ExecutionPending, "no computer"},
		{workbridgev1.StatusWaitingCapability, workstate.ExecutionPending, "capability_missing:mcp:github:issues"},
		{workbridgev1.StatusSucceeded, workstate.ExecutionSucceeded, ""},
		{workbridgev1.StatusFailed, workstate.ExecutionFailed, "provider failed"},
		{workbridgev1.StatusFailed, workstate.ExecutionFailed, "deadline_expired_unsent"},
		{workbridgev1.StatusUnknownEffect, workstate.ExecutionUnknownEffect, "may have been sent"},
		{workbridgev1.StatusCancelled, workstate.ExecutionCancelled, "stopped"},
		{workbridgev1.StatusUnknownRequest, workstate.ExecutionUnknownRequest, ""},
	}
	for _, tc := range cases {
		t.Run(tc.core, func(t *testing.T) {
			srv, fc := newFakeCore(t, func(w http.ResponseWriter, c call) {
				reportAnswer(w, c.body["executionRequestId"].(string), tc.core, tc.reason)
			})
			b := newBridge(t, srv, fixedStates{st: testState("7")})
			rep, err := b.Status(context.Background(), "exec-1")
			if err != nil || rep.Status != tc.want || rep.ExecutionRequestID != "exec-1" || rep.Reason != tc.reason {
				t.Fatalf("status: %+v, %v; want %s with reason %q", rep, err, tc.want, tc.reason)
			}
			if got := fc.calls[0]; got.path != "/internal/v1/hosts/host-1/work:status" || got.route != hostv1.RouteClass {
				t.Fatalf("status call %s route %q", got.path, got.route)
			}
		})
	}
	srv, _ := newFakeCore(t, func(w http.ResponseWriter, _ call) {
		reportAnswer(w, "exec-1", "invented", "")
	})
	if _, err := newBridge(t, srv, fixedStates{st: testState("7")}).Status(context.Background(), "exec-1"); err == nil {
		t.Fatal("an unknown status was mapped")
	}
}

// TestCancelMapsReportsAndRefusalsAreErrors checks that a cancel answer is mapped like a status, and that a
// refused cancel is an error, so the request stays in the outbox until Core answers it.
func TestCancelMapsReportsAndRefusalsAreErrors(t *testing.T) {
	srv, fc := newFakeCore(t, func(w http.ResponseWriter, _ call) {
		reportAnswer(w, "exec-1", workbridgev1.StatusCancelled, "stopped")
	})
	b := newBridge(t, srv, fixedStates{st: testState("7")})
	rep, err := b.Cancel(context.Background(), "exec-1")
	if err != nil || rep.Status != workstate.ExecutionCancelled {
		t.Fatalf("cancel: %+v, %v; want cancelled", rep, err)
	}
	if got := fc.calls[0]; got.path != "/internal/v1/hosts/host-1/work:cancel" || got.body["executionRequestId"] != "exec-1" {
		t.Fatalf("cancel call %s body %v", got.path, got.body)
	}

	refused, _ := newFakeCore(t, func(w http.ResponseWriter, _ call) {
		machinehttp.WriteError(w, wire.NewError(wire.CodeForbidden, ""))
	})
	if rep, err := newBridge(t, refused, fixedStates{st: testState("7")}).Cancel(context.Background(), "exec-1"); err == nil {
		t.Fatalf("a refused cancel was answered %+v", rep)
	}
}

// TestStatusForAnotherExecutionRequestIsAnError checks that an answer about another request is not accepted.
func TestStatusForAnotherExecutionRequestIsAnError(t *testing.T) {
	srv, _ := newFakeCore(t, func(w http.ResponseWriter, _ call) {
		reportAnswer(w, "exec-2", workbridgev1.StatusSucceeded, "")
	})
	if rep, err := newBridge(t, srv, fixedStates{st: testState("7")}).Status(context.Background(), "exec-1"); err == nil {
		t.Fatalf("an answer for exec-2 was taken for exec-1: %+v", rep)
	}
}

// TestRegisterSendsParticipantsAndNoOwner checks the register route: the participants with their agents go in
// the body, the owner does not, and the answer must name the same work and revision.
func TestRegisterSendsParticipantsAndNoOwner(t *testing.T) {
	srv, fc := newFakeCore(t, func(w http.ResponseWriter, _ call) {
		machinehttp.WriteJSON(w, http.StatusOK, workbridgev1.RegisterResponse{Header: wire.V1(), WorkID: "work-1", ConfigRevision: "7"})
	})
	b := newBridge(t, srv, fixedStates{st: testState("7")})
	if err := b.Register(context.Background(), testState("7").Work); err != nil {
		t.Fatalf("register: %v", err)
	}
	c := fc.calls[0]
	if c.path != "/internal/v1/hosts/host-1/work:register" || c.route != hostv1.RouteClass {
		t.Fatalf("register call %s route %q", c.path, c.route)
	}
	for _, key := range []string{"ownerId", "owner", "representativeId", "hostId", "payer", "authority"} {
		if _, ok := c.body[key]; ok {
			t.Fatalf("register body carries %q", key)
		}
	}
	if c.body["workId"] != "work-1" || c.body["configRevision"] != "7" {
		t.Fatalf("register body %v", c.body)
	}
	comp, ok := c.body["composition"].(map[string]any)
	if !ok {
		t.Fatalf("composition %v is not an object", c.body["composition"])
	}
	parts, ok := comp["participants"].([]any)
	if !ok || len(parts) != 2 {
		t.Fatalf("participants %v, want two", comp["participants"])
	}
	first := parts[0].(map[string]any)
	if first["participantId"] != "alice" || first["agentId"] != "agent-a" {
		t.Fatalf("first participant %v", first)
	}
}

// TestRegisterHandsTheContainerIDToTheSink checks that the container id of the answer reaches the sink for a register
// and a rebind, that an answer without one (a Core that predates it) does not call the sink, and that a failing sink
// leaves the registration unconfirmed.
func TestRegisterHandsTheContainerIDToTheSink(t *testing.T) {
	container := "c-1"
	srv, _ := newFakeCore(t, func(w http.ResponseWriter, _ call) {
		machinehttp.WriteJSON(w, http.StatusOK, workbridgev1.RegisterResponse{Header: wire.V1(), WorkID: "work-1", ConfigRevision: "7", ContainerID: container})
	})
	var got []string
	var sinkErr error
	b, err := New(machinehttp.NewClient(srv.URL, 2*time.Second, headerSigner{}), testHost, fixedStates{st: testState("7")},
		WithContainerSink(func(_ context.Context, workID, containerID string) error {
			got = append(got, workID+"="+containerID)
			return sinkErr
		}))
	if err != nil {
		t.Fatal(err)
	}
	w := testState("7").Work
	if err := b.Register(context.Background(), w); err != nil {
		t.Fatalf("register: %v", err)
	}
	if err := b.Rebind(context.Background(), w); err != nil {
		t.Fatalf("rebind: %v", err)
	}
	if len(got) != 2 || got[0] != "work-1=c-1" || got[1] != "work-1=c-1" {
		t.Fatalf("sink calls: %v", got)
	}
	container = ""
	if err := b.Register(context.Background(), w); err != nil || len(got) != 2 {
		t.Fatalf("an answer without a container: err %v, sink calls %v", err, got)
	}
	container, sinkErr = "c-1", errors.New("disk full")
	if err := b.Register(context.Background(), w); err == nil {
		t.Fatal("a failing sink confirmed the registration")
	}
}

// TestRegisterAnswerForAnotherRevisionIsAnError checks that an answer about another revision does not confirm
// the registration.
func TestRegisterAnswerForAnotherRevisionIsAnError(t *testing.T) {
	srv, _ := newFakeCore(t, func(w http.ResponseWriter, _ call) {
		machinehttp.WriteJSON(w, http.StatusOK, workbridgev1.RegisterResponse{Header: wire.V1(), WorkID: "work-1", ConfigRevision: "8"})
	})
	if err := newBridge(t, srv, fixedStates{st: testState("7")}).Register(context.Background(), testState("7").Work); err == nil {
		t.Fatal("an answer for revision 8 confirmed revision 7")
	}
}

// TestFinalRegisterRefusalIsATypedRefusal checks that a final refusal of the registration comes back as a
// workstate.RefusedError with the refusal code, so the runtime fails the open attempts of the work with it.
func TestFinalRegisterRefusalIsATypedRefusal(t *testing.T) {
	srv, _ := newFakeCore(t, func(w http.ResponseWriter, _ call) {
		machinehttp.WriteError(w, wire.NewError(wire.CodeForbidden, ""))
	})
	err := newBridge(t, srv, fixedStates{st: testState("7")}).Register(context.Background(), testState("7").Work)
	refused, ok := errors.AsType[*workstate.RefusedError](err)
	if !ok || refused.Reason != string(wire.CodeForbidden) {
		t.Fatalf("register error %v, want a refusal with reason %q", err, wire.CodeForbidden)
	}
}

// TestTransientRegisterFailureIsNotARefusal checks that a server error keeps the registration unconfirmed without
// being a refusal, so the work stays held in the outbox for the next pass.
func TestTransientRegisterFailureIsNotARefusal(t *testing.T) {
	srv, _ := newFakeCore(t, func(w http.ResponseWriter, _ call) {
		machinehttp.WriteError(w, wire.NewError(wire.CodeInternal, ""))
	})
	err := newBridge(t, srv, fixedStates{st: testState("7")}).Register(context.Background(), testState("7").Work)
	if _, refused := errors.AsType[*workstate.RefusedError](err); err == nil || refused {
		t.Fatalf("register error %v, want an unconfirmed registration that is not a refusal", err)
	}
}

// TestRevisionBoundsAreRefusedBeforeAnyCall checks that an empty revision, and one longer than the contract
// bound, are refused before a request leaves, for both a registration and a submit; the bound itself is sent.
func TestRevisionBoundsAreRefusedBeforeAnyCall(t *testing.T) {
	srv, fc := newFakeCore(t, func(w http.ResponseWriter, _ call) {
		reportAnswer(w, "exec-1", workbridgev1.StatusRunning, "")
	})
	for _, rev := range []string{"", strings.Repeat("r", workbridgev1.MaxRevisionBytes+1)} {
		b := newBridge(t, srv, fixedStates{st: testState(rev)})
		if err := b.Register(context.Background(), testState(rev).Work); err == nil {
			t.Fatalf("a revision of %d bytes was registered", len(rev))
		}
		if _, err := b.Start(context.Background(), submitOutgoing("exec-1")); err == nil {
			t.Fatalf("a revision of %d bytes was submitted", len(rev))
		}
	}
	if len(fc.calls) != 0 {
		t.Fatalf("calls %d, want none", len(fc.calls))
	}
}

// TestBoundRevisionIsSentAsItIs checks that a revision of exactly the contract bound is sent unchanged and that
// the registration is confirmed when Core answers the same revision.
func TestBoundRevisionIsSentAsItIs(t *testing.T) {
	bound := strings.Repeat("r", workbridgev1.MaxRevisionBytes)
	srv, fc := newFakeCore(t, func(w http.ResponseWriter, _ call) {
		machinehttp.WriteJSON(w, http.StatusOK, workbridgev1.RegisterResponse{Header: wire.V1(), WorkID: "work-1", ConfigRevision: bound})
	})
	if err := newBridge(t, srv, fixedStates{st: testState(bound)}).Register(context.Background(), testState(bound).Work); err != nil {
		t.Fatalf("register of the bound revision: %v", err)
	}
	if len(fc.calls) != 1 || fc.calls[0].body["configRevision"] != bound {
		t.Fatalf("the bound revision was not sent as it is: calls %+v", fc.calls)
	}
}

// TestSubmitOfUnknownItemIsAnError checks that a submit for an item that the stored state does not hold is
// refused locally and sends nothing.
func TestSubmitOfUnknownItemIsAnError(t *testing.T) {
	srv, fc := newFakeCore(t, func(w http.ResponseWriter, _ call) {
		reportAnswer(w, "exec-1", workbridgev1.StatusRunning, "")
	})
	out := submitOutgoing("exec-1")
	out.ItemID = "item-9"
	if _, err := newBridge(t, srv, fixedStates{st: testState("7")}).Start(context.Background(), out); err == nil {
		t.Fatal("a submit of an unknown item was accepted")
	}
	if len(fc.calls) != 0 {
		t.Fatalf("calls %d, want none", len(fc.calls))
	}
}

// TestNewRefusesMissingParts checks that the bridge is not built without a client, a state loader or a host.
func TestNewRefusesMissingParts(t *testing.T) {
	client := machinehttp.NewClient("http://127.0.0.1:1", time.Second, headerSigner{})
	if _, err := New(nil, testHost, fixedStates{}); err == nil {
		t.Fatal("a bridge without a client was built")
	}
	if _, err := New(client, testHost, nil); err == nil {
		t.Fatal("a bridge without a state loader was built")
	}
	if _, err := New(client, "", fixedStates{}); err == nil {
		t.Fatal("a bridge without a host was built")
	}
}

// TestSubmitCarriesTheFrozenRoleContextAndSchema checks that the submit body takes the role, the data layer, the
// schema flag and the configuration revision from the snapshot frozen with the attempt, not from the current work,
// and that an attempt without a snapshot sends none of them (IMPL-067 B4, N3).
func TestSubmitCarriesTheFrozenRoleContextAndSchema(t *testing.T) {
	srv, fc := newFakeCore(t, func(w http.ResponseWriter, c call) {
		reportAnswer(w, c.body["executionRequestId"].(string), workbridgev1.StatusRunning, "")
	})
	st := testState("8")
	st.Attempts = []work.Attempt{{ID: "at-1", ItemID: "item-1", ExecutionRequestID: "exec-1", Snapshot: work.Snapshot{ConfigRevision: "7", Role: "implementer", Schema: true, Context: "layer (d)"}}}
	b := newBridge(t, srv, fixedStates{st: st})
	if _, err := b.Start(context.Background(), submitOutgoing("exec-1")); err != nil {
		t.Fatalf("start: %v", err)
	}
	got := fc.calls[0].body
	if got["role"] != "implementer" || got["context"] != "layer (d)" || got["schema"] != true || got["configRevision"] != "7" {
		t.Fatalf("submit body %v: want the frozen role, context, schema and revision 7", got)
	}
	if _, err := b.Start(context.Background(), submitOutgoing("exec-2")); err != nil {
		t.Fatalf("start without snapshot: %v", err)
	}
	plain := fc.calls[1].body
	for _, k := range []string{"role", "context", "schema"} {
		if _, ok := plain[k]; ok {
			t.Fatalf("an attempt without a snapshot sent %q: %v", k, plain)
		}
	}
	if plain["configRevision"] != "8" {
		t.Fatalf("revision %v, want the work's own 8", plain["configRevision"])
	}
}

// TestSubmitCarriesTheFrozenSchemaKind checks that the version of the action schema comes from the snapshot frozen with the
// attempt, is omitted for an attempt of before cooperation (so the body is what it was), and never from the current work
// (IMPL-067 10B, K83).
func TestSubmitCarriesTheFrozenSchemaKind(t *testing.T) {
	srv, fc := newFakeCore(t, func(w http.ResponseWriter, c call) {
		reportAnswer(w, c.body["executionRequestId"].(string), workbridgev1.StatusRunning, "")
	})
	st := testState("7")
	st.Work.Coop = true
	st.Attempts = []work.Attempt{
		{ID: "at-1", ItemID: "item-1", ExecutionRequestID: "exec-1", Snapshot: work.Snapshot{ConfigRevision: "7", Role: "implementer", Schema: true, SchemaKind: work.SchemaKindV2}},
		{ID: "at-2", ItemID: "item-1", ExecutionRequestID: "exec-2", Snapshot: work.Snapshot{ConfigRevision: "7", Role: "implementer", Schema: true}},
	}
	b := newBridge(t, srv, fixedStates{st: st})
	for _, id := range []string{"exec-1", "exec-2"} {
		if _, err := b.Start(context.Background(), submitOutgoing(id)); err != nil {
			t.Fatalf("start %s: %v", id, err)
		}
	}
	if got := fc.calls[0].body["schemaKind"]; got != "v2" {
		t.Fatalf("schemaKind of the first = %v, want v2", got)
	}
	if _, ok := fc.calls[1].body["schemaKind"]; ok {
		t.Fatalf("an attempt of before cooperation sent a schema kind: %v", fc.calls[1].body)
	}
}

// TestRegisterHandsTheCapabilitiesOfCoreToTheSink checks that the capabilities of the answer reach the sink for every
// confirmed registration, also none from a Core that predates the field, and that a failing sink leaves it unconfirmed.
func TestRegisterHandsTheCapabilitiesOfCoreToTheSink(t *testing.T) {
	caps := []string{workbridgev1.CapabilityWorkCoop}
	srv, _ := newFakeCore(t, func(w http.ResponseWriter, _ call) {
		machinehttp.WriteJSON(w, http.StatusOK, workbridgev1.RegisterResponse{Header: wire.V1(), WorkID: "work-1", ConfigRevision: "7", CoreCapabilities: caps})
	})
	var got [][]string
	var sinkErr error
	b, err := New(machinehttp.NewClient(srv.URL, 2*time.Second, headerSigner{}), testHost, fixedStates{st: testState("7")},
		WithCoreCapabilitiesSink(func(_ context.Context, workID string, c []string) error {
			got = append(got, append([]string{workID}, c...))
			return sinkErr
		}))
	if err != nil {
		t.Fatal(err)
	}
	w := testState("7").Work
	if err := b.Register(context.Background(), w); err != nil {
		t.Fatalf("register: %v", err)
	}
	caps = nil
	if err := b.Register(context.Background(), w); err != nil {
		t.Fatalf("register without capabilities: %v", err)
	}
	if len(got) != 2 || len(got[0]) != 2 || got[0][1] != "work_coop_v1" || len(got[1]) != 1 {
		t.Fatalf("sink calls: %v", got)
	}
	sinkErr = errors.New("disk full")
	if err := b.Register(context.Background(), w); err == nil {
		t.Fatal("a failing sink confirmed the registration")
	}
}

// TestWaitingCapabilityKeepsItsReasonInTheError checks that the capability a waiting submit lacks is visible.
func TestWaitingCapabilityKeepsItsReasonInTheError(t *testing.T) {
	srv, _ := newFakeCore(t, func(w http.ResponseWriter, _ call) {
		reportAnswer(w, "exec-1", workbridgev1.StatusWaitingCapability, "capability_missing:workspace.write")
	})
	_, err := newBridge(t, srv, fixedStates{st: testState("7")}).Start(context.Background(), submitOutgoing("exec-1"))
	if !errors.Is(err, workstate.ErrNotAccepted) || !strings.Contains(err.Error(), "capability_missing:workspace.write") {
		t.Fatalf("start error %v, want ErrNotAccepted naming the missing capability", err)
	}
}

// TestRegisterSendsTheWorkspaceModeOnly checks the folder mode the bridge registers with, and that a mode the
// contract does not know is refused when the bridge is built.
func TestRegisterSendsTheWorkspaceModeOnly(t *testing.T) {
	srv, fc := newFakeCore(t, func(w http.ResponseWriter, _ call) {
		machinehttp.WriteJSON(w, http.StatusOK, workbridgev1.RegisterResponse{Header: wire.V1(), WorkID: "work-1", ConfigRevision: "7"})
	})
	client := machinehttp.NewClient(srv.URL, 2*time.Second, headerSigner{})
	b, err := New(client, testHost, fixedStates{st: testState("7")}, WithWorkspaceMode(workbridgev1.WorkspaceRead))
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Register(context.Background(), testState("7").Work); err != nil {
		t.Fatalf("register: %v", err)
	}
	if fc.calls[0].body["workspaceMode"] != "read" {
		t.Fatalf("register body %v, want workspaceMode read", fc.calls[0].body)
	}
	if _, err := New(client, testHost, fixedStates{}, WithWorkspaceMode("/Users/me/project")); err == nil {
		t.Fatal("a path as workspace mode must be refused")
	}
}

func TestDevelopmentFormatAndProjectReadAreFrozenWithTheAttempt(t *testing.T) {
	srv, fc := newFakeCore(t, func(w http.ResponseWriter, c call) {
		reportAnswer(w, c.body["executionRequestId"].(string), workbridgev1.StatusRunning, "")
	})
	st := testState("7")
	st.Attempts = []work.Attempt{
		{ID: "at-1", ItemID: "item-1", ExecutionRequestID: "exec-1", Snapshot: work.Snapshot{ConfigRevision: "7", Schema: true, SchemaKind: work.SchemaKindCoop1, Development: true, ProjectRead: true}},
		{ID: "at-2", ItemID: "item-1", ExecutionRequestID: "exec-2", Snapshot: work.Snapshot{ConfigRevision: "7", Schema: true, SchemaKind: work.SchemaKindCoop1}},
	}
	b := newBridge(t, srv, fixedStates{st: st})
	for _, id := range []string{"exec-1", "exec-2"} {
		req := submitOutgoing(id)
		req.ParticipantID = work.CooperatorID
		if _, err := b.Start(t.Context(), req); err != nil {
			t.Fatal(err)
		}
	}
	if fc.calls[0].body["development"] != true || fc.calls[1].body["development"] != nil ||
		fc.calls[0].body["projectRead"] != true || fc.calls[1].body["projectRead"] != nil {
		t.Fatal("the assignment contract was not frozen with its attempt")
	}
}
