package taskexecution

import (
	"context"
	"encoding/json"
	"fmt"

	task "github.com/shanja-glinka/agent-threads/services/main/internal/domain/instrumental"
	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	orchports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// ErrModelUnverified refuses a task model call on a route without a verified
// hosted authorization for automatic task use (PC-Q06): the real Codex and
// Claude cli_login routes. Nothing is sent; the refusal is final for the job.
var ErrModelUnverified = fmt.Errorf("%w: task model call needs a verified hosted authorization (PC-Q06)", task.ErrUnsupported)

// ReasonModelUnverified is the machine-readable reason of [ErrModelUnverified].
const ReasonModelUnverified = "task_model_auth_unverified"

// ModelCall performs exactly one provider call for the current attempt: the
// attempt holds its own permit and passed Core's dispatch check at its
// dispatching ack. It returns the provider's reply and measured usage; a
// [orchports.ErrNotStarted] error proves the call was never sent.
type ModelCall = func(ctx context.Context, prompt string) (orchports.TurnResult, error)

// modelRouteVerified admits task model calls only on the fake/fake runtime.
// Every other route, including real cli_login subscriptions, stays refused
// until PC-Q06 records a verified hosted authorization; it never falls back.
func modelRouteVerified(r orch.ProviderRoute) bool {
	return r.Provider == "fake" && r.AuthKind == "fake"
}

// modelRoutesVerified requires a non-empty route set whose every route is verified.
func modelRoutesVerified(a *orch.ProviderAuthority) bool {
	if a == nil || len(a.AllowedRoutes) == 0 {
		return false
	}
	for _, r := range a.AllowedRoutes {
		if !modelRouteVerified(r) {
			return false
		}
	}
	return true
}

// modelPrompt is the bounded accepted intent and tool input of the task; the
// workspace bytes never enter a provider prompt.
func modelPrompt(t task.Task) string {
	raw, _ := json.Marshal(struct { // Two strings and valid JSON cannot fail to encode.
		Intent string          `json:"intent"`
		Input  json.RawMessage `json:"input"`
	}{t.Intent, t.Run.Input})
	return string(raw)
}

// modelReply keeps a structured reply or encodes the provider text as JSON.
func modelReply(out orchports.TurnResult) json.RawMessage {
	if len(out.Output) > 0 && json.Valid(out.Output) {
		return out.Output
	}
	raw, _ := json.Marshal(out.RawText) // A string always encodes.
	return raw
}
