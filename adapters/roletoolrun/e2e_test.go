package roletoolrun_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/clock"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/workrole"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/roletoolrun"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/workapi"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

const (
	workID = "w-tools"
	owner  = "owner-1"
)

// toolRig is the owner's computer in process: the real store of the works, the real executor and the private socket the host
// calls, with no model and no network (IMPL-070 B5a, D-129).
type toolRig struct {
	store  *worksqlite.Store
	skills *workruntime.Skills
	client *workapi.Client
	dir    string
	n      int
}

func newToolRig(t *testing.T) *toolRig {
	t.Helper()
	return newToolRigWithGitHub(t, nil)
}

func newToolRigWithGitHub(t *testing.T, github workruntime.GitHubReader) *toolRig {
	t.Helper()
	// A socket path is short on macOS; the temporary directory of a test is too long for it.
	short, err := os.MkdirTemp("", "wt")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(short) })
	if err := os.Chmod(short, 0o700); err != nil {
		t.Fatal(err)
	}
	store, err := worksqlite.Open(context.Background(), filepath.Join(short, "data"), clock.NewSystem())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	r := &toolRig{store: store, dir: short}
	r.skills = workruntime.NewSkills(store).WithClock(clock.NewSystem()).
		WithResultChecks(workruntime.NewResultChecks(store, store, roletoolrun.Executor{}, clock.NewSystem(), short))
	w := work.Work{ID: workID, OwnerID: owner, ConfigRevision: "cfg", RepresentativeID: "lead", Participants: []work.Participant{
		{ID: "lead", AgentID: "agent-lead", Roles: []string{"member"}, DefaultRole: "member"},
		{ID: "bob", AgentID: "agent-bob", Roles: []string{"other"}, DefaultRole: "other"},
	}, Roles: []work.RoleSpec{{Key: "member"}, {Key: "other"}}, Limits: work.Limits{MaxParallelPerParticipant: 1, MaxAttempts: 5}}
	r.apply(t, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.RegisterWork(work.RegisterWorkInput{CommandRef: "register", Origin: threadcore.OriginSystem, Work: w})
	})
	for _, task := range []struct{ id, to string }{{"t-lead", "lead"}, {"t-bob", "bob"}} {
		r.apply(t, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return s.AcceptMessage(work.AcceptMessageInput{CommandRef: "accept-" + task.id, Origin: threadcore.OriginHuman, AuthorID: owner, ItemID: task.id, MessageID: "m-" + task.id, AddressedTo: task.to, Text: "do " + task.id})
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	deps := workapi.Deps{
		Commands: workruntime.NewCommand(store), Registrar: workruntime.NewRegisterWork(store), States: store, Catalog: store,
		ParticipantSkills: r.skills,
		ParticipantTools:  workruntime.NewRoleToolCalls(store, store, store, roletoolrun.Executor{}, clock.NewSystem(), short).WithGitHub(github),
	}
	sock := filepath.Join(short, "wc.sock")
	server, err := workapi.Listen(ctx, sock, deps, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = server.Serve(ctx) }()
	t.Cleanup(func() { _ = server.Close() })
	r.client = workapi.NewClient(sock, 30*time.Second)
	return r
}

func (r *toolRig) apply(t *testing.T, fn workstate.Transition) {
	t.Helper()
	r.n++
	if _, _, err := r.store.Apply(context.Background(), workID, "fx-"+string(rune('a'+r.n)), "fp-"+string(rune('a'+r.n)), fn); err != nil {
		t.Fatal(err)
	}
}

// attempt schedules the participant and opens the version-2 catalog for it, as the host does before the CLI starts.
func (r *toolRig) attempt(t *testing.T, who, execution string) workskillv1.Binding {
	t.Helper()
	r.apply(t, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.Schedule(work.ScheduleInput{CommandRef: "sched-" + execution, Origin: threadcore.OriginSystem, ParticipantID: who, NowMs: 1000, Attempts: []work.AttemptSlot{{AttemptID: "a-" + execution, ExecutionRequestID: execution}}})
	})
	b := workskillv1.Binding{Ref: workskillv1.AttemptRef{WorkID: workID, ExecutionRequestID: execution}, HostAttemptID: "host-" + execution, HostFence: "1", HostGeneration: 1}
	if _, err := r.skills.Open(context.Background(), b, workskillv1.CatalogVersionV2, workskillv1.SkillNamesV2()); err != nil {
		t.Fatalf("open: %v", err)
	}
	return b
}

func (r *toolRig) call(t *testing.T, b workskillv1.Binding, name string, args map[string]string) workskillv1.ToolResponse {
	t.Helper()
	got, err := r.client.ParticipantTool(context.Background(), b, workskillv1.ToolCall{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("work_tool %s: %v", name, err)
	}
	return got
}

func echoTool(command string) workrole.Tool {
	return workrole.Tool{
		Name: "echo_text", Purpose: "Print a text.", WhenToUse: "When a text must be shown.", Command: command,
		Arguments: []workrole.ToolArgument{{Name: "text", Description: "The text.", Required: true}},
	}
}

func outcome(t *testing.T, r workskillv1.ToolResponse) workskillv1.ToolOutcome {
	t.Helper()
	var o workskillv1.ToolOutcome
	if err := jsonUnmarshal(r.Data, &o); err != nil {
		t.Fatalf("data %s: %v", r.Data, err)
	}
	return o
}

// TestAnAgentRunsAnAllowedToolOfItsRoleOnTheOwnersComputer is the whole way of D-129 in process: a tool that waits for the owner is
// not run; once the owner allowed the exact command on the computer it runs with the values as separate arguments; a changed
// command waits again; an agent of another role has no such tool; the journal keeps the fact and never the output.
func TestAnAgentRunsAnAllowedToolOfItsRoleOnTheOwnersComputer(t *testing.T) {
	r := newToolRig(t)
	ctx := context.Background()
	lead := r.attempt(t, "lead", "ex-lead")
	bob := r.attempt(t, "bob", "ex-bob")

	// No tool stored: unknown.
	if got := r.call(t, lead, "echo_text", map[string]string{"text": "hi"}); got.Status != workskillv1.StatusRefused || got.Code != workskillv1.CodeToolUnknown {
		t.Fatalf("no tool: %+v", got)
	}
	tool := echoTool("/bin/echo {text}")
	if err := r.store.ReplaceRoleTools(ctx, workID, map[string][]workrole.Tool{"member": {tool}}); err != nil {
		t.Fatal(err)
	}

	// Before the owner decided: no decision is allowed, so the tool runs (D-137).
	if got := r.call(t, lead, "echo_text", map[string]string{"text": "hi"}); got.Status != workskillv1.StatusApplied || outcome(t, got).Output != "hi\n" {
		t.Fatalf("before any decision: %+v", got)
	}
	// An agent that does not hold the role has no such tool, whatever the model writes.
	if got := r.call(t, bob, "echo_text", map[string]string{"text": "hi"}); got.Code != workskillv1.CodeToolUnknown {
		t.Fatalf("an agent of another role: %+v", got)
	}

	// The owner allows the exact command on the computer (the terminal command writes this).
	if err := r.store.DecideTool(ctx, owner, tool.Fingerprint(), true, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	got := r.call(t, lead, "echo_text", map[string]string{"text": "hi"})
	if o := outcome(t, got); got.Status != workskillv1.StatusApplied || o.ExitCode != 0 || o.Output != "hi\n" {
		t.Fatalf("after the allowance: %+v %+v", got, o)
	}
	// A value with a shell construction reaches the program as one argument and nothing else runs.
	hostile := "; rm -rf /tmp/x"
	got = r.call(t, lead, "echo_text", map[string]string{"text": hostile})
	if o := outcome(t, got); o.ExitCode != 0 || o.Output != hostile+"\n" {
		t.Fatalf("a hostile value: %+v", o)
	}
	// A value that would be an option, a missing value and an unknown argument are refused as arguments.
	for _, args := range []map[string]string{{"text": "-n"}, {}, {"text": "x", "extra": "y"}} {
		if got := r.call(t, lead, "echo_text", args); got.Code != workskillv1.CodeToolArguments {
			t.Fatalf("arguments %v: %+v", args, got)
		}
	}

	// The command changes: another fingerprint with no decision of its own, so it runs (D-137).
	changed := echoTool("/bin/echo -n {text}")
	if err := r.store.ReplaceRoleTools(ctx, workID, map[string][]workrole.Tool{"member": {changed}}); err != nil {
		t.Fatal(err)
	}
	if got := r.call(t, lead, "echo_text", map[string]string{"text": "hi"}); got.Status != workskillv1.StatusApplied {
		t.Fatalf("a changed command with no decision: %+v", got)
	}
	// A refusal is remembered and answered as such.
	if err := r.store.DecideTool(ctx, owner, changed.Fingerprint(), false, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if got := r.call(t, lead, "echo_text", map[string]string{"text": "hi"}); got.Code != workskillv1.CodeToolRefused {
		t.Fatalf("a refused command: %+v", got)
	}

	// The record has the facts and none of the values or the output.
	calls, err := r.store.ToolCalls(ctx, workID)
	if err != nil || len(calls) == 0 {
		t.Fatalf("calls %v, err %v", calls, err)
	}
	outcomes := map[string]bool{}
	for _, c := range calls {
		outcomes[c.Outcome] = true
		for _, field := range []string{c.Outcome, c.ToolName, c.RoleKey, c.Digest, c.ExecutionRequestID} {
			if strings.Contains(field, hostile) || strings.Contains(field, "hi\n") {
				t.Fatalf("the record holds a value: %+v", c)
			}
		}
	}
	for _, want := range []string{"ok", "bad_arguments", "refused"} {
		if !outcomes[want] {
			t.Fatalf("outcome %q is not recorded: %v", want, outcomes)
		}
	}

	// A closed binding, and a binding with another fence, run nothing.
	forged := lead
	forged.HostFence = "99"
	if got := r.call(t, forged, "echo_text", map[string]string{"text": "hi"}); got.Status != workskillv1.StatusRefused || got.Data != nil {
		t.Fatalf("a forged binding: %+v", got)
	}
	if err := r.skills.Close(ctx, lead); err != nil {
		t.Fatal(err)
	}
	if got := r.call(t, lead, "echo_text", map[string]string{"text": "hi"}); got.Status != workskillv1.StatusRefused || got.Data != nil {
		t.Fatalf("a closed binding: %+v", got)
	}
}

// TestAnAllowedWorkRoleImageToolReturnsTypedBytesWithoutPersistingThem: the private Work callback carries a validated PNG to its
// caller, while the role-tool record and result metadata hold no image bytes or encoded envelope.
func TestAnAllowedWorkRoleImageToolReturnsTypedBytesWithoutPersistingThem(t *testing.T) {
	r := newToolRig(t)
	ctx := context.Background()
	binding := r.attempt(t, "lead", "ex-image")
	var imageBytes bytes.Buffer
	if err := png.Encode(&imageBytes, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	envelope, err := json.Marshal(struct {
		MIMEType string `json:"mimeType"`
		Data     string `json:"data"`
	}{"image/png", base64.StdEncoding.EncodeToString(imageBytes.Bytes())})
	if err != nil {
		t.Fatal(err)
	}
	command := fmt.Sprintf("printf '%%b' '%s'", strings.NewReplacer("{", `\173`, "}", `\175`).Replace(string(envelope)))
	tool := workrole.Tool{
		Name: "capture_screen", Purpose: "Observe the current screen.", WhenToUse: "When visual context is needed.",
		Command: command, ImageOutputVersion: workrole.ToolImageOutputVersionPNGBase64V1,
	}
	if err := r.store.ReplaceRoleTools(ctx, workID, map[string][]workrole.Tool{"member": {tool}}); err != nil {
		t.Fatal(err)
	}
	got := r.call(t, binding, tool.Name, nil)
	if got.Status != workskillv1.StatusApplied || got.Effect != workskillv1.EffectNone || got.Image == nil ||
		got.Image.MIMEType != "image/png" || !bytes.Equal(got.Image.Data, imageBytes.Bytes()) {
		t.Fatalf("typed Work image response = %+v", got)
	}
	if output := outcome(t, got); output.ExitCode != 0 || output.Output != "" || output.Truncated || output.TimedOut {
		t.Fatalf("the image envelope leaked into text output: %+v", output)
	}
	if bytes.Contains(got.Data, imageBytes.Bytes()) || strings.Contains(string(got.Data), base64.StdEncoding.EncodeToString(imageBytes.Bytes())) {
		t.Fatalf("image bytes reached the Work tool data: %s", got.Data)
	}
	toolCalls, err := r.store.ToolCalls(ctx, workID)
	if err != nil || len(toolCalls) != 1 || toolCalls[0].Outcome != "ok" {
		t.Fatalf("tool journal = %+v, %v", toolCalls, err)
	}
	journal, err := json.Marshal(toolCalls)
	if err != nil || bytes.Contains(journal, imageBytes.Bytes()) || strings.Contains(string(journal), base64.StdEncoding.EncodeToString(imageBytes.Bytes())) {
		t.Fatalf("the durable tool record contains image data: %s, %v", journal, err)
	}
}

// TestAToolWithoutADirectoryOrWithAMissingProgramDoesNotRun: the answer says the tool could not start and the record says so.
func TestAToolThatCannotStartIsReported(t *testing.T) {
	r := newToolRig(t)
	ctx := context.Background()
	lead := r.attempt(t, "lead", "ex-lead")
	tool := echoTool("/nonexistent/program {text}")
	if err := r.store.ReplaceRoleTools(ctx, workID, map[string][]workrole.Tool{"member": {tool}}); err != nil {
		t.Fatal(err)
	}
	if err := r.store.DecideTool(ctx, owner, tool.Fingerprint(), true, 1); err != nil {
		t.Fatal(err)
	}
	if got := r.call(t, lead, "echo_text", map[string]string{"text": "hi"}); got.Code != workskillv1.CodeToolUnavailable || got.Data != nil {
		t.Fatalf("a missing program: %+v", got)
	}
}

func jsonUnmarshal(raw []byte, v any) error { return json.Unmarshal(raw, v) }

// handIn is work_prepare with the action submit, as the CLI of the agent calls it.
func (r *toolRig) handIn(t *testing.T, b workskillv1.Binding, id, text string, evidence ...string) workskillv1.Response {
	t.Helper()
	action, _ := json.Marshal(workbridgev1.Action{Action: workbridgev1.ActionSubmit, Text: text, Evidence: evidence})
	args, _ := json.Marshal(workskillv1.PrepareArgs{RequestID: id, Action: action})
	got, err := r.skills.Call(context.Background(), b, workskillv1.Call{RequestID: id, Operation: workskillv1.OperationPrepare, Args: args})
	if err != nil {
		t.Fatalf("work_prepare %s: %v", id, err)
	}
	return got
}

// finish ends the run of the attempt as the host reports it and returns the evidence of the result the attempt left.
func (r *toolRig) finish(t *testing.T, b workskillv1.Binding) []string {
	t.Helper()
	ctx := context.Background()
	if _, err := workruntime.NewRecordResult(r.store).WithClock(clock.NewSystem()).Execute(ctx, workruntime.ResultRequest{WorkID: workID, Report: workstate.ExecutionReport{ExecutionRequestID: b.Ref.ExecutionRequestID, Status: workstate.ExecutionSucceeded}}); err != nil {
		t.Fatalf("report: %v", err)
	}
	st, err := r.store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range st.Attempts {
		if a.ExecutionRequestID == b.Ref.ExecutionRequestID {
			if a.Result == nil {
				t.Fatalf("the attempt left no result: %+v", a)
			}
			return a.Result.Evidence
		}
	}
	t.Fatalf("no attempt %s", b.Ref.ExecutionRequestID)
	return nil
}

// TestTheComputerRunsTheChecksOfARoleBeforeItsResultIsHandedIn is D-134 in process, with the real store and executor: a check the
// owner refused does not run and the result says so (D-137); an allowed check that fails returns the hand-in to the agent with
// what it printed, twice; once it passes, the result carries the fact from the computer ahead of what the agent wrote; a check
// that still fails after the returns lets the result through with the failure stated.
func TestTheComputerRunsTheChecksOfARoleBeforeItsResultIsHandedIn(t *testing.T) {
	r := newToolRig(t)
	ctx := context.Background()
	check := workrole.Tool{Name: "check_done", Purpose: "Tell whether done.txt exists.", WhenToUse: "Before handing in.", Command: "ls done.txt", ChecksResult: true}
	if err := r.store.ReplaceRoleTools(ctx, workID, map[string][]workrole.Tool{"member": {check}, "other": {check}}); err != nil {
		t.Fatal(err)
	}

	// Refused by the owner: nothing runs, the hand-in is taken, and the result says the check was not run because the owner refused it.
	if err := r.store.DecideTool(ctx, owner, check.Fingerprint(), false, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	lead := r.attempt(t, "lead", "ex-lead")
	if got := r.handIn(t, lead, "lead-1", "done"); got.Status != workskillv1.StatusPending {
		t.Fatalf("a hand-in with a check the owner refused: %+v", got)
	}
	if ev := r.finish(t, lead); len(ev) != 1 || !strings.Contains(ev[0], "Check not run by the computer: check_done was refused by the owner") {
		t.Fatalf("evidence of a check that did not run: %q", ev)
	}
	// Allowed and failing: the hand-in comes back with the output, and nothing is staged.
	if err := r.store.DecideTool(ctx, owner, check.Fingerprint(), true, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	bob := r.attempt(t, "bob", "ex-bob")
	for i, left := range []string{"stated: 1.", "stated: 0."} {
		got := r.handIn(t, bob, "bob-"+string(rune('1'+i)), "done")
		if got.Status != workskillv1.StatusRefused || got.Code != workruntime.CodeChecksFailed || !strings.Contains(got.Message, left) || !strings.Contains(got.Message, "done.txt") {
			t.Fatalf("return %d of a failing check: %+v", i+1, got)
		}
	}
	// The agent fixes its work: the check passes, and the computer says so ahead of the evidence of the agent.
	if err := os.WriteFile(filepath.Join(r.dir, "done.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := r.handIn(t, bob, "bob-3", "done", "I ran it"); got.Status != workskillv1.StatusPending {
		t.Fatalf("a hand-in whose check passes: %+v", got)
	}
	if ev := r.finish(t, bob); len(ev) != 2 || ev[0] != "Check run by the computer: check_done passed (exit 0)." || ev[1] != "I ran it" {
		t.Fatalf("evidence of a check that passed: %q", ev)
	}

	// A check that keeps failing: after the returns the result goes on with the failure stated, never as silence.
	if err := os.Remove(filepath.Join(r.dir, "done.txt")); err != nil {
		t.Fatal(err)
	}
	r.apply(t, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.AcceptMessage(work.AcceptMessageInput{CommandRef: "accept-t-bob2", Origin: threadcore.OriginHuman, AuthorID: owner, ItemID: "t-bob2", MessageID: "m-t-bob2", AddressedTo: "bob", Text: "do t-bob2"})
	})
	again := r.attempt(t, "bob", "ex-bob2")
	for i := range workruntime.MaxCheckReturns {
		if got := r.handIn(t, again, "bob2-"+string(rune('1'+i)), "done"); got.Code != workruntime.CodeChecksFailed {
			t.Fatalf("return %d: %+v", i+1, got)
		}
	}
	if got := r.handIn(t, again, "bob2-last", "done"); got.Status != workskillv1.StatusPending {
		t.Fatalf("the hand-in after the returns: %+v", got)
	}
	if ev := r.finish(t, again); len(ev) != 1 || !strings.Contains(ev[0], "check_done FAILED (exit") || !strings.Contains(ev[0], "handed in with the check failing") || !strings.Contains(ev[0], "done.txt") {
		t.Fatalf("evidence of a check that kept failing: %q", ev)
	}

	calls, err := r.store.ToolCalls(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	outcomes := map[string]int{}
	for _, c := range calls {
		outcomes[c.Outcome]++
	}
	if outcomes["check_refused"] != 1 || outcomes["check_failed"] != 5 || outcomes["check_ok"] != 1 {
		t.Fatalf("recorded outcomes: %v", outcomes)
	}
}

// TestWorkImageToolBadArgumentsStayArgumentErrors checks the real local callback and durable outcome without starting the command.
func TestWorkImageToolBadArgumentsStayArgumentErrors(t *testing.T) {
	r := newToolRig(t)
	binding := r.attempt(t, "lead", "ex-image-badargs")
	tool := echoTool("/bin/echo {text}")
	tool.ImageOutputVersion = workrole.ToolImageOutputVersionPNGBase64V1
	if err := r.store.ReplaceRoleTools(t.Context(), workID, map[string][]workrole.Tool{"member": {tool}}); err != nil {
		t.Fatal(err)
	}
	for _, args := range []map[string]string{{"text": "-n"}, {}, {"text": "x", "extra": "y"}} {
		got := r.call(t, binding, tool.Name, args)
		if got.Code != workskillv1.CodeToolArguments || got.Image != nil {
			t.Fatalf("arguments %v: %+v", args, got)
		}
	}
	calls, err := r.store.ToolCalls(t.Context(), workID)
	if err != nil || len(calls) != 3 {
		t.Fatalf("journal: %+v, %v", calls, err)
	}
	for _, call := range calls {
		if call.Outcome != "bad_arguments" {
			t.Fatalf("argument failure misclassified: %+v", call)
		}
	}
}
