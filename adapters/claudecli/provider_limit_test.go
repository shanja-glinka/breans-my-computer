package claudecli_test

import (
	"errors"
	"strings"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/claudecli"
)

// The lines follow the stream-json shape of the release on the host (rate_limit_event with rate_limit_info.status and
// resetsAt in seconds, .artifacts/impl067-b5/work/b4-oq34); 1793893200 is 2026-11-05T15:40:00Z.
const (
	rejected = `{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","rateLimitType":"five_hour","resetsAt":1793893200},"session_id":"s-1"}`
	allowed  = `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","rateLimitType":"five_hour","resetsAt":1793893200},"session_id":"s-1"}`
	errorEnd = `{"type":"result","subtype":"success","is_error":true,"result":"You've hit your limit · resets 3:40pm","session_id":"s-1"}`
	success  = `{"type":"result","subtype":"success","is_error":false,"result":"done","session_id":"s-1"}`
	initLine = `{"type":"system","subtype":"init","session_id":"s-1","model":"m"}`
)

// TestParseRecognizesTheLimitOfTheLogin is OQ-34: only a failure after a rejected rate_limit_event is the limit, with the
// reset of that event; the text of the result is never read for it.
func TestParseRecognizesTheLimitOfTheLogin(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		lines []string
		limit bool
		code  string
	}{
		"rejected then error":         {lines: []string{initLine, rejected, errorEnd}, limit: true, code: "provider_limit:2026-11-05T15:40:00Z"},
		"rejected then no result":     {lines: []string{initLine, rejected}, limit: true, code: "provider_limit:2026-11-05T15:40:00Z"},
		"rejected without a time":     {lines: []string{initLine, strings.Replace(rejected, `,"resetsAt":1793893200`, "", 1), errorEnd}, limit: true, code: "provider_limit"},
		"rejected with a wrong time":  {lines: []string{initLine, strings.Replace(rejected, "1793893200", "-5", 1), errorEnd}, limit: true, code: "provider_limit"},
		"allowed again then error":    {lines: []string{initLine, rejected, allowed, errorEnd}},
		"error without the event":     {lines: []string{initLine, errorEnd}},
		"the limit text alone is not": {lines: []string{initLine, strings.Replace(errorEnd, "You've hit your limit", "usage limit reached", 1)}},
	} {
		_, err := claudecli.Parse([]byte(strings.Join(tc.lines, "\n")), nil)
		if err == nil {
			t.Fatalf("%s: no failure", name)
		}
		limit, ok := errors.AsType[*ports.ProviderLimitError](err)
		if ok != tc.limit {
			t.Fatalf("%s: limit = %v (%v), want %v", name, ok, err, tc.limit)
		}
		if ok && limit.Code() != tc.code {
			t.Fatalf("%s: code = %q, want %q", name, limit.Code(), tc.code)
		}
		var safe interface{ Safe() string }
		if !errors.As(err, &safe) || !strings.HasPrefix(safe.Safe(), "claude_") {
			t.Fatalf("%s: the safe class of the CLI is lost: %v", name, err)
		}
	}
	if res, err := claudecli.Parse([]byte(strings.Join([]string{initLine, rejected, success}, "\n")), nil); err != nil || res.RawText != "done" {
		t.Fatalf("a turn that still succeeded: %+v %v", res, err)
	}
}
