package worksession

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/answerpassport"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// codexParser reads the rollout journal of Codex 0.159.2 (verified against
// recordings of the pinned CLI, testdata/codex-0.159.2-rollout.jsonl):
//
//	{"type":"event_msg","payload":{"type":"task_started","turn_id":T}}
//	{"type":"event_msg","payload":{"type":"item_completed","turn_id":T,
//	    "item":{"type":"UserMessage","content":[{"type":"text","text":…}]}}}
//	{"type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{…}}}}
//	{"type":"event_msg","payload":{"type":"task_complete","turn_id":T,"last_agent_message":…}}
//	{"type":"event_msg","payload":{"type":"turn_aborted","turn_id":T}}
//
// A turn is the span between task_started and task_complete (finished, its
// last agent message is the answer) or turn_aborted (interrupted).
// Runtime evidence is narrower: only 0.161.0 explicit settings, recorded
// before that turn, establish model/effort. No launch/default is substituted.
type codexParser struct {
	nativeID string
	settings *answerpassport.NativeRuntime
}

type codexLine struct {
	Type    string `json:"type"`
	Payload struct {
		CLIVersion     string `json:"cli_version"`
		ID             string `json:"id"`
		ThreadID       string `json:"thread_id"`
		ThreadSettings *struct {
			Model             string `json:"model"`
			Effort            string `json:"reasoning_effort"`
			CollaborationMode *struct {
				Settings struct {
					Model  string `json:"model"`
					Effort string `json:"reasoning_effort"`
				} `json:"settings"`
			} `json:"collaboration_mode"`
		} `json:"thread_settings"`
		Type             string  `json:"type"`
		TurnID           string  `json:"turn_id"`
		LastAgentMessage *string `json:"last_agent_message"`
		// Error is the failure a task_complete records (0.175.0, sample S8): codex_error_info holds one variant with the HTTP status.
		Error *struct {
			Info map[string]json.RawMessage `json:"codex_error_info"`
		} `json:"error"`
		Item struct {
			Type    string `json:"type"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"item"`
		Info *struct {
			Last struct {
				Input  int64 `json:"input_tokens"`
				Cached int64 `json:"cached_input_tokens"`
				Output int64 `json:"output_tokens"`
			} `json:"last_token_usage"`
		} `json:"info"`
	} `json:"payload"`
}

func (c *codexParser) apply(t *Tracker, line []byte) {
	var l codexLine
	if json.Unmarshal(line, &l) != nil {
		c.settings = nil
		if turn := t.last(); turn != nil {
			turn.Runtime = nil
		}
		return
	}
	if l.Type == "session_meta" && l.Payload.CLIVersion != "" {
		t.version = l.Payload.CLIVersion
		c.nativeID = l.Payload.ID
	}
	if l.Type != "event_msg" {
		return
	}
	p := l.Payload
	turn := t.last()
	current := turn != nil && !turn.Done && (p.TurnID == "" || turn.ID == p.TurnID)
	switch p.Type {
	case "thread_settings_applied":
		if !clisupport.RuntimeEvidence(FormatCodex, t.version) || c.nativeID == "" || p.ThreadID != c.nativeID || p.ThreadSettings == nil {
			return
		}
		s := p.ThreadSettings
		r := answerpassport.NativeRuntime{Model: runtimeScalar(s.Model), Effort: runtimeScalar(s.Effort), JournalVersion: t.version}
		if s.CollaborationMode != nil {
			other := s.CollaborationMode.Settings
			if other.Model != "" && other.Model != s.Model {
				r.Model = ""
			}
			if other.Effort != "" && other.Effort != s.Effort {
				r.Effort = ""
			}
		}
		if current && (turn.Runtime == nil || turn.Runtime.Model != r.Model || turn.Runtime.Effort != r.Effort) {
			// A settings change in an open turn does not prove a single runtime.
			turn.Runtime = nil
		}
		c.settings = nil
		if r.Valid("codex") {
			c.settings = &r
		}
	case "task_started":
		if turn != nil && !turn.Done {
			// A new turn without an end of the previous one: that one is over.
			turn.Done, turn.Aborted = true, true
		}
		next := ports.SessionTurn{ID: p.TurnID}
		if c.settings != nil && clisupport.RuntimeEvidence(FormatCodex, t.version) {
			r := *c.settings
			next.Runtime = &r
		}
		t.start(next)
	case "item_completed":
		if !current || p.Item.Type != "UserMessage" {
			return
		}
		var text []string
		for _, c := range p.Item.Content {
			if c.Type == "text" {
				text = append(text, c.Text)
			}
		}
		if turn.User == "" {
			turn.User = strings.Join(text, "\n")
		}
	case "token_count":
		if current && p.Info != nil {
			u := p.Info.Last
			turn.Usage = &ports.SessionTurnUsage{InputTokens: u.Input, CachedInputTokens: u.Cached, OutputTokens: u.Output}
		}
	case "task_complete":
		if current {
			turn.Done = true
			if p.LastAgentMessage != nil {
				turn.Reply = *p.LastAgentMessage
			}
			if kind := codexRefusal(t.version, p.Error); kind != "" {
				// The provider refused the login (IMPL-087 sessions v1): the turn is over without an answer.
				turn.Failure, turn.Reply = kind, ""
			}
		}
	case "turn_aborted":
		if current {
			turn.Done, turn.Aborted = true, true
		}
	}
}

// codexRefusal is the refusal the error of a task_complete records in a verified version (clisupport.RefusalEvidence): a variant of
// codex_error_info with an HTTP status that names a refusal of the login, or a usage-limit variant. A server error is no refusal.
func codexRefusal(version string, e *struct {
	Info map[string]json.RawMessage `json:"codex_error_info"`
},
) clisupport.RefusalKind {
	if e == nil || !clisupport.RefusalEvidence(FormatCodex, version) {
		return ""
	}
	variants := make([]string, 0, len(e.Info))
	for v := range e.Info {
		variants = append(variants, v)
	}
	slices.Sort(variants)
	for _, v := range variants {
		var detail struct {
			Status int `json:"http_status_code"`
		}
		_ = json.Unmarshal(e.Info[v], &detail)
		if kind := clisupport.CodexErrorKind(v, detail.Status); kind != "" {
			return kind
		}
	}
	return ""
}
