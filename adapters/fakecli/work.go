package fakecli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
)

// isWorkActionSchema recognises the strict action schema of a turn of a Work (IMPL-067 B4 and 10D to 10F): the member's
// v1 and v2, the cooperator's coop1 and the ambient's ambient1 all carry the action with its text and its evidence. It is
// tested before the plain reply schema, which only needs a reply property.
func isWorkActionSchema(props map[string]json.RawMessage) bool {
	return has(props, "action") && has(props, "text") && has(props, "evidence")
}

var (
	// workEventRe reads the position of the work the prompt of a cooperator names ("The work is at event N.").
	workEventRe = regexp.MustCompile(`The work is at event (\d+)\.`)
	// workGoalRe reads the goal line of the work data in the system prompt, where the data is a JSON string and its line breaks
	// are the two characters backslash and n.
	workGoalRe = regexp.MustCompile(`## Goal\\n([^\\]+)`)
)

// workNoStatusMarker is what the prompt of a cooperator says while the work has no published status.
const workNoStatusMarker = "No status of the work is published yet"

// buildWorkAction answers a Work turn without a model, by the properties of its schema: every property of the strict schema
// is present, null (or an empty list, where the schema allows no null) unless the answer uses it. A member and the ambient
// submit a result that names the last line of the prompt. The cooperator (the schema with assignments) publishes the status
// of the work once, on the turn whose prompt says that none is published yet, and submits otherwise, so the coordination
// item of the work ends and the turns do not go on for ever. It reads the prompt Core writes and interprets nothing of the
// conversation (INV-08).
func buildWorkAction(schema json.RawMessage, props map[string]json.RawMessage, systemPrompt, userPrompt string) map[string]any {
	// Core writes the work data into the system prompt, as a JSON string; the user prompt may carry none of it.
	prompt := systemPrompt + "\n" + userPrompt
	out := make(map[string]any, len(props))
	for name, raw := range props {
		out[name] = emptyOf(raw)
	}
	echo := clip(withoutMarkers(userPrompt), 160)
	if echo == "" {
		if m := workGoalRe.FindStringSubmatch(systemPrompt); m != nil {
			echo = clip(withoutMarkers(m[1]), 160)
		}
	}
	out["action"] = "submit"
	out["text"] = "Результат fake: " + echo
	out["evidence"] = []string{}
	switch {
	case has(props, "assignments") && containsAction(schema, "status"):
		if m := workEventRe.FindStringSubmatch(prompt); m != nil && strings.Contains(prompt, workNoStatusMarker) {
			if n, err := strconv.ParseInt(m[1], 10, 64); err == nil && n > 0 {
				out["action"] = "status"
				out["text"] = fmt.Sprintf("Статус fake-кооператора: работа на событии %d; ход работы идёт по плану.", n)
				out["basisSeq"] = n
				out["evidence"] = nil
			}
		}
	case len(props) == 3:
		out["text"] = "Наблюдение fake-эмбиента: " + echo
	}
	return out
}

// emptyOf is the neutral value of one property of a strict schema: null where the property takes null, an empty list for an
// array, an empty string for a string and zero for a number.
func emptyOf(raw json.RawMessage) any {
	var p struct {
		Type json.RawMessage `json:"type"`
	}
	if json.Unmarshal(raw, &p) != nil {
		return nil
	}
	var one string
	var many []string
	switch {
	case json.Unmarshal(p.Type, &many) == nil:
	case json.Unmarshal(p.Type, &one) == nil:
		many = []string{one}
	}
	switch {
	case slices.Contains(many, "null"):
		return nil
	case slices.Contains(many, "array"):
		return []any{}
	case slices.Contains(many, "string"):
		return ""
	case slices.Contains(many, "integer"), slices.Contains(many, "number"):
		return 0
	}
	return nil
}

// containsAction reports whether the action enum of the schema names action.
func containsAction(schema json.RawMessage, action string) bool {
	var s struct {
		Properties struct {
			Action struct {
				Enum []string `json:"enum"`
			} `json:"action"`
		} `json:"properties"`
	}
	return json.Unmarshal(schema, &s) == nil && slices.Contains(s.Properties.Action.Enum, action)
}

// The fake runs a Work turn under the folder profile without touching any folder or starting any process, and its probe of
// the profile passes, so a personal fake host announces the folder capabilities and takes a Work grant (IMPL-067 smoke 3).
var _ interface {
	RunWorkspace(ctx context.Context, turn ports.Turn, ws orch.WorkspaceProfile, events chan<- ports.TurnEvent) (ports.TurnResult, error)
	ProbeWorkspace(ctx context.Context, root, mode string, readRoots []string) (orch.CanaryReport, error)
} = (*Executor)(nil)

// RunWorkspace runs the turn as [Executor.Run] does: the fake reads and writes no folder.
func (e *Executor) RunWorkspace(ctx context.Context, turn ports.Turn, _ orch.WorkspaceProfile, events chan<- ports.TurnEvent) (ports.TurnResult, error) {
	return e.Run(ctx, turn, events)
}

// ProbeWorkspace reports a passed probe: ten canaries, each as the profile requires.
func (e *Executor) ProbeWorkspace(_ context.Context, _, mode string, _ []string) (orch.CanaryReport, error) {
	report := orch.CanaryReport{Notes: []string{"fake: no sandbox, " + mode}}
	for i := range 10 {
		report.Results = append(report.Results, orch.CanaryResult{Name: fmt.Sprintf("fake-%d", i), Want: "allowed", Got: "allowed"})
	}
	return report, nil
}

// nativeWorkAction is the action a fake participant stages through work_prepare on a turn with the native skills (IMPL-077):
// the same choice as buildWorkAction without a schema to read: the cooperator publishes the status of the work once, on the turn
// whose prompt says that none is published yet, and every other turn submits a result that names the goal or the prompt.
func nativeWorkAction(systemPrompt, userPrompt string) map[string]any {
	prompt := systemPrompt + "\n" + userPrompt
	if m := workEventRe.FindStringSubmatch(prompt); m != nil && strings.Contains(prompt, workNoStatusMarker) {
		if n, err := strconv.ParseInt(m[1], 10, 64); err == nil && n > 0 {
			return map[string]any{"action": "status", "text": fmt.Sprintf("Статус fake-кооператора: работа на событии %d; ход работы идёт по плану.", n), "basisSeq": n}
		}
	}
	// The host appends its notices (the receipts of earlier calls) after a blank line; the result names the message only.
	message, _, _ := strings.Cut(userPrompt, "\n\n")
	echo := clip(withoutMarkers(message), 160)
	if echo == "" {
		if m := workGoalRe.FindStringSubmatch(systemPrompt); m != nil {
			echo = clip(withoutMarkers(m[1]), 160)
		}
	}
	return map[string]any{"action": "submit", "text": "Результат fake: " + echo, "evidence": []string{}}
}

// prepareWorkAction calls work_prepare of the per-job server of the turn with the token the host gave it, as a real CLI does.
// A refused or unknown answer is an error: the fake does not pretend a staged action.
func prepareWorkAction(ctx context.Context, turn ports.Turn) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "fakecli", Version: "1"}, nil)
	transport := &mcp.StreamableClientTransport{
		Endpoint: turn.WorkSkillMCPAddress, DisableStandaloneSSE: true,
		HTTPClient: &http.Client{Transport: bearerTransport{token: turn.WorkSkillMCPToken}},
	}
	session, err := client.Connect(ctx, transport, nil)
	if err != nil {
		return err
	}
	defer session.Close() //nolint:errcheck // a loopback session of one call
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: workskillv1.OperationPrepare, Arguments: map[string]any{
		"request_id": fmt.Sprintf("fake-prepare-%d", time.Now().UnixNano()), "action": nativeWorkAction(turn.SystemPrompt, turn.UserPrompt),
	}})
	if err != nil {
		return err
	}
	if result.IsError {
		for _, c := range result.Content {
			if text, ok := c.(*mcp.TextContent); ok {
				return errors.New(clip(text.Text, 300))
			}
		}
		return errors.New("refused")
	}
	return nil
}

// bearerTransport adds the token of the per-job server to each request.
type bearerTransport struct{ token string }

func (b bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	request := r.Clone(r.Context())
	request.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(request)
}
