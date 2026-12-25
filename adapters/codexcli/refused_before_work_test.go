package codexcli

import (
	"errors"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// TestRefusedBeforeWorkNeedsAStreamWithoutAction is the proof the host needs before it offers a refused turn to the next login (IMPL-087
// D-192 item 13): only the start, reasoning and the failure prove nothing ran; a command, a change, a message, an unknown event or an
// empty stream proves nothing, so the turn is never run twice.
func TestRefusedBeforeWorkNeedsAStreamWithoutAction(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		stream string
		proven bool
	}{
		{"limit before any work", `{"type":"thread.started","thread_id":"t"}
{"type":"turn.started"}
{"type":"item.completed","item":{"type":"reasoning"}}
{"type":"error","message":"usage limit"}
{"type":"turn.failed","error":{"message":"usage limit"}}`, true},
		{"command", `{"type":"turn.started"}
{"type":"item.started","item":{"type":"command_execution"}}
{"type":"turn.failed"}`, false},
		{"file change", `{"type":"turn.started"}
{"type":"item.completed","item":{"type":"file_change"}}`, false},
		{"item without type", `{"type":"turn.started"}
{"type":"item.completed"}`, false},
		{"unknown event", `{"type":"turn.started"}
{"type":"turn.completed"}`, false},
		{"empty stream", "", false},
		{"a line that is not JSON", `{"type":"turn.started"}
wrote report.txt
{"type":"turn.failed"}`, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := errors.Is(refusedBeforeWork([]byte(c.stream)), ports.ErrRefusedBeforeWork); got != c.proven {
				t.Fatalf("proven = %v, want %v", got, c.proven)
			}
		})
	}
}

// TestClassifyNamesTheTerminalRefusals is the kind of a batch turn's terminal message (IMPL-087 F03): the usage limit, a lost sign-in, a
// billing refusal and a lost connection are typed and move the turn to the next login; an overload or another server error never does.
func TestClassifyNamesTheTerminalRefusals(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		message string
		limit   bool
		kind    ports.ErrorKind
	}{
		"usage limit":     {message: "You’ve hit your usage limit. Try again later.", limit: true},
		"sign-in":         {message: "unexpected status 401 Unauthorized: Your authentication token has expired. Please log in again.", kind: ports.ErrorKindAuthLost},
		"expired sign-in": {message: "workspace routing discovery unauthorized (401)", kind: ports.ErrorKindAuthLost},
		"billing":         {message: "You exceeded your current quota, please check your plan and billing details.", kind: ports.ErrorKindBilling},
		"network":         {message: "stream disconnected before completion: error sending request for url (https://chatgpt.com/backend-api/codex/responses)", kind: ports.ErrorKindProviderNetwork},
		"overload":        {message: "unexpected status 529: overloaded_error"},
		"server error":    {message: "unexpected status 500 Internal Server Error"},
		"ordinary":        {message: "the model returned nothing"},
		"overload on net": {message: "stream disconnected before completion: 503 Service Unavailable"},
		// IMPL-087 r2 F03: the terminal HTTP status wins over a quoted usage-limit phrase.
		"overload quoting the limit": {message: "unexpected status 529: overloaded_error (You’ve hit your usage limit on a retry)"},
		// IMPL-087 r3 N04: a bare number in a limit is no HTTP status.
		"limit with a 529 in its wait":   {message: "You’ve hit your usage limit. Retry after 529 seconds.", limit: true},
		"limit with a 503 in its plan":   {message: "You’ve hit your usage limit for plan 503. Try again later.", limit: true},
		"overload by its status alone":   {message: "stream error: http 529"},
		"server error by its code alone": {message: "{\"type\":\"server_error\",\"message\":\"try again\"}"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := classify(&Error{Kind: "turn_failed"}, c.message)
			if _, got := errors.AsType[*ports.ProviderLimitError](err); got != c.limit {
				t.Fatalf("limit = %v, want %v (%v)", got, c.limit, err)
			}
			kind := ports.ErrorKind("")
			if failure, ok := errors.AsType[*ports.ProviderFailure](err); ok {
				kind = failure.Kind
			}
			if kind != c.kind {
				t.Fatalf("kind = %q, want %q", kind, c.kind)
			}
		})
	}
}
