package codexappserver

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// specFor is the spec of the test servers.
func specFor() ports.AgentServerSpec {
	return ports.AgentServerSpec{
		Bin:           "/opt/codex/bin/codex",
		Env:           []string{"CODEX_HOME=/home/p1/.codex", "HOME=/home/p1", "PATH=/usr/bin"},
		Dir:           "/home/p1/work",
		Principal:     "principal-1",
		ClientName:    "agent-threads",
		ClientVersion: "test",
	}
}

// launchFake starts a server over a fake process scripted by handle, after the handshake.
func launchFake(t *testing.T, handle func(f *fakeSession, req wireLine)) (*fakeRunner, ports.AgentServer) {
	t.Helper()
	runner := &fakeRunner{handle: handshakeThen(handle)}
	l, err := NewLauncher(Config{Sessions: runner, HandshakeTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	srv, err := l.Launch(t.Context(), specFor())
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	return runner, srv
}

// waitFor polls cond until it holds or the test fails.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// within runs fn and fails the test when fn does not return in d.
func within(t *testing.T, d time.Duration, what string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("%s did not return within %s", what, d)
	}
}

// nextEvent returns the next event of srv, failing when none comes in time or the stream closed.
func nextEvent(t *testing.T, srv ports.AgentServer) ports.AgentEvent {
	t.Helper()
	select {
	case ev, ok := <-srv.Events():
		if !ok {
			t.Fatal("events closed while an event was expected")
		}
		return ev
	case <-time.After(5 * time.Second):
		t.Fatal("no event within 5s")
	}
	return ports.AgentEvent{}
}

// expectEventsClosed fails unless srv.Events is closed within a few seconds; events still queued are dropped.
func expectEventsClosed(t *testing.T, srv ports.AgentServer) {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		select {
		case _, ok := <-srv.Events():
			if !ok {
				return
			}
		case <-timeout:
			t.Fatal("events not closed")
		}
	}
}

// expectDone fails unless Done is closed within a few seconds.
func expectDone(t *testing.T, srv ports.AgentServer) {
	t.Helper()
	select {
	case <-srv.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("Done not closed")
	}
}

// answerFor waits for the client's answer to the server request with the raw id and returns it.
func answerFor(t *testing.T, f *fakeSession, rawID string) wireLine {
	t.Helper()
	var got wireLine
	waitFor(t, "answer "+rawID, func() bool {
		for _, l := range f.lines() {
			if l.Method == "" && string(l.ID) == rawID {
				got = l
				return true
			}
		}
		return false
	})
	return got
}

// jsonEqual fails unless the raw JSON holds the same value as want.
func jsonEqual(t *testing.T, raw json.RawMessage, want string) {
	t.Helper()
	var got, exp any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	if err := json.Unmarshal([]byte(want), &exp); err != nil {
		t.Fatalf("decode want %s: %v", want, err)
	}
	if !reflect.DeepEqual(got, exp) {
		t.Fatalf("got %s, want %s", raw, want)
	}
}

// turnJSON is one turn of a thread/turns/list page.
func turnJSON(id, status string, items ...map[string]any) map[string]any {
	return map[string]any{"id": id, "status": status, "items": items}
}

// userItem is a user message with its client id.
func userItem(clientID string) map[string]any {
	return map[string]any{"type": "userMessage", "id": "item-" + clientID, "clientId": clientID, "content": []any{}}
}

// nullClientItem is a user message without a client id.
func nullClientItem() map[string]any {
	return map[string]any{"type": "userMessage", "id": "item-null", "clientId": nil, "content": []any{}}
}

// agentItem is a message of the model.
func agentItem() map[string]any {
	return map[string]any{"type": "agentMessage", "id": "item-agent", "text": "reply"}
}

// sameUsage reports whether two usages hold the same counters; nil equals nil only.
func sameUsage(a, b *ports.AgentUsage) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func TestLaunchPerformsHandshakeAndCloseFinalizes(t *testing.T) {
	runner, srv := launchFake(t, nil)
	f := runner.only(t)
	p := runner.process(t)
	if got := strings.Join(p.Argv, " "); got != "/opt/codex/bin/codex app-server" {
		t.Fatalf("argv = %q", got)
	}
	if p.Dir != "/home/p1/work" || p.Principal != "principal-1" || p.MaxOutput != math.MaxInt-1 || p.Grace <= 0 {
		t.Fatalf("process = %+v", p)
	}
	lines := f.lines()
	if len(lines) < 2 || lines[0].Method != "initialize" || lines[1].Method != "initialized" {
		t.Fatalf("handshake lines = %+v", lines)
	}
	params := string(lines[0].Params)
	if !strings.Contains(params, j("'name':'agent-threads'")) || !strings.Contains(params, j("'experimentalApi':true")) {
		t.Fatalf("initialize params = %s", params)
	}
	if string(lines[1].Params) != "{}" || len(lines[1].ID) != 0 {
		t.Fatalf("initialized = %+v", lines[1])
	}
	if err := srv.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if n := f.finalizeCount(); n != 1 {
		t.Fatalf("finalized %d times, want 1", n)
	}
	expectDone(t, srv)
	expectEventsClosed(t, srv)
	if err := srv.Close(); err != nil {
		t.Fatalf("second close: %v", err)
	}
}

func TestLaunchWithSettingsAndToolHandlerAddsArguments(t *testing.T) {
	runner := &fakeRunner{handle: handshakeThen(nil)}
	l, err := NewLauncher(Config{Sessions: runner, HandshakeTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	spec := specFor()
	spec.Settings = []string{"mcp_servers.threads.url=\"http://127.0.0.1:9/mcp\"", "model_reasoning_effort=\"low\""}
	srv, err := l.Launch(t.Context(), spec)
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	defer func() { _ = srv.Close() }()
	want := []string{"/opt/codex/bin/codex", "app-server", "-c", spec.Settings[0], "-c", spec.Settings[1]}
	if got := runner.process(t).Argv; !reflect.DeepEqual(got, want) {
		t.Fatalf("argv = %q, want %q", got, want)
	}
}

func TestLaunchValidatesSpecAndStart(t *testing.T) {
	if _, err := NewLauncher(Config{}); err == nil {
		t.Fatal("NewLauncher without sessions succeeded")
	}
	boom := errors.New("spawn failed")
	runner := &fakeRunner{startErr: boom}
	l, _ := NewLauncher(Config{Sessions: runner})
	if _, err := l.Launch(t.Context(), specFor()); !errors.Is(err, ports.ErrNotStarted) || !errors.Is(err, boom) {
		t.Fatalf("start failure = %v", err)
	}
	empty := specFor()
	empty.Bin = ""
	if _, err := l.Launch(t.Context(), empty); !errors.Is(err, ports.ErrNotStarted) {
		t.Fatalf("empty binary = %v", err)
	}
}

func TestHandshakeTimeoutEndsTheProcess(t *testing.T) {
	runner := &fakeRunner{handle: func(*fakeSession, wireLine) {}}
	l, _ := NewLauncher(Config{Sessions: runner, HandshakeTimeout: 50 * time.Millisecond})
	if _, err := l.Launch(t.Context(), specFor()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("launch without an initialize answer = %v", err)
	}
	if n := runner.only(t).killCount(); n < 1 {
		t.Fatalf("killed %d times, want at least 1", n)
	}
}

func TestLaunchContextDoesNotEndTheServer(t *testing.T) {
	runner := &fakeRunner{handle: handshakeThen(func(f *fakeSession, req wireLine) {
		if req.Method == "thread/start" {
			f.respond(req.ID, map[string]any{"thread": map[string]any{"id": "th-1"}})
		}
	})}
	l, _ := NewLauncher(Config{Sessions: runner, HandshakeTimeout: time.Second})
	ctx, cancel := context.WithCancel(t.Context())
	srv, err := l.Launch(ctx, specFor())
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	defer func() { _ = srv.Close() }()
	cancel()
	id, err := srv.StartThread(t.Context(), ports.ThreadSpec{Cwd: "/w"})
	if err != nil || id != "th-1" {
		t.Fatalf("StartThread after the launch context ended = %q, %v", id, err)
	}
	if n := runner.only(t).killCount(); n != 0 {
		t.Fatalf("killed %d times while the server runs", n)
	}
}

func TestThreadAndTurnRequests(t *testing.T) {
	runner, srv := launchFake(t, func(f *fakeSession, req wireLine) {
		switch req.Method {
		case "thread/start":
			f.respond(req.ID, map[string]any{"thread": map[string]any{"id": "th-1"}})
		case "thread/resume":
			if paramOf(req, "threadId") == "gone" {
				f.fail(req.ID, -32600, "no rollout found for thread id gone")
				return
			}
			f.respond(req.ID, map[string]any{})
		case "turn/start":
			f.respond(req.ID, map[string]any{"turn": map[string]any{"id": "tu-1", "status": "inProgress"}})
		case "turn/steer":
			if paramOf(req, "expectedTurnId") != "tu-1" {
				f.fail(req.ID, -32600, "no active turn to steer")
				return
			}
			f.respond(req.ID, map[string]any{"turnId": "tu-1"})
		case "turn/interrupt":
			if paramOf(req, "turnId") == "tu-old" {
				f.fail(req.ID, -32600, "no active turn")
				return
			}
			f.respond(req.ID, map[string]any{})
		}
	})
	ctx := t.Context()
	f := runner.only(t)
	id, err := srv.StartThread(ctx, ports.ThreadSpec{Cwd: "/work", BaseInstructions: "be brief", Model: "m-1", Effort: "high", Sandbox: "read-only", ApprovalPolicy: "never", Config: map[string]any{"mcp_servers.threads.url": "http://127.0.0.1:9/mcp"}})
	if err != nil || id != "th-1" {
		t.Fatalf("StartThread = %q, %v", id, err)
	}
	sp := f.lastParams(t, "thread/start")
	cfg, _ := sp["config"].(map[string]any)
	if sp["cwd"] != "/work" || sp["sandbox"] != "read-only" || sp["approvalPolicy"] != "never" || sp["ephemeral"] != false || cfg["model_reasoning_effort"] != "high" || cfg["mcp_servers.threads.url"] == nil {
		t.Fatalf("thread/start params = %v", sp)
	}
	if err := srv.ResumeThread(ctx, "th-1", ports.ThreadSpec{Cwd: "/work"}); err != nil {
		t.Fatalf("ResumeThread: %v", err)
	}
	if err := srv.ResumeThread(ctx, "gone", ports.ThreadSpec{}); !errors.Is(err, ports.ErrThreadNotFound) {
		t.Fatalf("ResumeThread of a gone thread = %v", err)
	}
	turn, err := srv.StartTurn(ctx, "th-1", ports.TurnInput{ClientMessageID: "cmd-1", Text: "hi", Images: []string{"/tmp/a.png"}, Audio: "/tmp/voice.wav", Effort: "low"})
	if err != nil || turn != "tu-1" {
		t.Fatalf("StartTurn = %q, %v", turn, err)
	}
	tp := f.lastParams(t, "turn/start")
	input, _ := tp["input"].([]any)
	if tp["clientUserMessageId"] != "cmd-1" || tp["effort"] != "low" || len(input) != 3 {
		t.Fatalf("turn/start params = %v", tp)
	}
	first, _ := input[0].(map[string]any)
	second, _ := input[1].(map[string]any)
	third, _ := input[2].(map[string]any)
	if third["type"] != "localAudio" || third["path"] != "/tmp/voice.wav" || len(third) != 2 || first["type"] != "text" || first["text"] != "hi" || second["type"] != "localImage" || second["path"] != "/tmp/a.png" {
		t.Fatalf("turn/start input = %v", input)
	}
	if got, err := srv.SteerTurn(ctx, "th-1", "tu-1", ports.TurnInput{ClientMessageID: "cmd-2", Text: "more"}); err != nil || got != "tu-1" {
		t.Fatalf("SteerTurn = %q, %v", got, err)
	}
	if _, err := srv.SteerTurn(ctx, "th-1", "tu-0", ports.TurnInput{ClientMessageID: "cmd-3", Text: "late"}); !errors.Is(err, ports.ErrNoActiveTurn) {
		t.Fatalf("SteerTurn on a finished turn = %v", err)
	}
	if err := srv.InterruptTurn(ctx, "th-1", "tu-old"); err != nil {
		t.Fatalf("InterruptTurn of an ended turn = %v", err)
	}
	if err := srv.InterruptTurn(ctx, "th-1", "tu-1"); err != nil {
		t.Fatalf("InterruptTurn: %v", err)
	}
}

func TestUserMessagesReadsEveryPage(t *testing.T) {
	runner, srv := launchFake(t, func(f *fakeSession, req wireLine) {
		if req.Method != "thread/turns/list" {
			f.fail(req.ID, -32601, "unexpected method")
			return
		}
		var p struct {
			Cursor *string `json:"cursor"`
		}
		_ = json.Unmarshal(req.Params, &p)
		if p.Cursor == nil {
			f.respond(req.ID, map[string]any{"data": []any{turnJSON("tu-1", "completed", userItem("cmd-1"), agentItem())}, "nextCursor": "c2"})
			return
		}
		f.respond(req.ID, map[string]any{"data": []any{turnJSON("tu-2", "interrupted", userItem("cmd-2"), nullClientItem())}, "nextCursor": nil})
	})
	msgs, err := srv.UserMessages(t.Context(), "th-1")
	if err != nil {
		t.Fatalf("UserMessages: %v", err)
	}
	want := []ports.ThreadUserMessage{
		{ClientMessageID: "cmd-1", TurnID: "tu-1", TurnStatus: "completed"},
		{ClientMessageID: "cmd-2", TurnID: "tu-2", TurnStatus: "interrupted"},
	}
	if !reflect.DeepEqual(msgs, want) {
		t.Fatalf("UserMessages = %+v, want %+v", msgs, want)
	}
	last := runner.only(t).lastParams(t, "thread/turns/list")
	if last["cursor"] != "c2" || last["itemsView"] != "full" || last["sortDirection"] != "asc" {
		t.Fatalf("second page params = %v", last)
	}
}

func TestEventsAreReducedInOrder(t *testing.T) {
	runner, srv := launchFake(t, nil)
	f := runner.only(t)
	lines := []string{
		j("{'method':'thread/status/changed','params':{'threadId':'th-1'}}"),
		"not json",
		"[1,2]",
		j("{'id':'x','result':{}}"),
		j("{'id':999,'result':{}}"),
		j("{'method':'turn/started','params':{'threadId':'th-1','turn':{'id':'tu-1','status':'inProgress','items':[]}}}"),
		j("{'method':'item/completed','params':{'threadId':'th-1','turnId':'tu-1','item':{'type':'userMessage','id':'i1','clientId':'cmd-1','content':[{'type':'text','text':'private words'}]}}}"),
		j("{'method':'item/completed','params':{'threadId':'th-1','turnId':'tu-1','item':{'type':'userMessage','id':'i9','clientId':null,'content':[]}}}"),
		j("{'method':'item/started','params':{'threadId':'th-1','turnId':'tu-1','item':{'type':'mcpToolCall','id':'i2','server':'threads','tool':'post','status':'inProgress'}}}"),
		j("{'method':'item/completed','params':{'threadId':'th-1','turnId':'tu-1','item':{'type':'mcpToolCall','id':'i2','server':'threads','tool':'post','status':'completed'}}}"),
		j("{'method':'item/started','params':{'threadId':'th-1','turnId':'tu-1','item':{'type':'dynamicToolCall','id':'i3','tool':'save_note','status':'inProgress'}}}"),
		j("{'method':'item/completed','params':{'threadId':'th-1','turnId':'tu-1','item':{'type':'agentMessage','id':'i4','text':'Hello'}}}"),
		j("{'method':'thread/tokenUsage/updated','params':{'threadId':'th-1','turnId':'tu-1','tokenUsage':{'total':{'inputTokens':10,'cachedInputTokens':4,'outputTokens':7,'reasoningOutputTokens':0,'totalTokens':17,'cacheWriteInputTokens':0},'last':{'inputTokens':10,'cachedInputTokens':4,'outputTokens':7,'reasoningOutputTokens':0,'totalTokens':17,'cacheWriteInputTokens':0}}}}"),
		j("{'method':'turn/completed','params':{'threadId':'th-1','turn':{'id':'tu-1','status':'failed','error':{'message':'boom'},'items':[]}}}"),
		j("{'method':'error','params':{'threadId':'th-1','turnId':'tu-1','willRetry':false,'error':{'message':'server issue'}}}"),
	}
	for _, l := range lines {
		f.emit(l)
	}
	type want struct {
		kind                                ports.AgentEventKind
		client, text, tool, status, errText string
		usage                               *ports.AgentUsage
	}
	wants := []want{
		{kind: ports.AgentTurnStarted},
		{kind: ports.AgentUserMessageCompleted, client: "cmd-1"},
		{kind: ports.AgentToolCallStarted, tool: "threads.post", status: "inProgress"},
		{kind: ports.AgentToolCallCompleted, tool: "threads.post", status: "completed"},
		{kind: ports.AgentToolCallStarted, tool: "save_note", status: "inProgress"},
		{kind: ports.AgentMessageCompleted, text: "Hello"},
		{kind: ports.AgentTokenUsage, usage: &ports.AgentUsage{InputTokens: 10, CachedInputTokens: 4, OutputTokens: 7}},
		{kind: ports.AgentTurnCompleted, status: "failed", errText: "boom"},
		{kind: ports.AgentServerError, errText: "server issue"},
	}
	for i, w := range wants {
		ev := nextEvent(t, srv)
		if ev.Kind != w.kind || ev.ThreadID != "th-1" || ev.TurnID != "tu-1" || ev.ClientMessageID != w.client || ev.Text != w.text || ev.Tool != w.tool || ev.Status != w.status || ev.Error != w.errText || ev.At.IsZero() || !sameUsage(ev.Usage, w.usage) {
			t.Fatalf("event %d = %+v, want %+v", i, ev, w)
		}
	}
	select {
	case ev := <-srv.Events():
		t.Fatalf("unexpected event %+v", ev)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestResponsesAreNotBlockedBySlowConsumer(t *testing.T) {
	_, srv := launchFake(t, func(f *fakeSession, req wireLine) {
		if req.Method != "thread/start" {
			return
		}
		for range 600 {
			f.notify("thread/tokenUsage/updated", map[string]any{"threadId": "th-1", "turnId": "tu-1", "tokenUsage": map[string]any{"total": map[string]any{"inputTokens": 1, "cachedInputTokens": 0, "outputTokens": 1}}})
		}
		f.respond(req.ID, map[string]any{"thread": map[string]any{"id": "th-1"}})
	})
	var id string
	var err error
	within(t, 5*time.Second, "StartThread with no consumer of Events", func() {
		id, err = srv.StartThread(t.Context(), ports.ThreadSpec{Cwd: "/w"})
	})
	if err != nil || id != "th-1" {
		t.Fatalf("StartThread = %q, %v", id, err)
	}
	for i := range 600 {
		if ev := nextEvent(t, srv); ev.Kind != ports.AgentTokenUsage {
			t.Fatalf("event %d = %s, want token_usage", i, ev.Kind)
		}
	}
}

func TestServerRequestsAreAnswered(t *testing.T) {
	runner, _ := launchFake(t, nil)
	f := runner.only(t)
	f.emit(j("{'id':77,'method':'item/commandExecution/requestApproval','params':{'threadId':'th-1','turnId':'tu-1','itemId':'i1','command':'ls'}}"))
	f.emit(j("{'id':'req-abc','method':'item/tool/call','params':{'threadId':'th-1','turnId':'tu-1','callId':'c1','tool':'save_note','arguments':{'text':'x'}}}"))
	f.emit(j("{'id':5,'method':'execCommandApproval','params':{}}"))
	f.emit(j("{'id':6,'method':'item/tool/requestUserInput','params':{}}"))
	f.emit(j("{'id':7,'method':'mcpServer/elicitation/request','params':{}}"))
	f.emit(j("{'id':8,'method':'attestation/generate','params':{}}"))
	jsonEqual(t, answerFor(t, f, "77").Result, j("{'decision':'decline'}"))
	jsonEqual(t, answerFor(t, f, "\"req-abc\"").Result, j("{'success':false,'contentItems':[{'type':'inputText','text':'tool unavailable'}]}"))
	jsonEqual(t, answerFor(t, f, "5").Result, j("{'decision':'denied'}"))
	jsonEqual(t, answerFor(t, f, "6").Result, j("{'answers':{}}"))
	jsonEqual(t, answerFor(t, f, "7").Result, j("{'action':'decline'}"))
	if e := answerFor(t, f, "8").Error; !strings.Contains(string(e), "-32601") {
		t.Fatalf("unknown server request error = %s", e)
	}
}

func TestToolCallsReportSearchAndCloseCancelsThem(t *testing.T) {
	runner := &fakeRunner{handle: handshakeThen(nil)}
	l, _ := NewLauncher(Config{Sessions: runner, HandshakeTimeout: time.Second})
	spec := specFor()
	started := make(chan struct{})
	cancelled := make(chan struct{})
	spec.ToolCalls = func(ctx context.Context, call ports.ToolCall) ports.ToolResult {
		switch call.Tool {
		case "boom":
			panic("handler failure")
		case "slow":
			close(started)
			<-ctx.Done()
			close(cancelled)
			return ports.ToolResult{Success: false, Text: "cancelled"}
		case "searched":
			return ports.ToolResult{Success: call.Searched, Text: strconv.FormatBool(call.SearchedNow)}
		}
		return ports.ToolResult{Success: true, Text: "saved " + string(call.Arguments)}
	}
	srv, err := l.Launch(t.Context(), spec)
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	f := runner.only(t)
	f.emit(j("{'id':1,'method':'item/tool/call','params':{'threadId':'th-1','turnId':'tu-1','callId':'c1','tool':'note','arguments':{'k':'v'}}}"))
	f.emit(j("{'id':2,'method':'item/tool/call','params':{'threadId':'th-1','turnId':'tu-1','callId':'c2','tool':'boom','arguments':{}}}"))
	f.emit(j("{'id':3,'method':'item/tool/call','params':{'threadId':'th-1','turnId':'tu-1','callId':'c3','tool':'slow','arguments':{}}}"))
	jsonEqual(t, answerFor(t, f, "1").Result, toolJSON(true, "saved {\"k\":\"v\"}"))
	jsonEqual(t, answerFor(t, f, "2").Result, j("{'success':false,'contentItems':[{'type':'inputText','text':'tool unavailable'}]}"))
	// A call after a web search says so although nobody has read the event of the search; another thread has not searched.
	f.emit(j("{'method':'item/started','params':{'threadId':'th-1','turnId':'tu-1','item':{'type':'webSearch','id':'w1'}}}"))
	f.emit(j("{'id':4,'method':'item/tool/call','params':{'threadId':'th-1','turnId':'tu-1','callId':'c4','tool':'searched','arguments':{}}}"))
	f.emit(j("{'id':5,'method':'item/tool/call','params':{'threadId':'th-2','turnId':'tu-2','callId':'c5','tool':'searched','arguments':{}}}"))
	f.emit(j("{'id':6,'method':'item/tool/call','params':{'threadId':'th-1','turnId':'tu-3','callId':'c6','tool':'searched','arguments':{}}}"))
	jsonEqual(t, answerFor(t, f, "4").Result, toolJSON(true, "true"))
	jsonEqual(t, answerFor(t, f, "5").Result, toolJSON(false, "false"))
	jsonEqual(t, answerFor(t, f, "6").Result, toolJSON(true, "false"))
	<-started
	within(t, 5*time.Second, "Close with a running tool call", func() {
		_ = srv.Close()
	})
	select {
	case <-cancelled:
	default:
		t.Fatal("Close returned before the running tool call saw its cancellation")
	}
	expectEventsClosed(t, srv)
}

func TestExitFailsPendingAndLaterCalls(t *testing.T) {
	runner, srv := launchFake(t, func(*fakeSession, wireLine) {})
	f := runner.only(t)
	errc := make(chan error, 1)
	go func() {
		_, err := srv.StartThread(t.Context(), ports.ThreadSpec{Cwd: "/w"})
		errc <- err
	}()
	waitFor(t, "thread/start on the wire", func() bool { return f.hasWrite("thread/start") })
	f.exit()
	select {
	case err := <-errc:
		if !errors.Is(err, ports.ErrServerExited) {
			t.Fatalf("pending call = %v, want ErrServerExited", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("pending call not failed by the exit")
	}
	if _, err := srv.StartTurn(t.Context(), "th-1", ports.TurnInput{Text: "x"}); !errors.Is(err, ports.ErrServerExited) {
		t.Fatalf("later call = %v, want ErrServerExited", err)
	}
	expectDone(t, srv)
	expectEventsClosed(t, srv)
	if err := srv.Close(); err != nil {
		t.Fatalf("close after exit: %v", err)
	}
}

func TestCancelledCallDropsItsLateResponse(t *testing.T) {
	_, srv := launchFake(t, func(f *fakeSession, req wireLine) {
		switch req.Method {
		case "turn/start":
			go func() {
				time.Sleep(100 * time.Millisecond)
				f.respond(req.ID, map[string]any{"turn": map[string]any{"id": "late"}})
			}()
		case "thread/start":
			f.respond(req.ID, map[string]any{"thread": map[string]any{"id": "th-2"}})
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if _, err := srv.StartTurn(ctx, "th-1", ports.TurnInput{Text: "slow"}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("cancelled StartTurn = %v", err)
	}
	time.Sleep(150 * time.Millisecond)
	id, err := srv.StartThread(t.Context(), ports.ThreadSpec{Cwd: "/w"})
	if err != nil || id != "th-2" {
		t.Fatalf("StartThread after a dropped response = %q, %v", id, err)
	}
}

func TestCloseLeavesNoGoroutines(t *testing.T) {
	before := runtime.NumGoroutine()
	runner := &fakeRunner{handle: handshakeThen(nil)}
	l, _ := NewLauncher(Config{Sessions: runner, HandshakeTimeout: time.Second})
	srv, err := l.Launch(t.Context(), specFor())
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	if err := srv.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for runtime.NumGoroutine() > before {
		if time.Now().After(deadline) {
			t.Fatalf("goroutines after close = %d, before launch = %d", runtime.NumGoroutine(), before)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// toolJSON is the result of an item/tool/call answer with one text item.
func toolJSON(success bool, text string) string {
	raw, _ := json.Marshal(map[string]any{"success": success, "contentItems": []any{map[string]any{"type": "inputText", "text": text}}})
	return string(raw)
}
