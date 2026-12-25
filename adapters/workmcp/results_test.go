package workmcp

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
)

// callTool calls the named tool with args and returns its result.
func callTool(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("call %s: %v", name, err)
	}
	return res
}

// structuredOf returns the structured content of a result as an object.
func structuredOf(t *testing.T, res *mcp.CallToolResult) map[string]any {
	t.Helper()
	m, ok := res.StructuredContent.(map[string]any)
	if !ok {
		t.Fatalf("structured content is %T: %v", res.StructuredContent, res.StructuredContent)
	}
	return m
}

// TestCommandResultsCarryTheCommandIDWhenTheWorkCoreDoesNotAnswer checks that a command the work core did not
// answer returns the command id it used in its structured content and its text, so the caller can retry with
// the same id, and that the failure text names no socket path.
func TestCommandResultsCarryTheCommandIDWhenTheWorkCoreDoesNotAnswer(t *testing.T) {
	caller := &fakeCaller{err: errors.New("connect to work core: dial unix /private/run/workcore.sock: no such file")}
	cs := connect(t, New(caller, fakeIDs{}))

	res := callTool(t, cs, "work_command", map[string]any{"work_id": "w1", "op": workv1.OpAssign, "actor": "owner"})
	if !res.IsError {
		t.Fatalf("an unanswered command is not a tool error: %s", text(t, res))
	}
	if got := structuredOf(t, res)["command_id"]; got != "generated-id" {
		t.Fatalf("structured command_id %v, want generated-id", got)
	}
	if !strings.Contains(text(t, res), "generated-id") {
		t.Fatalf("text does not name the command id: %s", text(t, res))
	}
	if strings.Contains(text(t, res), "private") || strings.Contains(text(t, res), "workcore.sock") {
		t.Fatalf("the failure text names the socket path: %s", text(t, res))
	}
	if sent := caller.sent(); len(sent) != 1 || sent[0].CommandID != "generated-id" {
		t.Fatalf("sent requests: %+v", sent)
	}

	reg := callTool(t, cs, "work_register", map[string]any{
		"work_id": "w1", "owner_id": "owner", "command_id": "given-1",
		"participants":                 []any{map[string]any{"id": "alice"}},
		"max_parallel_per_participant": 1, "max_attempts": 3,
	})
	if !reg.IsError || structuredOf(t, reg)["command_id"] != "given-1" {
		t.Fatalf("register with a given id: error=%v structured=%v", reg.IsError, structuredOf(t, reg))
	}
	if !strings.Contains(text(t, reg), "given-1") {
		t.Fatalf("register text does not name the given command id: %s", text(t, reg))
	}
}

// TestCommandResultCarriesTheCommandIDAndTheAnswer checks that an answered command returns its command id and
// the answer of the work core in the structured content.
func TestCommandResultCarriesTheCommandIDAndTheAnswer(t *testing.T) {
	caller := &fakeCaller{answer: workv1.Response{Receipt: &workv1.Receipt{CommandID: "given-2", Applied: true}}}
	cs := connect(t, New(caller, fakeIDs{}))

	res := callTool(t, cs, "work_command", map[string]any{
		"work_id": "w1", "op": workv1.OpAssign, "actor": "owner", "command_id": "given-2",
		"payload": map[string]any{"item_id": "i1", "assignee_id": "alice", "expected_revision": 3},
	})
	if res.IsError {
		t.Fatalf("an applied command is a tool error: %s", text(t, res))
	}
	m := structuredOf(t, res)
	if m["command_id"] != "given-2" {
		t.Fatalf("structured command_id %v, want given-2", m["command_id"])
	}
	answer, ok := m["answer"].(map[string]any)
	if !ok || answer["receipt"] == nil {
		t.Fatalf("structured answer: %v", m["answer"])
	}
	if sent := caller.sent(); len(sent) != 1 || sent[0].CommandID != "given-2" {
		t.Fatalf("sent requests: %+v", sent)
	}
}

// TestRefusedOpResultCarriesTheCommandID checks that a call with an op that is not a command still returns the
// command id it generated, and that nothing reaches the work core.
func TestRefusedOpResultCarriesTheCommandID(t *testing.T) {
	caller := &fakeCaller{}
	cs := connect(t, New(caller, fakeIDs{}))

	res := callTool(t, cs, "work_command", map[string]any{"work_id": "w1", "op": "explode", "actor": "owner"})
	if !res.IsError {
		t.Fatalf("a non-command op was not refused: %s", text(t, res))
	}
	if got := structuredOf(t, res)["command_id"]; got != "generated-id" {
		t.Fatalf("structured command_id %v, want generated-id", got)
	}
	if n := len(caller.sent()); n != 0 {
		t.Fatalf("a refused op reached the work core %d times", n)
	}
}

// TestMessageAndResultToolsReadOneText checks that the text tools send their operations with the id they name
// and return the answer as text.
func TestMessageAndResultToolsReadOneText(t *testing.T) {
	caller := &fakeCaller{answer: workv1.Response{Message: &workv1.MessageBody{ID: "m1", Text: "hi"}}}
	cs := connect(t, New(caller, fakeIDs{}))

	res := callTool(t, cs, "work_message", map[string]any{"work_id": "w1", "message_id": "m1"})
	if res.IsError || !strings.Contains(text(t, res), `"text":"hi"`) {
		t.Fatalf("message result: error=%v text=%s", res.IsError, text(t, res))
	}
	sent := caller.sent()
	if len(sent) != 1 || sent[0].Op != workv1.OpMessage || sent[0].WorkID != "w1" || sent[0].V != workv1.Version {
		t.Fatalf("sent requests: %+v", sent)
	}
	var payload map[string]string
	if err := json.Unmarshal(sent[0].Payload, &payload); err != nil || payload["message_id"] != "m1" {
		t.Fatalf("message payload %s: %v", sent[0].Payload, err)
	}

	resultCaller := &fakeCaller{answer: workv1.Response{Result: &workv1.ResultBody{ExecutionRequestID: "e1", Text: "done", Evidence: []string{"ev"}}}}
	rcs := connect(t, New(resultCaller, fakeIDs{}))
	rres := callTool(t, rcs, "work_result", map[string]any{"work_id": "w1", "execution_request_id": "e1"})
	if rres.IsError || !strings.Contains(text(t, rres), `"text":"done"`) {
		t.Fatalf("result result: error=%v text=%s", rres.IsError, text(t, rres))
	}
	rsent := resultCaller.sent()
	if len(rsent) != 1 || rsent[0].Op != workv1.OpResult {
		t.Fatalf("sent requests: %+v", rsent)
	}
	var rpayload map[string]string
	if err := json.Unmarshal(rsent[0].Payload, &rpayload); err != nil || rpayload["execution_request_id"] != "e1" {
		t.Fatalf("result payload %s: %v", rsent[0].Payload, err)
	}
}

// resultSequenceCaller returns each scripted response in order and records the owner-socket reads.
type resultSequenceCaller struct {
	mu        sync.Mutex
	responses []workv1.Response
	reqs      []workv1.Request
	onCall    func()
}

// Do returns the next scripted result response, repeating the last response when exhausted.
func (c *resultSequenceCaller) Do(_ context.Context, req workv1.Request) (workv1.Response, error) {
	c.mu.Lock()
	c.reqs = append(c.reqs, req)
	index := len(c.reqs) - 1
	if index >= len(c.responses) {
		index = len(c.responses) - 1
	}
	var resp workv1.Response
	if index >= 0 {
		resp = c.responses[index]
	}
	c.mu.Unlock()
	if c.onCall != nil {
		c.onCall()
	}
	return resp, nil
}

// sent returns a copy of the owner's result-read requests.
func (c *resultSequenceCaller) sent() []workv1.Request {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]workv1.Request(nil), c.reqs...)
}

// TestWaitResultReturnsAnExistingResultImmediately checks that the wait tool returns the same result response as
// work_result when the result is already available, without an extra socket operation.
func TestWaitResultReturnsAnExistingResultImmediately(t *testing.T) {
	want := workv1.Response{V: workv1.Version, Result: &workv1.ResultBody{
		ExecutionRequestID: "e1", Text: "done", Evidence: []string{"proof"},
	}}
	caller := &resultSequenceCaller{responses: []workv1.Response{want}}
	cs := connect(t, New(caller, fakeIDs{}))

	res := callTool(t, cs, "work_wait_result", map[string]any{
		"work_id": "w1", "execution_request_id": "e1", "timeout_ms": 30000,
	})
	wantText, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError || text(t, res) != string(wantText) {
		t.Fatalf("wait result: error=%v text=%s, want %s", res.IsError, text(t, res), wantText)
	}
	if sent := caller.sent(); len(sent) != 1 || sent[0].Op != workv1.OpResult || sent[0].WorkID != "w1" || sent[0].V != workv1.Version {
		t.Fatalf("sent reads: %+v", sent)
	}
}

// TestWaitResultFindsALateResult checks that not_found means “not yet” and a later identical result read completes
// the wait with the original result IDs and text.
func TestWaitResultFindsALateResult(t *testing.T) {
	want := workv1.Response{V: workv1.Version, Result: &workv1.ResultBody{
		ExecutionRequestID: "e2", Text: "late answer", Evidence: []string{"late proof"},
	}}
	caller := &resultSequenceCaller{responses: []workv1.Response{
		{V: workv1.Version, Error: &workv1.Error{Code: workv1.CodeNotFound, Message: "not ready"}},
		want,
	}}
	cs := connect(t, New(caller, fakeIDs{}))

	res := callTool(t, cs, "work_wait_result", map[string]any{
		"work_id": "w1", "execution_request_id": "e2", "timeout_ms": 10000,
	})
	wantText, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError || text(t, res) != string(wantText) {
		t.Fatalf("wait result: error=%v text=%s, want %s", res.IsError, text(t, res), wantText)
	}
	if sent := caller.sent(); len(sent) != 2 || sent[0].Op != workv1.OpResult || sent[1].Op != workv1.OpResult {
		t.Fatalf("sent reads: %+v", sent)
	}
}

// TestWaitResultTimesOutRetryably checks that an absent result produces a non-error timeout signal that names the
// same work and execution request so the client can retry.
func TestWaitResultTimesOutRetryably(t *testing.T) {
	caller := &resultSequenceCaller{responses: []workv1.Response{{
		V: workv1.Version, Error: &workv1.Error{Code: workv1.CodeNotFound, Message: "not ready"},
	}}}
	cs := connect(t, New(caller, fakeIDs{}))

	res := callTool(t, cs, "work_wait_result", map[string]any{
		"work_id": "w3", "execution_request_id": "e3", "timeout_ms": 10,
	})
	var got waitResultTimeout
	if err := json.Unmarshal([]byte(text(t, res)), &got); err != nil {
		t.Fatalf("timeout response %s: %v", text(t, res), err)
	}
	if res.IsError || got.Status != "timeout" || !got.Retryable || got.WorkID != "w3" || got.ExecutionRequestID != "e3" || got.TimeoutMS != 10 {
		t.Fatalf("timeout response: error=%v %+v", res.IsError, got)
	}
	if sent := caller.sent(); len(sent) != 1 {
		t.Fatalf("timeout made %d reads, want 1: %+v", len(sent), sent)
	}
}

// TestWaitDeadlineElapsedAtAbsoluteBoundary checks that the wait's absolute deadline becomes expired exactly at its
// boundary, so an I/O timeout racing the context timer is classified deterministically.
func TestWaitDeadlineElapsedAtAbsoluteBoundary(t *testing.T) {
	deadline := time.Unix(100, 0)
	cases := []struct {
		name string
		now  time.Time
		want bool
	}{
		{name: "before deadline", now: deadline.Add(-time.Nanosecond), want: false},
		{name: "at deadline", now: deadline, want: true},
		{name: "after deadline", now: deadline.Add(time.Nanosecond), want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := waitDeadlineElapsed(deadline, tc.now); got != tc.want {
				t.Fatalf("waitDeadlineElapsed(%s) = %v, want %v", tc.now, got, tc.want)
			}
		})
	}
}

// TestWaitResultKeepsAnEarlierSocketTimeoutOperational checks that a transport timeout before the requested wait
// deadline remains the existing unreachable-read error rather than a retryable wait timeout.
func TestWaitResultKeepsAnEarlierSocketTimeoutOperational(t *testing.T) {
	caller := &fakeCaller{err: context.DeadlineExceeded}
	cs := connect(t, New(caller, fakeIDs{}))

	res := callTool(t, cs, "work_wait_result", map[string]any{
		"work_id": "w6", "execution_request_id": "e6", "timeout_ms": 30000,
	})
	if !res.IsError || text(t, res) != unreachableRead {
		t.Fatalf("socket timeout result: error=%v text=%s, want operational error %q", res.IsError, text(t, res), unreachableRead)
	}
	if sent := caller.sent(); len(sent) != 1 || sent[0].Op != workv1.OpResult {
		t.Fatalf("socket timeout reads: %+v", sent)
	}
}

// TestWaitResultStopsOnCancellation checks that canceling the MCP context stops a pending wait after its current
// result read and does not start another poll.
func TestWaitResultStopsOnCancellation(t *testing.T) {
	called := make(chan struct{}, 1)
	caller := &resultSequenceCaller{
		responses: []workv1.Response{{V: workv1.Version, Error: &workv1.Error{Code: workv1.CodeNotFound, Message: "not ready"}}},
		onCall: func() {
			select {
			case called <- struct{}{}:
			default:
			}
		},
	}
	tools := &tools{caller: caller}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, _, err := tools.waitResult(ctx, nil, waitResultArgs{WorkID: "w4", ExecutionRequestID: "e4", TimeoutMS: 30000})
		done <- err
	}()
	select {
	case <-called:
	case <-time.After(time.Second):
		cancel()
		t.Fatal("wait did not perform its immediate read")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("wait error %v, want context cancellation", err)
		}
	case <-time.After(time.Second):
		t.Fatal("wait did not stop after cancellation")
	}
	if sent := caller.sent(); len(sent) != 1 {
		t.Fatalf("canceled wait made %d reads, want 1: %+v", len(sent), sent)
	}
}

// TestWaitResultReturnsOperationalErrors checks that only not_found is retried and an unknown work is returned as an
// actual work-core error.
func TestWaitResultReturnsOperationalErrors(t *testing.T) {
	want := workv1.Response{V: workv1.Version, Error: &workv1.Error{Code: workv1.CodeUnknownWork, Message: "unknown work"}}
	caller := &resultSequenceCaller{responses: []workv1.Response{want}}
	cs := connect(t, New(caller, fakeIDs{}))

	res := callTool(t, cs, "work_wait_result", map[string]any{
		"work_id": "missing", "execution_request_id": "e5", "timeout_ms": 10000,
	})
	wantText, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError || text(t, res) != string(wantText) {
		t.Fatalf("operational error: error=%v text=%s, want %s", res.IsError, text(t, res), wantText)
	}
	if sent := caller.sent(); len(sent) != 1 {
		t.Fatalf("operational error retried %d times: %+v", len(sent), sent)
	}
}

// TestRebindToolSendsTheRebindOperation checks that work_rebind sends the rebind operation of the work with the command
// id it names, without a payload, and that its answer carries the command id and the receipt.
func TestRebindToolSendsTheRebindOperation(t *testing.T) {
	caller := &fakeCaller{answer: workv1.Response{Receipt: &workv1.Receipt{CommandID: "mv-1", Applied: true}}}
	cs := connect(t, New(caller, fakeIDs{}))

	res := callTool(t, cs, "work_rebind", map[string]any{"work_id": "w1", "command_id": "mv-1"})
	if res.IsError || structuredOf(t, res)["command_id"] != "mv-1" {
		t.Fatalf("rebind result: error=%v structured=%v", res.IsError, structuredOf(t, res))
	}
	sent := caller.sent()
	if len(sent) != 1 || sent[0].Op != workv1.OpRebind || sent[0].WorkID != "w1" || sent[0].CommandID != "mv-1" || sent[0].Payload != nil {
		t.Fatalf("sent requests: %+v", sent)
	}
}
