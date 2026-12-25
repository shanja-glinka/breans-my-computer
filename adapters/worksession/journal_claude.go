package worksession

import (
	"encoding/json"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/answerpassport"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// claudeParser reads the session journal of Claude Code 2.1.285 (verified
// against recordings of the pinned CLI, testdata/claude-2.1.285-session.jsonl):
//
//	{"type":"user","uuid":U,"message":{"role":"user","content":"…"}}           the person's message
//	{"type":"assistant","message":{"content":[{"type":"text","text":…},{"type":"tool_use",…}],"usage":{…}}}
//	{"type":"user","message":{"content":[{"type":"tool_result",…}]}}           a tool result, same turn
//	{"type":"system","subtype":"turn_duration"}                                end of the turn
//
// The answer is the text the agent wrote after its last tool result. Meta
// and sidechain (subagent) entries are not the conversation. Esc before the
// first answer records no end: see [Tracker.AbortOpen].
// Runtime evidence uses explicit main assistant message.model in the supported
// versions; only the runtime-evidence versions of the registry supply effort from perTurnEffort/effort, without fallback.
type claudeParser struct {
	// reply collects the agent's text since the last tool result.
	reply []string
	// counted is the API message whose usage was added last: Claude Code
	// writes one entry per content block, each with the message's usage.
	counted                                       string
	model, effort                                 string
	modelConflict, effortConflict, runtimeInvalid bool
}

type claudeLine struct {
	Type          string `json:"type"`
	Subtype       string `json:"subtype"`
	UUID          string `json:"uuid"`
	IsMeta        bool   `json:"isMeta"`
	IsSidechain   bool   `json:"isSidechain"`
	Version       string `json:"version"`
	Effort        string `json:"effort"`
	PerTurnEffort string `json:"perTurnEffort"`
	// IsAPIError and Error mark the entry Claude Code writes in place of an answer the provider refused (2.1.337, samples S3, S4, S6).
	IsAPIError bool            `json:"isApiErrorMessage"`
	Error      json.RawMessage `json:"error"`
	// ErrorType is the provider's own name of the refusal; Claude Code 2.1.355 journals a refused payment as the word unknown with it.
	ErrorType json.RawMessage `json:"apiErrorType"`
	Message   *struct {
		ID      string          `json:"id"`
		Role    string          `json:"role"`
		Model   string          `json:"model"`
		Content json.RawMessage `json:"content"`
		Usage   *struct {
			Input       int64 `json:"input_tokens"`
			CacheRead   int64 `json:"cache_read_input_tokens"`
			CacheCreate int64 `json:"cache_creation_input_tokens"`
			Output      int64 `json:"output_tokens"`
		} `json:"usage"`
	} `json:"message"`
}

type claudeBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// interruptedPrefix starts the entry Claude Code records when the person
// interrupts a turn that already answered or used a tool.
const interruptedPrefix = "[Request interrupted by user"

func (c *claudeParser) apply(t *Tracker, line []byte) {
	var l claudeLine
	if json.Unmarshal(line, &l) != nil {
		c.runtimeInvalid = true
		if turn := t.last(); turn != nil {
			turn.Runtime = nil
		}
		return
	}
	if l.Version != "" {
		t.version = l.Version
	}
	if l.IsSidechain {
		return
	}
	turn := t.last()
	open := turn != nil && !turn.Done
	switch {
	case l.Type == "system" && l.Subtype == "turn_duration":
		if open {
			turn.Done, turn.Reply = true, strings.TrimSpace(strings.Join(c.reply, "\n\n"))
		}
		c.reply = nil
	case l.Type == "user" && l.Message != nil && !l.IsMeta:
		text, tool := claudeUser(l.Message.Content)
		switch {
		case tool:
			c.reply = nil
		case strings.HasPrefix(text, interruptedPrefix):
			if open {
				turn.Done, turn.Aborted = true, true
			}
			c.reply = nil
		case text != "":
			if open {
				// A new message without an end of the previous turn (Esc before
				// its first answer): that turn is over.
				turn.Done, turn.Aborted = true, true
			}
			c.reply = nil
			c.model, c.effort, c.counted = "", "", ""
			c.modelConflict, c.effortConflict, c.runtimeInvalid = false, false, false
			t.start(ports.SessionTurn{ID: l.UUID, User: text})
		}
	case l.Type == "assistant" && l.Message != nil && open:
		if kind := claudeRefusal(t.version, l); kind != "" {
			// The provider refused the login (IMPL-087 sessions v1): the turn ends here, and its text is the CLI's notice, never an answer.
			turn.Done, turn.Failure, turn.Reply = true, kind, ""
			c.reply = nil
			return
		}
		c.runtime(turn, l)
		var blocks []claudeBlock
		if json.Unmarshal(l.Message.Content, &blocks) == nil {
			for _, b := range blocks {
				if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
					c.reply = append(c.reply, b.Text)
				}
			}
		}
		if u := l.Message.Usage; u != nil && (l.Message.ID == "" || l.Message.ID != c.counted) {
			c.counted = l.Message.ID
			if turn.Usage == nil {
				turn.Usage = &ports.SessionTurnUsage{}
			}
			turn.Usage.InputTokens += u.Input + u.CacheRead + u.CacheCreate
			turn.Usage.CachedInputTokens += u.CacheRead
			turn.Usage.OutputTokens += u.Output
		}
	}
}

// runtime records only explicit assistant-entry values of verified journal shapes.
func (c *claudeParser) runtime(turn *ports.SessionTurn, l claudeLine) {
	if !clisupport.RuntimeEvidence(FormatClaude, l.Version) && !clisupport.ModelOnlyEvidence(FormatClaude, l.Version) {
		c.runtimeInvalid = true
	}
	model := runtimeScalar(l.Message.Model)
	if l.Message.Model != "" && model == "" || c.model != "" && model != "" && c.model != model {
		c.modelConflict = true
	}
	if model != "" {
		c.model = model
	}
	if clisupport.RuntimeEvidence(FormatClaude, l.Version) {
		if l.PerTurnEffort != "" && runtimeScalar(l.PerTurnEffort) == "" || l.Effort != "" && runtimeScalar(l.Effort) == "" {
			c.effortConflict = true
		}
		effort := runtimeScalar(l.PerTurnEffort)
		if effort == "" {
			effort = runtimeScalar(l.Effort)
		}
		if l.PerTurnEffort != "" && l.Effort != "" && l.PerTurnEffort != l.Effort || c.effort != "" && effort != "" && c.effort != effort {
			c.effortConflict = true
		}
		if effort != "" {
			c.effort = effort
		}
	}
	r := answerpassport.NativeRuntime{Model: c.model, Effort: c.effort, JournalVersion: l.Version}
	if c.modelConflict {
		r.Model = ""
	}
	if c.effortConflict {
		r.Effort = ""
	}
	turn.Runtime = nil
	if !c.runtimeInvalid && r.Valid("claude") {
		turn.Runtime = &r
	}
}

// claudeRefusal is the refusal an assistant entry records: an API error entry of a verified version (clisupport.RefusalEvidence) with
// the synthetic model and an error word that names a refusal of the login. An overload or a server error is no refusal.
func claudeRefusal(version string, l claudeLine) clisupport.RefusalKind {
	if !l.IsAPIError || l.Message == nil || l.Message.Model != "<synthetic>" || !clisupport.RefusalEvidence(FormatClaude, version) {
		return ""
	}
	var word string
	if json.Unmarshal(l.Error, &word) != nil {
		return ""
	}
	if word == "unknown" {
		var kind string
		if json.Unmarshal(l.ErrorType, &kind) == nil && kind == "billing_error" {
			word = kind
		}
	}
	return clisupport.ClaudeErrorKind(word)
}

// claudeUser reads the content of a user entry: the person's text, or that
// it carries tool results (string content is always the person's text).
func claudeUser(raw json.RawMessage) (text string, tool bool) {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s, false
	}
	var blocks []claudeBlock
	if json.Unmarshal(raw, &blocks) != nil {
		return "", false
	}
	var parts []string
	for _, b := range blocks {
		switch b.Type {
		case "tool_result":
			return "", true
		case "text":
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n"), false
}
