package richcheckmcp

import (
	"encoding/json"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/agentsheet"
)

// SheetOverItsSource reports whether the arguments of a tool call carry, in the action, a window longer than the limit of its source
// (agentsheet.MaxSpecBytes) as the agent wrote it, whitespace included. It lives here, not in the host server that asks, because the host
// side of the Orchestrator may not import the domain of Core (depguard service-orchestrator): this adapter is the one place of the host that
// holds the window check, as it holds the check of a message. The bytes are those of the request: the arguments are never encoded again
// before this, because encoding drops what the agent put between the tokens. Arguments that are not of the shape (no action, an action that
// is not an object) are the business of the schema, which refuses them next.
func SheetOverItsSource(arguments any) bool {
	raw, ok := arguments.(json.RawMessage)
	if !ok {
		return false
	}
	var args struct {
		Action struct {
			Sheet json.RawMessage `json:"sheet"`
		} `json:"action"`
	}
	return json.Unmarshal(raw, &args) == nil && len(args.Action.Sheet) > agentsheet.MaxSpecBytes
}

// SheetTooLargeReason is the text of the refusal of a window over the limit of its source, in the words every refusal of a window uses
// (agentsheet.Describe), so the agent reads the same code, path and limit from here as from the check of the window itself.
func SheetTooLargeReason() string {
	return agentsheet.Describe([]agentsheet.Problem{{Code: agentsheet.CodeTooLarge, Limit: agentsheet.MaxSpecBytes}})
}
