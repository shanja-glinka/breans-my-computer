package claudesession

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

const (
	nativeGateName  = "native_gate"
	nativeTools     = "Bash,Read,Edit,Write,NotebookEdit,Glob,Grep,WebFetch,WebSearch,Agent,Skill"
	skillPluginName = "computer-skills"
	nativeSettings  = `{"disableAllHooks":true,"autoMemoryEnabled":false,"disableSkillShellExecution":true,"disableBundledSkills":true,"sandbox":{"enabled":false},"permissions":{"disableBypassPermissionsMode":"disable","allow":["Skill(computer-skills:*)"],"ask":["Bash","Read","Edit","Write","NotebookEdit","Glob","Grep","WebFetch","WebSearch"]}}`
	nativeSchema    = `{"type":"object","properties":{"tool_name":{"type":"string"},"input":{"type":"object"},"tool_use_id":{"type":"string"}}}`
	nativeRefusal   = "Computer access is unavailable for this call. Tell the owner and do not try another way."
)

func handsFlags() []string {
	return []string{
		"--permission-mode", "default", "--permission-prompt-tool", toolPrefix + nativeGateName,
		"--setting-sources", "",
	}
}

func handsEnvironment() []string {
	return []string{
		"CLAUDE_CODE_DISABLE_BACKGROUND_TASKS=1", "CLAUDE_CODE_DISABLE_CLAUDE_MDS=1",
		"CLAUDE_CODE_DISABLE_AUTO_MEMORY=1", "ENABLE_CLAUDEAI_MCP_SERVERS=false",
		"BASH_DEFAULT_TIMEOUT_MS=600000", "BASH_MAX_TIMEOUT_MS=3300000",
	}
}

// HandsProfileDigest identifies the arguments, permissions and environment used by a hands thread.
func HandsProfileDigest() string {
	values := append([]string{nativeTools, nativeSettings, skillPluginName}, handsFlags()...)
	values = append(values, handsEnvironment()...)
	digest := sha256.Sum256([]byte(strings.Join(values, "\x00")))
	return hex.EncodeToString(digest[:])
}

func (s *server) handsArgs(t *thread) ([]string, error) {
	path := filepath.Join(s.privDir, "hands-"+t.id+".json")
	if err := writeSecret(path, []byte(nativeSettings)); err != nil {
		return nil, err
	}
	args := append(handsFlags(), "--settings", path)
	if len(s.skillRoots) == 0 {
		return args, nil
	}
	plugin := s.handsPluginPath(t.id)
	if err := prepareHandsSkills(plugin, s.skillRoots); err != nil {
		return nil, errors.New("claude could not prepare the computer skills plugin")
	}
	return append(args, "--plugin-dir", plugin), nil
}

func (s *server) handsPluginPath(threadID string) string {
	return filepath.Join(s.privDir, "hands-skills-"+threadID)
}

func withHandsEnvironment(base []string) []string {
	env := slices.Clone(base)
	for _, binding := range handsEnvironment() {
		name, _, _ := strings.Cut(binding, "=")
		env = slices.DeleteFunc(env, func(entry string) bool { return strings.HasPrefix(entry, name+"=") })
		env = append(env, binding)
	}
	return env
}

type nativeRequest struct {
	Tool  string          `json:"tool_name"`
	Input json.RawMessage `json:"input"`
	ID    string          `json:"tool_use_id"`
}

type nativeApproval struct {
	tool    string
	allowed bool
}

type nativeAnswer struct {
	Behavior     string          `json:"behavior"`
	Message      string          `json:"message,omitempty"`
	UpdatedInput json.RawMessage `json:"updatedInput,omitempty"`
}

// nativeClass recognizes only the built-in tools covered by the hands permission rules.
func nativeClass(tool string) string {
	switch tool {
	case "Bash":
		return "command"
	case "Read", "Edit", "Write", "NotebookEdit", "Glob", "Grep":
		return "files"
	case "WebFetch":
		return "web_page"
	case "WebSearch":
		return "web_search"
	default:
		return ""
	}
}

// nativeGate binds the permission request to the active turn before asking the host. Claude Code sends the id of the call it asks about both
// in the arguments and in _meta; a call of this tool by the model carries its own id there, which the model cannot know, so it asks nothing.
func (s *server) nativeGate(t *thread) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		answer := nativeAnswer{Behavior: "deny", Message: nativeRefusal}
		var call nativeRequest
		if req != nil && req.Params != nil && json.Unmarshal(req.Params.Arguments, &call) == nil && call.ID != "" &&
			req.Params.GetMeta()[toolUseMetaKey] == call.ID && len(call.Input) > 0 && call.Input[0] == '{' {
			answer = s.decideNative(ctx, t, call)
		}
		raw, err := json.Marshal(answer)
		if err != nil {
			return textResult(`{"behavior":"deny","message":"Computer access is unavailable."}`, false), nil
		}
		return textResult(string(raw), false), nil
	}
}

func (s *server) decideNative(ctx context.Context, t *thread, call nativeRequest) nativeAnswer {
	denied := nativeAnswer{Behavior: "deny", Message: nativeRefusal}
	class := nativeClass(call.Tool)
	if class == "" || s.nativeCalls == nil || s.treesEnding.Load() || !s.beginTool() {
		return denied
	}
	defer s.tools.Done()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(s.stop, cancel)
	defer stop()
	t.mu.Lock()
	turn, serial, p := t.activeTurn, t.turnSerial, t.proc
	if ctx.Err() != nil || s.stop.Err() != nil || turn == "" || t.interrupted || !t.spec.Hands || !t.canSteer(turn) {
		t.mu.Unlock()
		return denied
	}
	parent, known := t.nativeParent(ctx, call, turn, serial, s.toolWait)
	if !known {
		t.mu.Unlock()
		return denied
	}
	if _, replay := t.nativeApprovals[call.ID]; replay {
		t.mu.Unlock()
		return denied
	}
	if t.nativeApprovals == nil {
		t.nativeApprovals = make(map[string]nativeApproval)
	}
	t.nativeApprovals[call.ID] = nativeApproval{tool: call.Tool}
	t.mu.Unlock()

	native := ports.NativeCall{ThreadID: t.id, TurnID: turn, CallID: call.ID, Tool: call.Tool, Class: class}
	if parent != "" {
		native.ThreadID, native.ParentThreadID = parent, t.id
	}
	verdict := s.runNativeCall(ctx, native)
	if !verdict.Allow {
		if verdict.Text != "" {
			denied.Message = verdict.Text
		}
		return denied
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if ctx.Err() != nil || s.stop.Err() != nil || s.treesEnding.Load() || t.turnSerial != serial || t.proc != p || t.interrupted || !t.canSteer(turn) {
		return denied
	}
	t.nativeApprovals[call.ID] = nativeApproval{tool: call.Tool, allowed: true}
	return nativeAnswer{Behavior: "allow", UpdatedInput: call.Input}
}

// nativeParent correlates child calls with stdout while an Agent invocation is outstanding. The turn is already bound,
// and calls with no possible subagent do not have to wait for stdout. The line may have come while the computer stood still, so it is
// looked for once more when the time is over. The caller holds the thread lock.
func (t *thread) nativeParent(ctx context.Context, call nativeRequest, turn string, serial uint64, limit time.Duration) (string, bool) {
	use, announced := t.toolUses[call.ID]
	if announced {
		return use.parent, use.turn == serial && use.name == call.Tool && !use.result
	}
	if t.activeAgents == 0 {
		return "", true
	}

	wait, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	for ctx.Err() == nil && t.turnSerial == serial && !t.interrupted && t.canSteer(turn) {
		if use, ok := t.toolUses[call.ID]; ok {
			return use.parent, use.turn == serial && use.name == call.Tool && !use.result
		}
		if t.activeAgents == 0 || wait.Err() != nil {
			break
		}
		changed := t.toolChanged
		t.mu.Unlock()
		select {
		case <-wait.Done():
		case <-changed:
		}
		t.mu.Lock()
	}
	return "", false
}

func (s *server) runNativeCall(ctx context.Context, call ports.NativeCall) (verdict ports.NativeVerdict) {
	defer func() {
		if recover() != nil {
			verdict = ports.NativeVerdict{}
		}
	}()
	return s.nativeCalls(ctx, call)
}

type sessionTree interface {
	EndTree(context.Context, time.Duration) error
}

type trackedRunner interface {
	StartTracked(context.Context, ports.Process, []*os.File) (ports.Session, error)
}

// startTracked refuses to start hands through a runner that cannot track and prove the end of the process tree.
func (s *server) startTracked(ctx context.Context, proc ports.Process, files []*os.File) (ports.Session, error) {
	runner, ok := s.sessions.(trackedRunner)
	if !ok {
		return nil, errors.Join(ports.ErrNotStarted, errors.New("claude runner cannot track a process tree"))
	}
	s.treesMu.Lock()
	defer s.treesMu.Unlock()
	if s.treesEnding.Load() || ctx.Err() != nil {
		return nil, ports.ErrNotStarted
	}
	sess, err := runner.StartTracked(ctx, proc, files)
	if sess != nil {
		tree, ok := sess.(sessionTree)
		if !ok {
			return sess, errors.New("claude tracked session cannot prove that its process tree ended")
		}
		s.trees = append(s.trees, tree)
	}
	return sess, err
}

// EndTree stops hands and proves that every process tree launched by this server is empty.
func (s *server) EndTree(ctx context.Context, grace time.Duration) error {
	s.treesEnding.Store(true)
	s.treesMu.Lock()
	defer s.treesMu.Unlock()
	var errs []error
	s.trees = slices.DeleteFunc(s.trees, func(tree sessionTree) bool {
		err := tree.EndTree(ctx, grace)
		if err != nil {
			errs = append(errs, err)
		}
		return err == nil
	})
	return errors.Join(errs...)
}
