package claudecli

import (
	"errors"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// TestRefusedBeforeWorkNeedsAStreamWithoutAction is the proof the host needs before it offers a refused turn to the next login (IMPL-087
// D-192 item 13): only a stream of system, text and limit lines proves nothing ran; a tool call, a tool result, an unknown line or an empty
// stream proves nothing, so the turn is never run twice.
func TestRefusedBeforeWorkNeedsAStreamWithoutAction(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		stream string
		proven bool
	}{
		{"limit before any work", `{"type":"system","subtype":"init"}
{"type":"rate_limit_event","rate_limit_info":{"status":"rejected"}}
{"type":"assistant","message":{"content":[{"type":"text","text":"limit reached"}]}}
{"type":"result","is_error":true}`, true},
		{"tool call", `{"type":"system","subtype":"init"}
{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Bash"}]}}
{"type":"result","is_error":true}`, false},
		{"tool result", `{"type":"system","subtype":"init"}
{"type":"user","message":{"content":[{"type":"tool_result"}]}}`, false},
		{"unknown line", `{"type":"system"}
{"type":"stream_event"}`, false},
		{"broken line", `{"type":"system"}
{"type":`, false},
		{"empty stream", "", false},
		{"a line that is not JSON", `{"type":"system","subtype":"init"}
installed hook ran
{"type":"result","is_error":true}`, false},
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

// TestAnOverloadAfterARejectedLimitIsNoLimit is the precedence of the newest state (IMPL-087 F03, D-192 item 3): an overload (529) that ends a
// turn after a rejected limit event is no limit, so the turn never moves to the next login on it.
func TestAnOverloadAfterARejectedLimitIsNoLimit(t *testing.T) {
	t.Parallel()
	stream := `{"type":"system","subtype":"init"}
{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":1900000000}}
{"type":"assistant","error":"overloaded","message":{"content":[{"type":"text","text":"overloaded"}]}}
{"type":"result","subtype":"error_during_execution","is_error":true}`
	_, err := Parse([]byte(stream), nil)
	if err == nil {
		t.Fatal("the failed turn succeeded")
	}
	if _, ok := errors.AsType[*ports.ProviderLimitError](err); ok {
		t.Fatalf("an overload after a rejected limit was read as the limit: %v", err)
	}
	if failure, ok := errors.AsType[*ports.ProviderFailure](err); ok {
		t.Fatalf("an overload carries the kind %q", failure.Kind)
	}
}
