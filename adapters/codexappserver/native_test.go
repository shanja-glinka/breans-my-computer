package codexappserver

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

type fakeTrackedRunner struct {
	*fakeRunner
	track func(context.Context, time.Duration) error
}

// StartTracked wraps the fake session in a tree proof with the requested test behavior.
func (r fakeTrackedRunner) StartTracked(ctx context.Context, p ports.Process, _ []*os.File) (ports.Session, error) {
	sess, err := r.Start(ctx, p)
	if err != nil {
		return nil, err
	}
	return &fakeTrackedSession{fakeSession: sess.(*fakeSession), track: r.track}, nil
}

type fakeTrackedSession struct {
	*fakeSession
	track func(context.Context, time.Duration) error
}

// EndTree exits the fake process only when verification succeeds.
func (s *fakeTrackedSession) EndTree(ctx context.Context, grace time.Duration) error {
	if s.track != nil {
		if err := s.track(ctx, grace); err != nil {
			return err
		}
	}
	s.exit()
	return nil
}

// nativeFakeHandler replies with the hands protocol's empty inventories and emits a live turn.
func nativeFakeHandler(f *fakeSession, req wireLine) {
	switch req.Method {
	case "hooks/list":
		f.respond(req.ID, map[string]any{"data": []any{map[string]any{
			"cwd": "/work", "hooks": []any{}, "warnings": []any{}, "errors": []any{},
		}}})
	case "mcpServerStatus/list":
		f.respond(req.ID, map[string]any{"data": []any{}})
	case "skills/list":
		f.respond(req.ID, map[string]any{"data": []any{map[string]any{"skills": []any{}}}})
	case "skills/extraRoots/set", "thread/resume":
		f.respond(req.ID, map[string]any{})
	case "thread/start":
		f.respond(req.ID, map[string]any{"thread": map[string]string{"id": "root"}})
	case "turn/start":
		f.emit(j("{'method':'turn/started','params':{'threadId':'root','turn':{'id':'live','status':'inProgress'}}}"))
		f.respond(req.ID, map[string]any{"turn": map[string]string{"id": "live"}})
	case "turn/steer":
		var params turnSteerParams
		_ = json.Unmarshal(req.Params, &params)
		f.respond(req.ID, map[string]string{"turnId": params.ExpectedTurnID})
	}
}

// launchNativeFake opens a dedicated fake server and starts a turn on its hands thread.
func launchNativeFake(t *testing.T, decide func(context.Context, ports.NativeCall) ports.NativeVerdict) (*fakeSession, ports.AgentServer, string) {
	t.Helper()
	runner := fakeTrackedRunner{fakeRunner: &fakeRunner{handle: handshakeThen(nativeFakeHandler)}}
	launcher, err := NewLauncher(Config{Sessions: runner})
	if err != nil {
		t.Fatal(err)
	}
	spec := specFor()
	spec.NativeCalls = decide
	cwd := t.TempDir()
	spec.Dir = cwd
	spec.SkillRoots = []string{cwd}
	agent, err := launcher.Launch(t.Context(), spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := agent.Close(); err != nil {
			t.Error(err)
		}
	})
	thread, err := agent.StartThread(t.Context(), ports.ThreadSpec{Cwd: cwd, Hands: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agent.StartTurn(t.Context(), thread, ports.TurnInput{Text: "test"}); err != nil {
		t.Fatal(err)
	}
	return runner.only(t), agent, cwd
}

func TestNativeApprovalScopesDecisionsAndSteersBeforeDeclining(t *testing.T) {
	var mu sync.Mutex
	var calls []ports.NativeCall
	f, agent, cwd := launchNativeFake(t, func(_ context.Context, call ports.NativeCall) ports.NativeVerdict {
		mu.Lock()
		calls = append(calls, call)
		mu.Unlock()
		switch call.CallID {
		case "allowed":
			return ports.NativeVerdict{Allow: true}
		case "panic":
			panic("test handler panic")
		default:
			return ports.NativeVerdict{Code: "not_asked", Text: "No access."}
		}
	})
	open := f.lastParams(t, "thread/start")
	if open["sandbox"] != "read-only" || open["approvalPolicy"] != "untrusted" {
		t.Fatalf("thread policy = %v", open)
	}
	if err := agent.ResumeThread(t.Context(), "kept", ports.ThreadSpec{Cwd: cwd, Hands: true}); err != nil {
		t.Fatal(err)
	}
	resume := f.lastParams(t, "thread/resume")
	if resume["sandbox"] != "read-only" || resume["approvalPolicy"] != "untrusted" {
		t.Fatalf("resume policy = %v", resume)
	}
	start := f.lastParams(t, "turn/start")
	if start["approvalPolicy"] != "untrusted" || !reflect.DeepEqual(start["sandboxPolicy"], map[string]any{"type": "dangerFullAccess"}) {
		t.Fatalf("turn policy = %v", start)
	}
	f.emit(j("{'method':'thread/started','params':{'thread':{'id':'child','parentThreadId':'root'}}}"))
	f.emit(j("{'method':'turn/started','params':{'threadId':'child','turn':{'id':'child-turn'}}}"))
	f.emit(j("{'id':1,'method':'item/commandExecution/requestApproval','params':{'threadId':'root','turnId':'live','itemId':'allowed','command':'ls'}}"))
	jsonEqual(t, answerFor(t, f, "1").Result, j("{'decision':'accept'}"))
	f.emit(j("{'method':'item/completed','params':{'threadId':'root','turnId':'live','item':{'type':'commandExecution','id':'allowed','status':'completed'}}}"))
	f.emit(j("{'id':2,'method':'item/fileChange/requestApproval','params':{'threadId':'child','turnId':'child-turn','itemId':'denied'}}"))
	jsonEqual(t, answerFor(t, f, "2").Result, j("{'decision':'decline'}"))
	f.emit(j("{'method':'item/completed','params':{'threadId':'child','turnId':'child-turn','item':{'type':'fileChange','id':'denied','status':'declined'}}}"))
	f.emit(j("{'id':3,'method':'item/fileChange/requestApproval','params':{'threadId':'child','turnId':'child-turn','itemId':'denied-again'}}"))
	f.emit(j("{'id':4,'method':'item/commandExecution/requestApproval','params':{'threadId':'unknown','turnId':'live','itemId':'allowed','command':'ls'}}"))
	f.emit(j("{'id':5,'method':'item/commandExecution/requestApproval','params':{'threadId':'root','turnId':'old','itemId':'allowed','command':'ls'}}"))
	f.emit(j("{'id':6,'method':'item/commandExecution/requestApproval','params':{'threadId':'root','turnId':'live','itemId':'allowed','kind':'writeStdin'}}"))
	f.emit(j("{'id':7,'method':'item/commandExecution/requestApproval','params':{'threadId':'root','turnId':'live','itemId':'panic','command':'ls'}}"))
	for _, id := range []string{"3", "4", "5", "6", "7"} {
		jsonEqual(t, answerFor(t, f, id).Result, j("{'decision':'decline'}"))
	}
	steers := 0
	for _, line := range f.lines() {
		if line.Method == "turn/steer" {
			steers++
			jsonEqual(t, line.Params, j("{'threadId':'child','expectedTurnId':'child-turn','input':[{'type':'text','text':'[Breans] No access.'}]}"))
		}
		if line.Method == "" && string(line.ID) == "2" && steers != 1 {
			t.Fatal("decline reached the CLI before the refusal steer")
		}
	}
	if steers != 1 {
		t.Fatalf("steer count = %d, want 1", steers)
	}
	f.emit(j("{'method':'item/completed','params':{'threadId':'child','turnId':'child-turn','item':{'type':'agentMessage','text':'child only'}}}"))
	f.emit(j("{'method':'item/completed','params':{'threadId':'root','turnId':'live','item':{'type':'agentMessage','text':'root answer'}}}"))
	for _, kind := range []ports.AgentEventKind{ports.AgentTurnStarted, ports.AgentMessageCompleted} {
		select {
		case event := <-agent.Events():
			if event.Kind != kind || event.ThreadID != "root" {
				t.Fatalf("root-only output = %+v, want %s", event, kind)
			}
		case <-time.After(time.Second):
			t.Fatalf("root event %s did not arrive", kind)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	want := []ports.NativeCall{
		{ThreadID: "root", TurnID: "live", CallID: "allowed", Tool: "exec_command", Class: "command"},
		{ThreadID: "child", ParentThreadID: "root", TurnID: "child-turn", CallID: "denied", Tool: "apply_patch", Class: "files"},
	}
	if len(calls) != 4 || !reflect.DeepEqual(calls[:2], want) {
		t.Fatalf("gate calls = %+v", calls)
	}
}

func TestNativeUnaskedReportsUnapprovedEffects(t *testing.T) {
	for _, item := range []string{
		"{'type':'commandExecution','id':'missing','status':'failed'}",
		"{'type':'fileChange','id':'missing','status':'completed'}",
		"{'type':'imageView','id':'missing'}",
		"{'type':'mcpToolCall','id':'missing','status':'failed'}",
	} {
		t.Run(item, func(t *testing.T) {
			f, agent, _ := launchNativeFake(t, func(context.Context, ports.NativeCall) ports.NativeVerdict {
				t.Error("completion without an approval should not consult the gate")
				return ports.NativeVerdict{Allow: true}
			})
			f.emit(j("{'method':'item/completed','params':{'threadId':'unregistered','turnId':'external','item':" + item + "}}"))
			select {
			case event := <-agent.Events():
				if event.Kind != ports.AgentTurnStarted {
					t.Fatalf("first event = %+v", event)
				}
			case <-time.After(time.Second):
				t.Fatal("turn did not start")
			}
			select {
			case event := <-agent.Events():
				if event.Kind != ports.AgentNativeUnasked || event.ThreadID != "root" || event.TurnID != "live" {
					t.Fatalf("unasked event = %+v", event)
				}
			case <-time.After(time.Second):
				t.Fatal("unapproved item did not reach the owner-facing thread")
			}
			expectDone(t, agent)
		})
	}
}

func TestNativeStdinChecksEachCallbackAndKeepsEvidenceUntilItemCompletion(t *testing.T) {
	calls := make(chan ports.NativeCall, 8)
	f, agent, _ := launchNativeFake(t, func(_ context.Context, call ports.NativeCall) ports.NativeVerdict {
		calls <- call
		return ports.NativeVerdict{Allow: call.CallID != "write_stdin:denied"}
	})
	f.emit(j("{'id':1,'method':'item/commandExecution/requestApproval','params':{'threadId':'root','turnId':'live','itemId':'shell','command':'sh'}}"))
	jsonEqual(t, answerFor(t, f, "1").Result, j("{'decision':'accept'}"))
	for i, approval := range []struct{ id, decision string }{{"first", "accept"}, {"denied", "decline"}, {"second", "accept"}} {
		id := string(rune('2' + i))
		f.emit(j("{'id':" + id + ",'method':'item/commandExecution/requestApproval','params':{'threadId':'root','turnId':'live','itemId':'shell','kind':'writeStdin','approvalId':'" + approval.id + "'}}"))
		jsonEqual(t, answerFor(t, f, id).Result, j("{'decision':'"+approval.decision+"'}"))
	}
	f.emit(j("{'id':5,'method':'item/commandExecution/requestApproval','params':{'threadId':'root','turnId':'live','itemId':'shell','kind':'humanCommand','command':'sh'}}"))
	f.emit(j("{'id':6,'method':'item/commandExecution/requestApproval','params':{'threadId':'root','turnId':'live','itemId':'shell','kind':'futureKind','command':'sh'}}"))
	f.emit(j("{'id':7,'method':'item/commandExecution/requestApproval','params':{'threadId':'root','turnId':'live','itemId':'shell','kind':'writeStdin','approvalId':'first'}}"))
	jsonEqual(t, answerFor(t, f, "5").Result, j("{'decision':'decline'}"))
	jsonEqual(t, answerFor(t, f, "6").Result, j("{'decision':'decline'}"))
	jsonEqual(t, answerFor(t, f, "7").Result, j("{'decision':'decline'}"))
	for _, want := range []string{"shell", "write_stdin:first", "write_stdin:denied", "write_stdin:second"} {
		select {
		case got := <-calls:
			if got.CallID != want || got.Class != "command" || (want != "shell" && got.Tool != "write_stdin") {
				t.Fatalf("gate call = %+v, want callback %s", got, want)
			}
		default:
			t.Fatalf("gate did not receive %s", want)
		}
	}
	select {
	case got := <-calls:
		t.Fatalf("unexpected gate call %+v", got)
	default:
	}
	f.emit(j("{'method':'turn/completed','params':{'threadId':'root','turn':{'id':'live','status':'completed'}}}"))
	f.emit(j("{'method':'item/completed','params':{'threadId':'root','turnId':'live','item':{'type':'commandExecution','id':'shell','status':'completed'}}}"))
	f.emit(j("{'method':'item/completed','params':{'threadId':'root','turnId':'live','item':{'type':'agentMessage','text':'after shell'}}}"))
	for _, kind := range []ports.AgentEventKind{ports.AgentTurnStarted, ports.AgentTurnCompleted, ports.AgentMessageCompleted} {
		select {
		case got := <-agent.Events():
			if got.Kind != kind {
				t.Fatalf("event = %+v, want %s", got, kind)
			}
		case <-time.After(time.Second):
			t.Fatalf("event %s did not arrive", kind)
		}
	}
}

func TestNativeApprovalDoesNotBlockReaderAndCannotOutliveTreeStop(t *testing.T) {
	entered, finished := make(chan struct{}), make(chan struct{})
	f, agent, _ := launchNativeFake(t, func(ctx context.Context, _ ports.NativeCall) ports.NativeVerdict {
		close(entered)
		<-ctx.Done()
		close(finished)
		return ports.NativeVerdict{Allow: true}
	})
	f.emit(j("{'id':1,'method':'item/commandExecution/requestApproval','params':{'threadId':'root','turnId':'live','itemId':'one','command':'ls'}}"))
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("gate not invoked")
	}
	f.emit(j("{'id':2,'method':'execCommandApproval','params':{}}"))
	jsonEqual(t, answerFor(t, f, "2").Result, j("{'decision':'denied'}"))
	if err := agent.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-finished:
	default:
		t.Fatal("the native callback outlived process close")
	}
	for _, line := range f.lines() {
		if line.Method == "" && string(line.ID) == "1" && string(line.Result) != `{"decision":"decline"}` {
			t.Fatalf("approval during shutdown = %s", line.Result)
		}
	}
}

func TestNativeImageUsesOnlyApprovedLocalFiles(t *testing.T) {
	f, _, cwd := launchNativeFake(t, func(_ context.Context, call ports.NativeCall) ports.NativeVerdict {
		return ports.NativeVerdict{Allow: call.Class == "files" && call.Tool == "view_image" && call.CallID == "allow"}
	})
	if err := os.WriteFile(filepath.Join(cwd, "pixel.png"), []byte("\x89PNG\r\n\x1a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.emit(j("{'id':1,'method':'item/tool/call','params':{'threadId':'root','turnId':'live','callId':'deny','tool':'view_image','arguments':{'path':'pixel.png'}}}"))
	f.emit(j("{'id':2,'method':'item/tool/call','params':{'threadId':'root','turnId':'live','callId':'allow','tool':'view_image','arguments':{'path':'pixel.png'}}}"))
	jsonEqual(t, answerFor(t, f, "1").Result, j("{'success':false,'contentItems':[{'type':'inputText','text':'tool unavailable'}]}"))
	jsonEqual(t, answerFor(t, f, "2").Result, j("{'success':true,'contentItems':[{'type':'inputImage','imageUrl':'data:image/png;base64,iVBORw0KGgo='}]}"))
}

func TestNativeHandsRequireTrackedProcessAndEmptyExtensions(t *testing.T) {
	spec := specFor()
	spec.NativeCalls = func(context.Context, ports.NativeCall) ports.NativeVerdict {
		return ports.NativeVerdict{Allow: true}
	}
	r := &fakeRunner{}
	launcher, err := NewLauncher(Config{Sessions: r})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := launcher.Launch(t.Context(), spec); !errors.Is(err, ports.ErrNotStarted) || len(r.starts) != 0 {
		t.Fatalf("untracked launch: %v, starts = %d", err, len(r.starts))
	}
	r.handle = handshakeThen(func(f *fakeSession, req wireLine) {
		if req.Method == "hooks/list" {
			f.respond(req.ID, map[string]any{"data": []any{map[string]string{"id": "unexpected"}}})
		}
	})
	launcher, err = NewLauncher(Config{Sessions: fakeTrackedRunner{fakeRunner: r}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := launcher.Launch(t.Context(), spec); err == nil {
		t.Fatal("hands launched with configured hooks")
	}
	if r.only(t).finalizeCount() != 1 {
		t.Fatal("a process rejected during extension checks was not closed")
	}
}

func TestAppServerWithoutHandsKeepsExactArgumentsAndReplies(t *testing.T) {
	r := &fakeRunner{handle: handshakeThen(nativeFakeHandler)}
	launcher, err := NewLauncher(Config{Sessions: r})
	if err != nil {
		t.Fatal(err)
	}
	spec := specFor()
	spec.Settings = []string{`features.shell_tool=false`, `features.unified_exec=false`}
	srv, err := launcher.Launch(t.Context(), spec)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv.Close() }()
	wantArgs := []string{spec.Bin, "app-server", "-c", spec.Settings[0], "-c", spec.Settings[1]}
	if got := r.process(t).Argv; !reflect.DeepEqual(got, wantArgs) {
		t.Fatalf("ordinary argv = %q, want %q", got, wantArgs)
	}
	if _, err := srv.StartThread(t.Context(), ports.ThreadSpec{Cwd: "/ordinary", Sandbox: "read-only", ApprovalPolicy: "never"}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.StartTurn(t.Context(), "root", ports.TurnInput{Text: "hello"}); err != nil {
		t.Fatal(err)
	}
	f := r.only(t)
	f.emit(j("{'id':7,'method':'item/commandExecution/requestApproval','params':{'threadId':'root','turnId':'live','itemId':'x','command':'ls'}}"))
	f.emit(j("{'id':8,'method':'execCommandApproval','params':{}}"))
	_ = answerFor(t, f, "8")
	want := map[string]string{
		"thread/start": `{"cwd":"/ordinary","sandbox":"read-only","approvalPolicy":"never","ephemeral":false}`,
		"turn/start":   `{"threadId":"root","input":[{"type":"text","text":"hello"}]}`,
		"7":            `{"decision":"decline"}`,
		"8":            `{"decision":"denied"}`,
	}
	for _, frame := range f.lines() {
		key, value := frame.Method, frame.Params
		if key == "" {
			key, value = string(frame.ID), frame.Result
		}
		if expected, ok := want[key]; ok {
			if string(value) != expected {
				t.Errorf("%s bytes = %s, want %s", key, value, expected)
			}
			delete(want, key)
		}
	}
	if len(want) != 0 || f.hasWrite("hooks/list") || f.hasWrite("mcpServerStatus/list") {
		t.Fatalf("ordinary request sequence changed, missing %v", want)
	}
}
