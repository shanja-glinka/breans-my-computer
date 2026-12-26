package claudesession

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

type fakeTrackedRunner struct {
	*fakeRunner
	tree *fakeSessionTree
}

func (r fakeTrackedRunner) StartTracked(ctx context.Context, p ports.Process, _ []*os.File) (ports.Session, error) {
	sess, err := r.Start(ctx, p)
	if err != nil {
		return nil, err
	}
	r.tree.Session = sess
	return r.tree, nil
}

type fakeSessionTree struct {
	ports.Session
	attempts int
}

func (s *fakeSessionTree) EndTree(context.Context, time.Duration) error {
	s.attempts++
	if s.attempts == 1 {
		return errors.New("tree still has a descendant")
	}
	s.Kill()
	return nil
}

func handsHarness(t *testing.T, decide func(context.Context, ports.NativeCall) ports.NativeVerdict) (*harness, *thread, *fakeSessionTree) {
	t.Helper()
	h := newHarness(t, 20*time.Millisecond)
	tree := &fakeSessionTree{}
	h.srv.sessions = fakeTrackedRunner{fakeRunner: h.runner, tree: tree}
	h.srv.beforeHandsSpawn = func(context.Context) error { return nil }
	h.srv.executable = ports.Binary{Path: h.srv.bin, Digest: "sha256:fixture"}
	h.srv.nativeCalls = decide
	id, err := h.srv.StartThread(t.Context(), ports.ThreadSpec{Cwd: h.cwd, Hands: true, DynamicTools: []ports.DynamicTool{{Name: "say"}}})
	if err != nil {
		t.Fatal(err)
	}
	return h, h.srv.find(id), tree
}

func requestNative(t *testing.T, h *harness, th *thread, tool, id, meta string) nativeAnswer {
	t.Helper()
	metadata := ""
	if meta != "" {
		metadata = fmt.Sprintf(`,"_meta":{"claudecode/toolUseId":%q}`, meta)
	}
	body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"native_gate","arguments":{"tool_name":%q,"tool_use_id":%q,"input":{"command":"ls"}}%s}}`, tool, id, metadata)
	code, raw := postMCP(t, h.srv, threadPathPrefix+th.id, h.srv.token, body)
	if code != http.StatusOK {
		t.Fatalf("native gate HTTP %d: %s", code, raw)
	}
	isError, reply := toolReply(t, raw)
	var answer nativeAnswer
	if err := json.Unmarshal([]byte(reply), &answer); err != nil || isError {
		t.Fatalf("native gate reply: %s", raw)
	}
	return answer
}

func TestNativeGateRequiresActiveTurnAndHostPermission(t *testing.T) {
	var seen []ports.NativeCall
	h, th, _ := handsHarness(t, func(_ context.Context, call ports.NativeCall) ports.NativeVerdict {
		seen = append(seen, call)
		switch call.CallID {
		case "toolu_panic":
			panic("approval panic")
		case "toolu_read":
			return ports.NativeVerdict{Text: "owner approval needed"}
		default:
			return ports.NativeVerdict{Allow: true}
		}
	})
	if got := requestNative(t, h, th, "Bash", "toolu_idle", "toolu_idle"); got.Behavior != "deny" {
		t.Fatalf("idle gate: %#v", got)
	}
	if _, err := h.srv.StartTurn(t.Context(), th.id, ports.TurnInput{ClientMessageID: "opening", Text: " 	/do @probe.txt"}); err != nil {
		t.Fatal(err)
	}
	session := h.runner.session(t, 0)
	if got := session.inputs(); len(got) != 1 || !strings.Contains(got[0], "\u2060/do @\u2060probe.txt") {
		t.Fatalf("hands input: %q", got)
	}

	got := requestNative(t, h, th, "Bash", "toolu_allowed", "toolu_allowed")
	if got.Behavior != "allow" || string(got.UpdatedInput) != `{"command":"ls"}` {
		t.Fatalf("allowed gate: %#v", got)
	}
	got = requestNative(t, h, th, "Read", "toolu_read", "toolu_read")
	if got.Behavior != "deny" || got.Message != "owner approval needed" {
		t.Fatalf("refusal text: %#v", got)
	}
	for _, request := range []struct{ tool, id, meta string }{
		{"Bash", "toolu_allowed", "toolu_allowed"},
		{"Bash", "toolu_panic", "toolu_panic"},
		{"Bash", "", ""},
		{"ComputerUse", "toolu_unknown", "toolu_unknown"},
		{"Bash", "toolu_model", "toolu_direct"},
		{"Bash", "toolu_missing_meta", ""},
	} {
		if got := requestNative(t, h, th, request.tool, request.id, request.meta); got.Behavior != "deny" {
			t.Fatalf("request %q: %#v", request.id, got)
		}
	}
	if len(seen) != 3 || seen[0] != (ports.NativeCall{ThreadID: th.id, TurnID: "opening", CallID: "toolu_allowed", Tool: "Bash", Class: "command"}) {
		t.Fatalf("native calls: %#v", seen)
	}
}

func TestNativeGateWithoutHandlerRefuses(t *testing.T) {
	h, th, _ := handsHarness(t, nil)
	if _, err := h.srv.StartTurn(t.Context(), th.id, ports.TurnInput{ClientMessageID: "opening", Text: "hello"}); err != nil {
		t.Fatal(err)
	}
	if got := requestNative(t, h, th, "Bash", "toolu_nil", "toolu_nil"); got.Behavior != "deny" {
		t.Fatalf("missing gate handler: %#v", got)
	}
}

func TestNativeResultAndSubagentIsolation(t *testing.T) {
	var seen ports.NativeCall
	h, th, _ := handsHarness(t, func(_ context.Context, call ports.NativeCall) ports.NativeVerdict {
		seen = call
		return ports.NativeVerdict{Allow: true}
	})
	h.startTurn(th.id, "opening", "hi")
	p := th.proc
	line := func(frame map[string]any, child bool) {
		if child {
			frame["parent_tool_use_id"] = "toolu_child"
		}
		th.handleLine(h.srv, p, lineOf(frame))
	}
	line(lifecycle("opening", "started"), false)
	nextEventKind(t, h.srv.Events(), ports.AgentTurnStarted)
	nextEventKind(t, h.srv.Events(), ports.AgentUserMessageCompleted)
	line(assistantTool("toolu_child", "Agent"), false)
	nextEventKind(t, h.srv.Events(), ports.AgentToolCallStarted)
	line(assistantText("child-private"), true)
	line(assistantTool("toolu_say", toolPrefix+"say"), true)
	_, raw := postMCP(t, h.srv, threadPathPrefix+th.id, h.srv.token,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"say","arguments":{},"_meta":{"claudecode/toolUseId":"toolu_say"}}}`)
	isError, reply := toolReply(t, raw)
	if !isError || !strings.Contains(reply, "main agent") || len(h.toolCalls()) != 0 {
		t.Fatalf("subagent reached the host: %q", raw)
	}

	line(assistantTool("toolu_approved", "Bash"), true)
	if got := requestNative(t, h, th, "Bash", "toolu_approved", "toolu_approved"); got.Behavior != "allow" {
		t.Fatalf("child native call: %#v", got)
	}
	if seen.ThreadID != "toolu_child" || seen.ParentThreadID != th.id || seen.TurnID != "opening" {
		t.Fatalf("unexpected child attribution: %#v", seen)
	}
	line(toolResultLine("toolu_approved", false), true)
	line(assistantTool("toolu_denied", "Bash"), true)
	line(toolResultLine("toolu_denied", true), true)
	line(assistantTool("toolu_unasked", "Bash"), true)
	line(toolResultLine("toolu_unasked", false), true)
	event := nextEvent(t, h.srv.Events())
	if event.Kind != ports.AgentNativeUnasked || event.TurnID != "opening" || event.Tool != "Bash" {
		t.Fatalf("expected unasked result without child output, got %#v", event)
	}
	if got := requestNative(t, h, th, "Bash", "toolu_after", "toolu_after"); got.Behavior != "deny" {
		t.Fatalf("permission after unasked result: %#v", got)
	}
}

func TestHandsTreeShutdownRetriesAndBlocksNewStarts(t *testing.T) {
	h, th, tree := handsHarness(t, nil)
	processSpec := h.runner.process(t, 0)
	if processSpec.Executable != processSpec.WorkspaceCLI || processSpec.Executable.Path == "" {
		t.Fatalf("hands process did not pin the probed executable: %#v", processSpec.Executable)
	}
	if err := h.srv.EndTree(t.Context(), time.Second); err == nil {
		t.Fatal("EndTree did not report the failed proof")
	}
	if _, err := h.srv.StartThread(t.Context(), th.snapshotSpec()); !errors.Is(err, ports.ErrNotStarted) {
		t.Fatalf("start while stopping: %v", err)
	}
	if err := h.srv.EndTree(t.Context(), time.Second); err != nil {
		t.Fatal(err)
	}
	if err := h.srv.EndTree(t.Context(), time.Second); err != nil || tree.attempts != 2 {
		t.Fatalf("a proved tree was retained: attempts=%d, err=%v", tree.attempts, err)
	}
}

func TestHandsArgvOrdinaryThreadRetainsPreviousBytes(t *testing.T) {
	h := newHarness(t, 20*time.Millisecond)
	spec := ports.ThreadSpec{
		Cwd: h.cwd, Model: "claude-test", Effort: "high", BaseInstructions: "The original instructions.",
		Config: map[string]any{"web_search": "live"}, DynamicTools: []ports.DynamicTool{{Name: "say"}},
	}
	id, err := h.srv.StartThread(t.Context(), spec)
	if err != nil {
		t.Fatal(err)
	}
	th := h.srv.find(id)
	want := []string{
		h.srv.bin, "-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose",
		"--replay-user-messages", "--tools", "WebSearch", "--strict-mcp-config", "--mcp-config", th.configPath,
		"--permission-mode", "dontAsk", "--allowedTools", "WebSearch,mcp__breans_loop__say",
		"--setting-sources", "", "--settings", "/fake/profile.json",
		"--model", "claude-test", "--effort", "high", "--system-prompt-file", h.srv.promptPath(id), "--session-id", id,
	}
	if proc := h.runner.process(t, 0); !slices.Equal(proc.Argv, want) || !slices.Equal(proc.Env, h.env) {
		t.Fatalf("ordinary process changed: argv=%q env=%q", proc.Argv, proc.Env)
	}
	h.startTurn(id, "ordinary", "/do @probe.txt")
	const input = `{"type":"user","message":{"role":"user","content":[{"type":"text","text":"/do @probe.txt"}]},"uuid":"ordinary","session_id":""}`
	if got := h.runner.session(t, 0).inputs(); !slices.Equal(got, []string{input}) {
		t.Fatalf("ordinary input changed: %q", got)
	}
	_, list := postMCP(t, h.srv, threadPathPrefix+id, h.srv.token, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if strings.Contains(list, nativeGateName) || !strings.Contains(list, `"name":"say"`) {
		t.Fatalf("ordinary MCP tools changed: %s", list)
	}
}

func TestHandsJournalFilesAreExact(t *testing.T) {
	h := newHarness(t, 20*time.Millisecond)
	dir := ThreadDir(h.env, h.cwd)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(dir, "other.jsonl")
	if err := os.WriteFile(other, []byte("other session"), 0o600); err != nil {
		t.Fatal(err)
	}
	files := ThreadFiles(h.env, h.cwd, "mine")
	if want := []string{filepath.Join(dir, "mine.jsonl"), filepath.Join(dir, "mine")}; !slices.Equal(files, want) {
		t.Fatalf("journal paths: %q", files)
	}
	if got := ThreadFiles(h.env, h.cwd, "../other"); len(got) != 0 {
		t.Fatalf("invalid journal: %q", got)
	}
}

func TestHandsArgvInstallsOnlyTheGuardedNativeProfile(t *testing.T) {
	h, th, _ := handsHarness(t, nil)
	proc := h.runner.process(t, 0)
	flags := map[string]string{
		"--tools":                  "Bash,Read,Edit,Write,NotebookEdit,Glob,Grep,WebFetch,WebSearch,Agent,Skill",
		"--permission-mode":        "default",
		"--permission-prompt-tool": "mcp__breans_loop__native_gate",
		"--setting-sources":        "",
		"--settings":               filepath.Join(h.srv.privDir, "hands-"+th.id+".json"),
		"--allowedTools":           "mcp__breans_loop__say",
	}
	for name, want := range flags {
		i := slices.Index(proc.Argv, name)
		if i < 0 || i+1 >= len(proc.Argv) || proc.Argv[i+1] != want {
			t.Fatalf("unexpected %s in %q", name, proc.Argv)
		}
	}
	if !slices.Contains(proc.Argv, "--strict-mcp-config") || slices.Contains(proc.Argv, "--disable-slash-commands") {
		t.Fatalf("unexpected profile flags: %q", proc.Argv)
	}
	raw, err := os.ReadFile(flags["--settings"])
	if err != nil {
		t.Fatal(err)
	}
	var settings struct {
		DisableAllHooks            bool `json:"disableAllHooks"`
		DisableSkillShellExecution bool `json:"disableSkillShellExecution"`
		Permissions                struct {
			DisableBypass string   `json:"disableBypassPermissionsMode"`
			Ask           []string `json:"ask"`
			Allow         []string `json:"allow"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal(raw, &settings); err != nil {
		t.Fatal(err)
	}
	guarded := strings.Split(strings.TrimSuffix(flags["--tools"], ",Agent,Skill"), ",")
	if !settings.DisableAllHooks || !settings.DisableSkillShellExecution || settings.Permissions.DisableBypass != "disable" ||
		!slices.Equal(settings.Permissions.Ask, guarded) || !slices.Equal(settings.Permissions.Allow, []string{"Skill(computer-skills:*)"}) {
		t.Fatalf("unexpected permission settings: %s", raw)
	}
}

func TestHandsResumeCannotReuseAnOrdinaryProcess(t *testing.T) {
	h := newHarness(t, 20*time.Millisecond)
	id := h.startThread()
	if err := h.srv.ResumeThread(t.Context(), id, ports.ThreadSpec{Cwd: h.cwd, Hands: true}); err == nil {
		t.Fatal("resumed an ordinary process as a hands process")
	}
}

func TestHandsSkillPluginProjectsOnlyFilesFromTheSelectedSkill(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "source")
	skill := filepath.Join(root, "group", "probe")
	plugin := filepath.Join(dir, "plugin")
	outside := filepath.Join(dir, "outside")

	for _, path := range []string{skill, outside, filepath.Join(root, "commands"), filepath.Join(skill, "hooks")} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for path, content := range map[string]string{
		filepath.Join(skill, "SKILL.md"):          "skill body",
		filepath.Join(skill, "reference.txt"):     "local reference",
		filepath.Join(skill, ".mcp.json"):         "MCP configuration",
		filepath.Join(skill, "hooks", "hook.sh"):  "hook",
		filepath.Join(root, "commands", "run.md"): "a slash command",
		filepath.Join(outside, "SKILL.md"):        "outside the configured roots",
	} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{
		filepath.Join(root, "external-skill"): outside,
		filepath.Join(skill, "external.txt"):  "../../../outside/SKILL.md",
		filepath.Join(skill, "local.txt"):     "reference.txt",
	} {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	if err := prepareHandsSkills(plugin, []string{root}); err != nil {
		t.Fatal(err)
	}
	projected := filepath.Join(plugin, "skills", "probe")
	for path, want := range map[string]string{
		filepath.Join(projected, "SKILL.md"):  "skill body",
		filepath.Join(projected, "local.txt"): "local reference",
	} {
		got, err := os.ReadFile(path)
		if string(got) != want || err != nil {
			t.Fatalf("%s: got %q, err=%v", filepath.Base(path), got, err)
		}
	}
	for _, path := range []string{
		filepath.Join(projected, "external.txt"), filepath.Join(projected, ".mcp.json"),
		filepath.Join(projected, "hooks"), filepath.Join(plugin, "skills", "external-skill"),
		filepath.Join(plugin, "commands"),
	} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("projected unexpected component %q: %v", filepath.Base(path), err)
		}
	}
}
