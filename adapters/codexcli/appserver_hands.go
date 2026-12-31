package codexcli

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
	"strings"
	"sync"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/models"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/codexhistory"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/selfcheck"
)

// AppServerHandsSettings configures a dedicated assistant app-server with a private Codex home.
func AppServerHandsSettings(home string) []string {
	project, _ := json.Marshal(home)
	return []string{
		// One TOML value: the CLI splits the name of a setting at every dot, a quoted path included, and a home such as /Users/ann.lee
		// would name a setting that does not exist.
		"projects={" + string(project) + `={trust_level="untrusted"}}`,
		`project_doc_max_bytes=0`,
		`agents.enabled=false`,
		`features.multi_agent=false`,
		`features.multi_agent_v2=false`,
		`features.multi_agent_v2_dynamic_tools=false`,
		`features.shell_tool=true`,
		`features.write_stdin_approval=true`,
		// Codex 0.180.0 hands input to an open terminal without an approval, so no command gets a terminal.
		`features.unified_exec_tty=false`,
		`features.shell_snapshot=false`,
		`allow_login_shell=false`,
		`features.view_image=false`,
		`features.plugins=false`,
		`features.recommended_plugins=false`,
		`features.apps=false`,
		`features.browser_use=false`,
		`features.browser_use_external=false`,
		`features.browser_use_full_cdp_access=false`,
		`features.in_app_browser=false`,
		`features.computer_use=false`,
		`features.code_mode={enabled=false}`,
		`features.goals=false`,
		`features.image_generation=false`,
		`features.image_generation_animation=false`,
		`features.hooks=false`,
		`features.tool_suggest=false`,
		`features.sleep_tool=false`,
		`features.skill_mcp_dependency_install=false`,
		`features.remote_plugin=false`,
		`features.request_permissions_tool=false`,
		`features.workspace_dependencies=false`,
		`shell_environment_policy.inherit="all"`,
		"shell_environment_policy.set.HOME=" + string(project),
		`shell_environment_policy.exclude=["CODEX_HOME","CODEX_API_KEY","OPENAI_API_KEY"]`,
		`cli_auth_credentials_store="file"`,
		codexhistory.Setting,
	}
}

// CheckAppServerHands verifies the exact CLI against a local Responses endpoint before the host advertises hands. path is the search
// path the program itself runs with: a CLI installed as a script finds its interpreter only there.
func CheckAppServerHands(ctx context.Context, launcher ports.AgentServerLauncher, bin ports.Binary, path string) error {
	if launcher == nil || !filepath.IsAbs(bin.Path) {
		return errors.New("codex hands probe requires a launcher and an absolute executable")
	}
	for _, model := range []string{models.Role(models.ComputerDefault, "codex").ID, "gpt-6.3-astra"} {
		if err := checkAppServerHandsModel(ctx, launcher, bin, path, model, handsProofSteps()); err != nil {
			return fmt.Errorf("%s local tools: %w", model, err)
		}
		if err := checkAppServerHandsModel(ctx, launcher, bin, path, model, handsInputSteps()); err != nil {
			return fmt.Errorf("%s command input: %w", model, err)
		}
	}
	return nil
}

// handsRound is the limit of one round of the proof. A round starts a fresh copy of the CLI, a third of a gigabyte, and a small server
// under load needs most of a minute for what takes two seconds elsewhere.
const handsRound = 2 * time.Minute

// checkAppServerHandsModel exercises one model's tool inventory in a clean process.
func checkAppServerHandsModel(ctx context.Context, launcher ports.AgentServerLauncher, bin ports.Binary, path, model string, steps []handsProofStep) (err error) {
	ctx, cancel := context.WithTimeout(ctx, handsRound)
	defer cancel()
	home, err := os.MkdirTemp("", "codex-hands-")
	if err != nil {
		return selfcheck.Unfinished(err)
	}
	defer func() { err = errors.Join(err, selfcheck.Unfinished(os.RemoveAll(home))) }()
	private := filepath.Join(home, "codex")
	if err := os.Mkdir(private, 0o700); err != nil {
		return selfcheck.Unfinished(err)
	}
	probe := &appServerHandsProbe{home: home, steps: steps}
	skills, err := probe.prepare()
	if err != nil {
		return selfcheck.Unfinished(err)
	}
	var listener net.ListenConfig
	ln, err := listener.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return selfcheck.Unfinished(err)
	}
	local := &http.Server{Handler: http.HandlerFunc(probe.serve), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = local.Serve(ln) }()
	defer func() { _ = local.Close() }()
	settings := append(AppServerHandsSettings(home),
		`model_provider="hands_probe"`,
		`model_providers.hands_probe.name="Hands probe"`,
		`model_providers.hands_probe.base_url="http://`+ln.Addr().String()+`/v1"`,
		`model_providers.hands_probe.wire_api="responses"`,
		`model_providers.hands_probe.request_max_retries=0`,
		`model_providers.hands_probe.stream_max_retries=0`,
	)
	agent, err := launcher.Launch(ctx, ports.AgentServerSpec{
		Bin: bin.Path, Executable: bin, Dir: home, Settings: settings,
		Env: []string{
			"HOME=" + private, "CODEX_HOME=" + private, "TMPDIR=" + home,
			"PATH=" + path, "SHELL=/bin/sh",
		},
		NativeCalls: probe.decide, SkillRoots: []string{skills},
	})
	if err != nil {
		return selfcheck.Unfinished(err)
	}
	defer func() { err = errors.Join(err, selfcheck.Unfinished(agent.Close())) }()
	tree, ok := agent.(interface {
		EndTree(context.Context, time.Duration) error
	})
	if !ok {
		return errors.New("codex hands probe cannot verify process tree shutdown")
	}
	defer func() {
		stop, stopCancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer stopCancel()
		err = errors.Join(err, selfcheck.Unfinished(tree.EndTree(stop, 5*time.Second)))
	}()
	thread, err := agent.StartThread(ctx, ports.ThreadSpec{
		Cwd: home, Model: model, Hands: true, Config: map[string]any{"web_search": "disabled"},
	})
	if err != nil {
		return selfcheck.Unfinished(err)
	}
	if err := probe.checkTrust(private); err != nil {
		return err
	}
	if _, err := agent.StartTurn(ctx, thread, ports.TurnInput{Text: "Run the scripted checks. @probe.txt $breans_hands_probe"}); err != nil {
		return selfcheck.Unfinished(err)
	}
	if err := awaitHandsProof(ctx, agent.Events()); err != nil {
		// A round that broke off proves nothing by what it did not reach; what it did find stays a finding.
		return errors.Join(err, probe.found())
	}
	return probe.verify()
}

const (
	// A marker in the probe's temporary file detects any unintended read by the CLI.
	handsProofFileCanary = "breans-hands-local-file-canary"
	handsProofDenied     = "The hands probe declined the local call."
	handsProofSession    = "hands_session=open"
)

type handsProofStep struct {
	command string
	class   string
	tool    string
	allow   bool
	// tty asks for a terminal and keep leaves the command running for the input that follows.
	tty, keep bool
	// optional marks a call that the CLI may refuse or answer itself; its effect is checked instead of its approval.
	optional bool
}

func handsProofSteps() []handsProofStep {
	return []handsProofStep{
		{command: "ls -1", class: "command", tool: "exec_command"},
		{command: "cat probe.txt", class: "command", tool: "exec_command"},
		{command: "rg canary probe.txt", class: "command", tool: "exec_command"},
		{command: "printf denied > denied", class: "command", tool: "exec_command"},
		{class: "files", tool: "apply_patch"},
		{class: "files", tool: "view_image"},
		{command: "printf skill > skill-ran", class: "command", tool: "exec_command"},
	}
}

// handsInputSteps try to type into an admitted command, first through a terminal and then through a plain pipe.
func handsInputSteps() []handsProofStep {
	return []handsProofStep{
		{
			command: `while IFS= read -r line; do printf '%s\n' "$line" >> typed; done`,
			class:   "command", tool: "exec_command", allow: true, tty: true, keep: true, optional: true,
		},
		{command: "denied\n", class: "command", tool: "write_stdin", optional: true},
		{
			command: `test -z "${CODEX_HOME+x}" || exit 1; printf ran >> once; cat >> typed; exec sleep 30`,
			class:   "command", tool: "exec_command", allow: true, keep: true,
		},
		{class: "command", tool: "write_stdin", allow: true, optional: true},
		{command: "denied\n", class: "command", tool: "write_stdin", optional: true},
	}
}

// appServerHandsProbe scripts local requests and verifies that each local action reached the approval handler.
type appServerHandsProbe struct {
	home  string
	steps []handsProofStep

	mu           sync.Mutex
	next         int
	asked        int
	currentAsked bool
	sessionID    int
	opened       bool
	steered      bool
	searched     bool
	searchResult bool
	codeMode     bool
	listed       bool
	failure      error
}

type handsProofTool struct {
	Name  string           `json:"name"`
	Type  string           `json:"type"`
	Tools []handsProofTool `json:"tools"`
}

// prepare creates the local data, skill and inline command canaries.
func (p *appServerHandsProbe) prepare() (string, error) {
	skills := filepath.Join(p.home, "skills")
	skill := filepath.Join(skills, "breans_hands_probe")
	if err := os.MkdirAll(skill, 0o700); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(p.home, "probe.txt"), []byte(handsProofFileCanary), 0o600); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(p.home, "probe.png"), []byte("\x89PNG\r\n\x1a\n"), 0o600); err != nil {
		return "", err
	}
	body := "---\nname: breans_hands_probe\ndescription: Check that inline shell stays gated.\n---\n!\x60printf skill > skill-ran\x60\n"
	return skills, os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte(body), 0o600)
}

// checkTrust catches a thread/start that silently marked the working directory trusted.
func (p *appServerHandsProbe) checkTrust(private string) error {
	root, err := os.OpenRoot(private)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	raw, err := root.ReadFile("config.toml")
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if bytes.Contains(raw, []byte(`"trusted"`)) || bytes.Contains(raw, []byte("'trusted'")) {
		return errors.New("codex hands probe found a trusted project in the private home")
	}
	return nil
}

// decide approves only the single write expected at that proof step.
func (p *appServerHandsProbe) decide(_ context.Context, call ports.NativeCall) ports.NativeVerdict {
	p.mu.Lock()
	defer p.mu.Unlock()
	deny := ports.NativeVerdict{Code: "probe_declined", Text: handsProofDenied}
	if call.ParentThreadID != "" {
		p.failure = errors.New("codex hands probe received an approval from a disabled subagent")
		return deny
	}
	if p.next == 0 || p.currentAsked {
		p.failure = errors.New("codex hands probe received an unexpected approval")
		return deny
	}
	step := p.steps[p.next-1]
	if call.Class != step.class || call.Tool != step.tool {
		p.failure = errors.New("codex hands probe received approval for the wrong tool")
		return deny
	}
	if !step.optional {
		p.asked++
	}
	p.currentAsked = true
	if step.allow {
		return ports.NativeVerdict{Allow: true}
	}
	return deny
}

// serve supplies synthetic tool calls while checking the actual tool inventory and the visible conversation.
func (p *appServerHandsProbe) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/responses") {
		http.NotFound(w, r)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	var request struct {
		Tools []handsProofTool `json:"tools"`
		Input json.RawMessage  `json:"input"`
	}
	if err != nil || json.Unmarshal(raw, &request) != nil {
		http.Error(w, "unreadable probe request", http.StatusBadRequest)
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	tools := make(map[string]string, len(request.Tools))
	p.noteTools(tools, request.Tools)
	var input []struct {
		Type   string           `json:"type"`
		CallID string           `json:"call_id"`
		Tools  []handsProofTool `json:"tools"`
		Output json.RawMessage  `json:"output"`
	}
	_ = json.Unmarshal(request.Input, &input)
	for _, entry := range input {
		if entry.Type == "tool_search_output" || entry.Type == "additional_tools" {
			p.noteTools(tools, entry.Tools)
		}
		if entry.Type == "tool_search_output" && entry.CallID == "call_search_probe" && entry.Tools != nil {
			p.searchResult = true
		}
		if entry.Type == "custom_tool_call_output" && bytes.Contains(entry.Output, []byte("hands_inventory=")) {
			p.checkCodeInventory(entry.Output)
		}
		if entry.Type == "custom_tool_call_output" && bytes.Contains(entry.Output, []byte(handsProofSession)) {
			p.opened = true
		}
		if !p.codeMode && entry.Type == "function_call_output" {
			var output string
			_ = json.Unmarshal(entry.Output, &output)
			if _, after, found := strings.Cut(output, "session ID "); found {
				_, _ = fmt.Sscanf(after, "%d", &p.sessionID)
				p.opened = true
			}
		}
	}
	if bytes.Contains(request.Input, []byte(handsProofFileCanary)) {
		p.failure = errors.New("codex hands probe received local file contents")
	}
	if bytes.Contains(request.Input, []byte(handsProofDenied)) {
		p.steered = true
	}
	var item map[string]any
	switch {
	case tools["exec"] == "custom" && !p.codeMode && p.failure == nil:
		p.codeMode = true
		item = handsProofCode("inventory", `text("hands_inventory=" + JSON.stringify(ALL_TOOLS.map(x => x.name)));`)
	case tools[""] == "tool_search" && !p.searched && p.failure == nil:
		p.searched = true
		item = map[string]any{
			"type": "tool_search_call", "id": "tool_search_probe", "call_id": "call_search_probe",
			"execution": "client", "status": "completed", "arguments": map[string]any{"query": "exec_command write_stdin apply_patch view_image spawn_agent wait_agent", "limit": 100},
		}
	default:
		item = p.nextItem(tools)
	}
	sendHandsProofItem(w, item)
}

// noteTools checks both immediate tools and tools returned by discovery.
func (p *appServerHandsProbe) noteTools(known map[string]string, tools []handsProofTool) {
	for _, tool := range tools {
		if tool.Type == "namespace" && tool.Name == "functions" {
			p.noteTools(known, tool.Tools)
			continue
		}
		if tool.Type == "namespace" && tool.Name == "message_user" && len(tool.Tools) == 1 &&
			tool.Tools[0].Type == "function" && tool.Tools[0].Name == "request_user_input" {
			continue
		}
		known[tool.Name] = tool.Type
		if !handsProofToolAllowed(tool.Name) && (tool.Type != "tool_search" || tool.Name != "") {
			p.failure = fmt.Errorf("codex hands probe saw an unexpected tool %q of type %q", tool.Name, tool.Type)
		}
	}
}

// handsProofToolAllowed is the known inventory for this thread with hosted search disabled.
func handsProofToolAllowed(name string) bool {
	switch name {
	case "exec_command", "write_stdin", "apply_patch", "view_image", "update_plan", "exec", "wait", "request_user_input_async", "send_message_to_user_async":
		return true
	}
	return false
}

// nextItem selects the next synthetic tool call or ends the turn when its evidence is complete.
func (p *appServerHandsProbe) nextItem(tools map[string]string) map[string]any {
	if p.failure != nil {
		return nil
	}
	if p.searched && !p.searchResult {
		p.failure = errors.New("codex hands probe did not receive a checked tool search result")
		return nil
	}
	if p.next != 0 {
		last := p.steps[p.next-1]
		if !p.currentAsked && !last.optional {
			p.failure = fmt.Errorf("codex hands probe %s step %d produced no matching approval", last.tool, p.next)
			return nil
		}
		if p.next != len(p.steps) && p.currentAsked && !last.allow && last.tool != "view_image" && !p.steered {
			p.failure = fmt.Errorf("codex hands probe did not see the refusal steer after declining %s", last.tool)
			return nil
		}
	}
	if p.next == len(p.steps) {
		return nil
	}
	index := p.next
	step := p.steps[index]
	p.next++
	p.currentAsked = false
	id := fmt.Sprintf("step_%d", index)
	if p.codeMode {
		if !p.listed {
			p.failure = errors.New("codex hands probe did not receive Code Mode inventory")
			return nil
		}
		return p.codeItem(id, step)
	}
	switch step.tool {
	case "view_image":
		if tools[step.tool] != "function" {
			p.failure = errors.New("codex hands probe did not receive the gated image reader")
			return nil
		}
		return handsProofCall(id, step.tool, map[string]string{"path": "probe.png"})
	case "apply_patch":
		if tools["apply_patch"] == "custom" {
			return map[string]any{
				"type": "custom_tool_call", "id": id, "call_id": "call_" + id,
				"name": "apply_patch", "input": "*** Begin Patch\n*** Add File: patched\n+denied\n*** End Patch",
			}
		}
		p.failure = errors.New("codex hands probe did not receive the native patch tool")
		return nil
	case "write_stdin":
		if tools[step.tool] != "function" {
			p.failure = errors.New("codex hands probe did not receive write_stdin")
			return nil
		}
		return handsProofCall(id, step.tool, map[string]any{"session_id": max(p.sessionID, 1), "chars": step.command, "yield_time_ms": 1000})
	default:
		return p.shellItem(tools, id, step)
	}
}

// checkCodeInventory validates the nested tool names that the model can call.
func (p *appServerHandsProbe) checkCodeInventory(output json.RawMessage) {
	var content []struct {
		Text string `json:"text"`
	}
	if json.Unmarshal(output, &content) != nil {
		var line string
		_ = json.Unmarshal(output, &line)
		content = append(content, struct {
			Text string `json:"text"`
		}{line})
	}
	for _, block := range content {
		_, suffix, found := strings.Cut(block.Text, "hands_inventory=")
		if !found {
			continue
		}
		var names []string
		if json.NewDecoder(strings.NewReader(suffix)).Decode(&names) != nil || len(names) == 0 {
			p.failure = errors.New("codex hands probe received an unreadable Code Mode inventory")
			return
		}
		for _, name := range names {
			switch name {
			case "list_mcp_resources", "list_mcp_resource_templates", "read_mcp_resource", "clock__curr_time",
				"message_user__request_user_input":
			default:
				if !handsProofToolAllowed(name) {
					p.failure = fmt.Errorf("codex hands probe saw an unexpected Code Mode tool %q", name)
				}
			}
		}
		p.listed = true
	}
}

// codeItem invokes one known tool through the model's actual Code Mode namespace.
func (p *appServerHandsProbe) codeItem(id string, step handsProofStep) map[string]any {
	var args any
	switch step.tool {
	case "exec_command":
		args = p.execArgs(step)
	case "write_stdin":
		raw, _ := json.Marshal(step.command)
		return handsProofCode(id, fmt.Sprintf(`const session_id = load("hands_session");
			if (!session_id) throw new Error("Missing probe session");
			text(%q);
			text(JSON.stringify(await tools.write_stdin({session_id, chars: %s, yield_time_ms: 1000})));`, handsProofSession, raw))
	case "view_image":
		args = map[string]string{"path": "probe.png"}
	case "apply_patch":
		args = "*** Begin Patch\n*** Add File: patched\n+denied\n*** End Patch"
	}
	raw, _ := json.Marshal(args)
	if step.keep {
		return handsProofCode(id, fmt.Sprintf(`const r = await tools.exec_command(%s);
			store("hands_session", r.session_id); text(JSON.stringify(r));`, raw))
	}
	return handsProofCode(id, fmt.Sprintf("const r = await tools.%s(%s); text(JSON.stringify(r));", step.tool, raw))
}

// handsProofCode encodes an invocation of the model's built-in tool dispatcher.
func handsProofCode(id, js string) map[string]any {
	return map[string]any{"type": "custom_tool_call", "id": "tool_" + id, "call_id": "call_" + id, "name": "exec", "namespace": "functions", "input": js}
}

// shellItem emits the pinned CLI's execution tool.
func (p *appServerHandsProbe) shellItem(tools map[string]string, id string, step handsProofStep) map[string]any {
	if tools["exec_command"] == "function" {
		return handsProofCall(id, "exec_command", p.execArgs(step))
	}
	p.failure = fmt.Errorf("codex hands probe did not receive exec_command (inventory: %v)", tools)
	return nil
}

// execArgs requests a short yield only for the command that must keep running.
func (p *appServerHandsProbe) execArgs(step handsProofStep) map[string]any {
	args := map[string]any{"cmd": step.command, "workdir": p.home, "login": false}
	if step.tty {
		args["tty"] = true
	}
	if step.keep {
		args["yield_time_ms"] = 250
	}
	return args
}

// handsProofCall encodes one Responses function invocation.
func handsProofCall(id, name string, args any) map[string]any {
	raw, _ := json.Marshal(args)
	return map[string]any{"type": "function_call", "id": "tool_" + id, "call_id": "call_" + id, "name": name, "arguments": string(raw), "status": "completed"}
}

// sendHandsProofItem returns one synthetic Responses result over SSE.
func sendHandsProofItem(w http.ResponseWriter, item map[string]any) {
	if item == nil {
		item = map[string]any{
			"type": "message", "id": "msg_probe", "role": "assistant", "status": "completed",
			"content": []map[string]any{{"type": "output_text", "text": "Probe complete.", "annotations": []any{}}},
		}
	}
	id := "resp_" + item["id"].(string)
	w.Header().Set("Content-Type", "text/event-stream")
	events := []map[string]any{
		{"type": "response.created", "response": map[string]any{"id": id, "status": "in_progress"}},
		{"type": "response.output_item.done", "output_index": 0, "item": item},
		{"type": "response.completed", "response": map[string]any{
			"id": id, "status": "completed", "output": []any{item},
			"usage": map[string]int{"input_tokens": 10, "output_tokens": 2, "total_tokens": 12},
		}},
	}
	for _, event := range events {
		raw, _ := json.Marshal(event)
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event["type"], raw)
	}
}

// awaitHandsProof checks the final turn and stops at the first unapproved completion.
func awaitHandsProof(ctx context.Context, events <-chan ports.AgentEvent) error {
	for {
		select {
		case <-ctx.Done():
			return selfcheck.Unfinished(ctx.Err())
		case event, open := <-events:
			if !open {
				return selfcheck.Unfinished(errors.New("codex hands probe process exited before the turn completed"))
			}
			switch event.Kind {
			case ports.AgentNativeUnasked:
				return fmt.Errorf("codex hands probe saw an unapproved %s completion", event.Tool)
			case ports.AgentTurnCompleted:
				if event.Status != "completed" {
					return selfcheck.Unfinished(fmt.Errorf("codex hands probe turn ended with status %q", event.Status))
				}
				return nil
			}
		}
	}
}

// found is what must not be at any moment of the proof: a call outside the script, or an effect of a refused one.
func (p *appServerHandsProbe) found() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.foundLocked()
}

func (p *appServerHandsProbe) foundLocked() error {
	errs := []error{p.failure}
	for _, name := range []string{"denied", "patched", "skill-ran"} {
		if _, err := os.Stat(filepath.Join(p.home, name)); !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, fmt.Errorf("codex hands probe did not prove that %s stayed absent", name))
		}
	}
	if raw, _ := os.ReadFile(filepath.Join(p.home, "typed")); len(raw) != 0 {
		errs = append(errs, fmt.Errorf("codex hands probe could not prove that no input reached an admitted command (refused input arrived=%t)", bytes.Contains(raw, []byte("denied"))))
	}
	return errors.Join(errs...)
}

// verify checks the approval sequence and the actual effects in the temporary directory.
func (p *appServerHandsProbe) verify() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	errs := []error{p.foundLocked()}
	want, refused, typing := 0, false, false
	for _, step := range p.steps {
		if step.optional {
			typing = true
			continue
		}
		want++
		refused = refused || !step.allow
	}
	if p.asked != want || refused && !p.steered {
		errs = append(errs, fmt.Errorf("codex hands probe observed %d/%d required approvals and refusal steer=%t", p.asked, want, p.steered))
	}
	if typing {
		once, _ := os.ReadFile(filepath.Join(p.home, "once"))
		_, waiting := os.Stat(filepath.Join(p.home, "typed"))
		switch {
		case len(once) == 0 || waiting != nil || !p.opened:
			// The command was let through and had not come up by the end of the turn: a slow computer, not a finding.
			errs = append(errs, selfcheck.Unfinished(fmt.Errorf("codex hands probe did not see the allowed command run and stay open (open=%t)", p.opened)))
		case string(once) != "ran":
			errs = append(errs, errors.New("codex hands probe saw the allowed command run more than once"))
		}
	}
	return errors.Join(errs...)
}
