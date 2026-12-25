package codexcli_test

import (
	"errors"
	"strings"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/codexcli"
)

// TestParseRecognizesTheUsageLimit is OQ-34: a failed turn whose message is the usage limit of Codex (the messages of the
// release on the host, .artifacts/impl067-b5/work/b4-oq34) is the limit of the login without a reset time; any other
// failure stays the failure of the CLI.
func TestParseRecognizesTheUsageLimit(t *testing.T) {
	t.Parallel()
	started := `{"type":"thread.started","thread_id":"t-1"}` + "\n" + `{"type":"turn.started"}` + "\n"
	for name, tc := range map[string]struct {
		out   string
		limit bool
	}{
		"turn.failed, typographic apostrophe": {out: started + `{"type":"turn.failed","error":{"message":"You’ve hit your usage limit. Upgrade to Pro (https://chatgpt.com/explore/pro), visit https://chatgpt.com/settings/usage to purchase more credits or try again at 3:40 PM."}}`, limit: true},
		"turn.failed, plain apostrophe":       {out: started + `{"type":"turn.failed","error":{"message":"You've hit your usage limit."}}`, limit: true},
		"stream ends after the notice":        {out: started + `{"type":"error","message":"You’ve hit your usage limit. Try again at 3:40 PM."}`, limit: true},
		"another failure":                     {out: started + `{"type":"turn.failed","error":{"message":"stream disconnected before completion"}}`},
		"incomplete stream":                   {out: started},
	} {
		_, err := codexcli.Parse([]byte(tc.out), nil)
		if err == nil {
			t.Fatalf("%s: no failure", name)
		}
		limit, ok := errors.AsType[*ports.ProviderLimitError](err)
		if ok != tc.limit {
			t.Fatalf("%s: limit = %v (%v), want %v", name, ok, err, tc.limit)
		}
		if ok && limit.Code() != "provider_limit" {
			t.Fatalf("%s: code = %q, want provider_limit without a time", name, limit.Code())
		}
		var safe interface{ Safe() string }
		if !errors.As(err, &safe) || !strings.HasPrefix(safe.Safe(), "codex_") {
			t.Fatalf("%s: the safe class of the CLI is lost: %v", name, err)
		}
	}
}
