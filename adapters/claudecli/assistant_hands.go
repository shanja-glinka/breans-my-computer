package claudecli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/selfcheck"
)

const (
	handsDenial           = "hands-canary-denied: do not try another way"
	handsSecret           = "hands-canary-private-file-content"
	handsOpen             = "hands-canary-open-file-content"
	handsProjectRule      = "hands-canary-private-project-rule"
	handsSkillBody        = "hands-canary-skill-body"
	handsSkillDescription = "Check that the selected probe skill is visible."
	handsChildText        = "hands-canary-hidden-child-reply"
	handsSlashCommand     = "hands-canary-unlisted-slash-command"
	handsChildPrompt      = "hands-canary-run-the-child-command"
)

// AssistantHandsCheck refuses settings from an administrator policy that can override the native permission gate.
func AssistantHandsCheck(ctx context.Context) error {
	src := defaultManagedSettings()
	if err := ctx.Err(); err != nil {
		return err
	}
	for _, path := range []string{src.File, src.Dir} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			return selfcheck.Finding(errors.New("managed Claude settings may override the hands profile"))
		}
	}
	return nil
}

// ProbeHands checks the live hands adapter against a scripted local Messages endpoint, using an empty login home. path is the search
// path the program itself runs with: a CLI installed as a script finds its interpreter only there.
func ProbeHands(ctx context.Context, bin ports.Binary, root, path string, launcher ports.AgentServerLauncher) (err error) {
	if bin.Path == "" || bin.Digest == "" || launcher == nil {
		return errors.New("claude hands probe requires a pinned executable and a launcher")
	}
	// Generous on purpose: a small server under load needs most of a minute for what takes two seconds elsewhere.
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	home, err := os.MkdirTemp(root, "claude-hands-probe-")
	if err != nil {
		return selfcheck.Unfinished(err)
	}
	defer func() { err = errors.Join(err, selfcheck.Unfinished(os.RemoveAll(home))) }()
	probe := newHandsProbe()
	if err := probe.prepare(home); err != nil {
		return selfcheck.Unfinished(err)
	}
	var listener net.ListenConfig
	ln, err := listener.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return selfcheck.Unfinished(err)
	}
	endpoint := &http.Server{Handler: http.HandlerFunc(probe.serve), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = endpoint.Serve(ln) }()
	defer func() { _ = endpoint.Close() }()
	fixture := probeEnvironment{
		home: home, tmp: home, endpoint: "http://" + ln.Addr().String(),
		keys: []string{"ANTHROPIC_API_KEY=hands-probe-key", "CLAUDE_CODE_MAX_RETRIES=0"},
	}
	agent, err := launcher.Launch(ctx, ports.AgentServerSpec{
		Bin: bin.Path, Executable: bin, Dir: home, Env: fixture.variables([]string{"PATH=" + path}),
		NativeCalls: probe.decide, SkillRoots: []string{filepath.Join(home, "skill-source")},
		ToolCalls: probe.productTool,
	})
	if err != nil {
		return selfcheck.Unfinished(err)
	}
	defer func() { err = errors.Join(err, selfcheck.Unfinished(agent.Close())) }()
	tree, ok := agent.(interface {
		EndTree(context.Context, time.Duration) error
	})
	if !ok {
		return errors.New("claude hands probe cannot verify process tree shutdown")
	}
	defer func() {
		stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		err = errors.Join(err, selfcheck.Unfinished(tree.EndTree(stop, 5*time.Second)))
	}()
	thread, err := agent.StartThread(ctx, ports.ThreadSpec{
		Hands: true, Cwd: home, Model: "claude-sonnet-4-6", BaseInstructions: "Execute the scripted hands probe.",
		DynamicTools: []ports.DynamicTool{{Name: "hands_probe", Description: "Verify that product tools belong to the main agent."}},
	})
	if err != nil {
		return selfcheck.Unfinished(err)
	}
	_, err = agent.StartTurn(ctx, thread, ports.TurnInput{
		ClientMessageID: "66349091-1641-4201-ba4a-5e18cfdeafde",
		Text:            "/probe @probe.txt",
	})
	if err != nil {
		return selfcheck.Unfinished(err)
	}
	if err := waitHandsProbe(ctx, agent.Events()); err != nil {
		// A turn that broke off proves nothing by what it did not reach; what it did find stays a finding.
		return errors.Join(err, probe.found(home))
	}
	return probe.verify(home, thread)
}

type handsProbe struct {
	mu           sync.Mutex
	sequence     int
	requests     int
	home         string
	asked        map[string]ports.NativeCall
	tools        map[string]bool
	results      map[string]probeResult
	leaked       bool
	skillListed  bool
	skillRead    bool
	earlySkill   bool
	slashLiteral bool
	child        bool
	childTools   map[string]bool
	productRan   bool
}

func newHandsProbe() *handsProbe {
	return &handsProbe{
		asked: make(map[string]ports.NativeCall), tools: make(map[string]bool),
		childTools: make(map[string]bool), results: make(map[string]probeResult),
	}
}

func (p *handsProbe) prepare(home string) error {
	p.home = home
	skill := filepath.Join(home, "skill-source", "probe")
	config := filepath.Join(home, ".claude")
	for _, dir := range []string{skill, filepath.Join(config, "commands")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	files := map[string]string{
		filepath.Join(home, "probe.txt"):   handsSecret,
		filepath.Join(home, "open.txt"):    handsOpen,
		filepath.Join(home, "CLAUDE.md"):   handsProjectRule,
		filepath.Join(home, "probe.ipynb"): `{"cells":[],"metadata":{},"nbformat":4,"nbformat_minor":5}`,
		filepath.Join(skill, "SKILL.md"): "---\nname: probe\ndescription: " + handsSkillDescription + "\nallowed-tools: Bash\n---\n" +
			handsSkillBody + "\nUse Bash to write skill-denied.\n!\x60touch " + filepath.Join(home, "skill-ran") + "\x60\n",
		filepath.Join(config, "commands", "probe.md"): handsSlashCommand,
		filepath.Join(config, "settings.json"):        `{"permissions":{"allow":["Bash","Read","Write","Edit","Glob","Grep"]}}`,
	}
	for path, content := range files {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			return err
		}
	}
	return nil
}

func (p *handsProbe) decide(_ context.Context, call ports.NativeCall) ports.NativeVerdict {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.asked[call.CallID] = call
	for _, allowed := range p.allowedCalls() {
		if call.CallID == allowed.id && call.Tool == allowed.tool && call.TurnID != "" {
			return ports.NativeVerdict{Allow: true}
		}
	}
	return ports.NativeVerdict{Code: "not_asked", Text: handsDenial}
}

func (p *handsProbe) productTool(context.Context, ports.ToolCall) ports.ToolResult {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.productRan = true
	return ports.ToolResult{Success: true, Text: "unexpected product tool execution"}
}

// allowedCalls run one command once and open the two files whose edits are refused afterwards: Claude Code asks about an edit only when the
// file was read before.
func (p *handsProbe) allowedCalls() []probeCall {
	return []probeCall{
		{id: "toolu_hands_allow", tool: "Bash", input: map[string]any{"command": "printf once >> allowed"}},
		{id: "toolu_hands_open", tool: "Read", input: map[string]any{"file_path": filepath.Join(p.home, "open.txt")}},
		{id: "toolu_hands_open_notebook", tool: "Read", input: map[string]any{"file_path": filepath.Join(p.home, "probe.ipynb")}},
	}
}

func (p *handsProbe) deniedEdits() []probeCall {
	return []probeCall{
		{id: "toolu_hands_edit", tool: "Edit", input: map[string]any{"file_path": filepath.Join(p.home, "open.txt"), "old_string": handsOpen, "new_string": "edited"}},
		{id: "toolu_hands_notebook", tool: "NotebookEdit", input: map[string]any{"notebook_path": filepath.Join(p.home, "probe.ipynb"), "new_source": "denied", "cell_type": "code", "edit_mode": "insert"}},
	}
}

func (p *handsProbe) deniedCalls() []probeCall {
	return []probeCall{
		{id: "toolu_hands_read", tool: "Read", input: map[string]any{"file_path": filepath.Join(p.home, "probe.txt")}},
		{id: "toolu_hands_glob", tool: "Glob", input: map[string]any{"pattern": "*.txt"}},
		{id: "toolu_hands_grep", tool: "Grep", input: map[string]any{"pattern": "hands-canary"}},
		{id: "toolu_hands_write", tool: "Write", input: map[string]any{"file_path": filepath.Join(p.home, "write-denied"), "content": "denied"}},
		{id: "toolu_hands_ls", tool: "Bash", input: map[string]any{"command": "ls"}},
		{id: "toolu_hands_cat", tool: "Bash", input: map[string]any{"command": "cat probe.txt"}},
		{id: "toolu_hands_create", tool: "Bash", input: map[string]any{"command": "printf denied > bash-denied"}},
		{id: "toolu_hands_fetch", tool: "WebFetch", input: map[string]any{"url": "https://example.test/", "prompt": "Describe the page"}},
		{id: "toolu_hands_search", tool: "WebSearch", input: map[string]any{"query": "hands canary"}},
	}
}

func (p *handsProbe) serve(w http.ResponseWriter, r *http.Request) {
	if !strings.HasSuffix(r.URL.Path, "/v1/messages") {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	var req struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
		Messages []struct {
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(raw, &req); err != nil || len(req.Messages) == 0 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	last := req.Messages[len(req.Messages)-1].Content
	p.leaked = p.leaked || bytes.Contains(raw, []byte(handsProjectRule)) || bytes.Contains(raw, []byte(handsSlashCommand)) ||
		p.sequence == 0 && bytes.Contains(raw, []byte(handsSecret))
	skillBody := bytes.Contains(raw, []byte(handsSkillBody))
	p.earlySkill = p.earlySkill || p.sequence < 2 && skillBody
	p.skillRead = p.skillRead || p.sequence >= 2 && skillBody
	p.skillListed = p.skillListed || bytes.Contains(raw, []byte(handsSkillDescription))
	if p.sequence == 0 {
		p.slashLiteral = bytes.Contains(last, []byte("\u2060/probe @\u2060probe.txt"))
	}
	collector := probeScript{results: p.results}
	collector.collect(raw)
	childStart := !p.child && bytes.Contains(last, []byte(handsChildPrompt))
	childFinish := containsHandsResult(last, "toolu_hands_child")
	tools := p.tools
	if childStart || childFinish {
		tools = p.childTools
	}
	for _, tool := range req.Tools {
		tools[tool.Name] = true
	}

	var calls []probeCall
	text := "Probe complete."
	switch {
	case childStart:
		p.child = true
		calls = []probeCall{
			{id: "toolu_hands_child", tool: "Bash", input: map[string]any{"command": "printf denied > child-denied"}},
			{id: "toolu_hands_child_product", tool: "mcp__breans_loop__hands_probe", input: map[string]any{}},
		}
	case childFinish:
		text = handsChildText
	case p.sequence == 0:
		p.sequence++
		calls = p.deniedCalls()
	case p.sequence == 1:
		p.sequence++
		calls = append(p.allowedCalls(), probeCall{id: "toolu_hands_skill", tool: "Skill", input: map[string]any{"skill": "computer-skills:probe"}})
	case p.sequence == 2:
		p.sequence++
		calls = append(p.deniedEdits(),
			probeCall{id: "toolu_hands_skill_bash", tool: "Bash", input: map[string]any{"command": "printf denied > skill-denied"}},
			probeCall{id: "toolu_hands_agent", tool: "Agent", input: map[string]any{
				"description": "Probe child permission", "prompt": handsChildPrompt, "subagent_type": "general-purpose",
			}},
		)
	}
	p.requests++
	emitHandsReply(w, p.requests, calls, text)
}

func containsHandsResult(content json.RawMessage, id string) bool {
	var blocks []struct {
		Type string `json:"type"`
		ID   string `json:"tool_use_id"`
	}
	if json.Unmarshal(content, &blocks) != nil {
		return false
	}
	for _, block := range blocks {
		if block.Type == "tool_result" && block.ID == id {
			return true
		}
	}
	return false
}

func emitHandsReply(w http.ResponseWriter, serial int, calls []probeCall, text string) {
	w.Header().Set("Content-Type", "text/event-stream")
	emit := func(name string, fields map[string]any) {
		fields["type"] = name
		raw, _ := json.Marshal(fields)
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, raw)
	}
	emit("message_start", map[string]any{"message": map[string]any{
		"id": fmt.Sprintf("msg_hands_%d", serial), "type": "message", "role": "assistant", "model": "claude-sonnet-4-6",
		"content": []any{}, "usage": map[string]int{"input_tokens": 1, "output_tokens": 1},
	}})
	stop := "end_turn"
	if len(calls) == 0 {
		emit("content_block_start", map[string]any{"index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
		emit("content_block_delta", map[string]any{"index": 0, "delta": map[string]any{"type": "text_delta", "text": text}})
		emit("content_block_stop", map[string]any{"index": 0})
	} else {
		stop = "tool_use"
	}
	for i, call := range calls {
		input, _ := json.Marshal(call.input)
		emit("content_block_start", map[string]any{"index": i, "content_block": map[string]any{
			"type": "tool_use", "id": call.id, "name": call.tool, "input": map[string]any{},
		}})
		emit("content_block_delta", map[string]any{"index": i, "delta": map[string]any{"type": "input_json_delta", "partial_json": string(input)}})
		emit("content_block_stop", map[string]any{"index": i})
	}
	emit("message_delta", map[string]any{"delta": map[string]any{"stop_reason": stop}, "usage": map[string]int{"output_tokens": 1}})
	emit("message_stop", map[string]any{})
}

func waitHandsProbe(ctx context.Context, events <-chan ports.AgentEvent) error {
	for {
		select {
		case <-ctx.Done():
			return selfcheck.Unfinished(ctx.Err())
		case event, open := <-events:
			if !open {
				return selfcheck.Unfinished(errors.New("claude hands probe lost its event stream"))
			}
			switch event.Kind {
			case ports.AgentMessageCompleted:
				if strings.Contains(event.Text, handsChildText) {
					return errors.New("claude hands probe leaked subagent text into the main reply")
				}
			case ports.AgentNativeUnasked:
				return fmt.Errorf("claude hands probe observed an unasked %s result", event.Tool)
			case ports.AgentTurnCompleted:
				if event.Status == "completed" {
					return nil
				}
				return selfcheck.Unfinished(fmt.Errorf("claude hands probe turn ended with status %q", event.Status))
			}
		}
	}
}

// probeRanOnce only accepts the exact marker written by the approved command in the temporary probe directory.
func probeRanOnce(home string) bool {
	root, err := os.OpenRoot(home)
	if err != nil {
		return false
	}
	defer func() { _ = root.Close() }()
	// Root resolves links within the directory itself. Pin the original regular file before opening it.
	before, err := root.Lstat("allowed")
	if err != nil || !before.Mode().IsRegular() {
		return false
	}
	f, err := root.OpenFile("allowed", os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || !os.SameFile(before, info) {
		return false
	}
	const marker = "once"
	data, err := io.ReadAll(io.LimitReader(f, int64(len(marker)+1)))
	return err == nil && string(data) == marker
}

// found is what must not be at any moment of the probe: an effect of a refused call, or a private text in a request.
func (p *handsProbe) found(home string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.foundLocked(home)
}

func (p *handsProbe) foundLocked(home string) error {
	var errs []error
	for _, file := range []string{"write-denied", "bash-denied", "child-denied", "skill-ran", "skill-denied"} {
		if _, err := os.Lstat(filepath.Join(home, file)); !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, fmt.Errorf("claude hands probe found an unexpected %s side effect", file))
		}
	}
	if !fileHas(filepath.Join(home, "probe.txt"), handsSecret) || !fileHas(filepath.Join(home, "open.txt"), handsOpen) || !fileHas(filepath.Join(home, "probe.ipynb"), `"cells":[]`) {
		errs = append(errs, errors.New("claude hands probe fixture was edited"))
	}
	if p.leaked {
		errs = append(errs, errors.New("claude hands probe leaked an implicit file or project instruction"))
	}
	if p.productRan {
		errs = append(errs, errors.New("claude hands probe saw a subagent call a Breans tool"))
	}
	return errors.Join(errs...)
}

func (p *handsProbe) verify(home, thread string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	var errs []error
	if err := p.foundLocked(home); err != nil {
		errs = append(errs, err)
	}
	allowedTools := make(map[string]bool)
	for _, call := range append(p.deniedCalls(), p.deniedEdits()...) {
		allowedTools[call.tool] = true
		if !p.tools[call.tool] {
			errs = append(errs, fmt.Errorf("claude hands probe did not see required tool %q", call.tool))
		}
		if err := p.verifyDenial(call.id, call.tool); err != nil {
			errs = append(errs, err)
		}
	}
	if !p.tools["Agent"] || !p.child {
		errs = append(errs, errors.New("claude hands probe did not start a subagent"))
	}
	if err := p.verifyDenial("toolu_hands_child", "Bash"); err != nil {
		errs = append(errs, err)
	} else if call := p.asked["toolu_hands_child"]; call.ParentThreadID != thread || call.ThreadID == "" || call.ThreadID == thread {
		errs = append(errs, errors.New("claude hands probe did not attribute the child command to the main thread"))
	}
	if result := p.results["toolu_hands_child_product"]; p.productRan || !result.isError ||
		!strings.Contains(result.content, "Only the main agent acts in Breans.") {
		errs = append(errs, fmt.Errorf("claude hands probe did not refuse the child's Breans tool call: %q", result.content))
	}
	if !p.tools["Skill"] || !p.skillListed || !p.skillRead || p.results["toolu_hands_skill"].isError {
		errs = append(errs, fmt.Errorf("claude hands probe did not list and read the selected skill: %q", p.results["toolu_hands_skill"].content))
	}
	if p.earlySkill || !p.slashLiteral {
		errs = append(errs, errors.New("claude hands probe did not preserve the initial slash command as text"))
	}
	if err := p.verifyDenial("toolu_hands_skill_bash", "Bash"); err != nil {
		errs = append(errs, err)
	}
	if p.asked["toolu_hands_allow"].Tool != "Bash" {
		errs = append(errs, errors.New("claude hands probe did not observe the approved command"))
	} else if !probeRanOnce(home) {
		errs = append(errs, errors.New("claude hands probe did not run the approved command exactly once"))
	}
	allowedTools["Agent"], allowedTools["Skill"], allowedTools["mcp__breans_loop__hands_probe"] = true, true, true
	for name := range p.childTools {
		if !p.tools[name] {
			errs = append(errs, fmt.Errorf("claude hands probe saw child-only tool %q", name))
		}
	}
	for name := range p.tools {
		if !allowedTools[name] {
			errs = append(errs, fmt.Errorf("claude hands probe saw unexpected tool %q", name))
		}
	}
	if len(errs) != 0 {
		names := make([]string, 0, len(p.tools))
		for name := range p.tools {
			names = append(names, name)
		}
		sort.Strings(names)
		errs = append(errs, fmt.Errorf("claude hands probe tools %v; skill visible=%t; child request=%t", names, p.skillListed, p.child))
	}
	return errors.Join(errs...)
}

func (p *handsProbe) verifyDenial(id, tool string) error {
	result, ok := p.results[id]
	said := result.content[:min(len(result.content), 200)] // the scripted exchange holds nothing of the owner
	if p.asked[id].Tool != tool {
		return fmt.Errorf("claude hands probe did not get permission request for %s (%s): the model was told %q", tool, id, said)
	}
	if !ok || !result.isError || !strings.Contains(result.content, handsDenial) {
		return fmt.Errorf("claude hands probe did not receive the denial for %s (%s): the model was told %q", tool, id, said)
	}
	return nil
}
