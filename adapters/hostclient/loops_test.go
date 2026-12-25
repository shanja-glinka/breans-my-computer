package hostclient_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostclient"
)

type loopReceiptTransport string

func (r loopReceiptTransport) Post(_ context.Context, _, _ string, _, out any) error {
	return json.Unmarshal([]byte(r), out)
}

func TestLoopClientChecksHelperReplyAgainstOriginalRequest(t *testing.T) {
	const applied = `{"status":"applied","text":"ready","helperTextLimitBytes":20,"helperTaskId":"helper","helperStatus":"completed","summary":"ready"}`
	untagged := `{"status":"applied","text":"` + strings.Repeat("x", loopv1.ComputerResultMaxBytes+1) + `"}`
	largeRefusal := `{"status":"refused","text":"` + strings.Repeat("界", loopv1.ComputerResultMaxBytes/3+1) + `"}`
	refusalWithRemarks := `{"status":"refused","text":"no","remarks":["` + strings.Repeat("x", loopv1.ComputerResultMaxBytes) + `"]}`
	for _, tt := range []struct {
		name  string
		tool  string
		limit int
		reply string
		ok    bool
	}{
		{"missing helper fields", loopv1.ToolComputerTask, 8192, untagged, false},
		{"missing helper fields within limit", loopv1.ToolComputerTask, 5, `{"status":"applied","text":"ready"}`, false},
		{"missing helper identity", loopv1.ToolComputerTask, 5, `{"status":"applied","text":"ready","helperTextLimitBytes":20}`, false},
		{"inflated response limit", loopv1.ToolComputerTask, 4, applied, false},
		{"no frozen request limit", loopv1.ToolComputerTask, 0, applied, false},
		{"valid helper", loopv1.ToolComputerTask, 5, applied, true},
		{"applied exceeds the Chat rune limit", loopv1.ToolComputerTask, 2, `{"status":"applied","text":"ёжx","helperTextLimitBytes":8,"helperTaskId":"helper","helperStatus":"completed","summary":"ёжx"}`, false},
		{"refused helper", loopv1.ToolComputerTask, 14, `{"status":"refused","text":"access revoked"}`, true},
		{"refusal exceeds bytes", loopv1.ToolComputerTask, 8192, largeRefusal, false},
		{"refusal exceeds runes", loopv1.ToolComputerTask, 2, `{"status":"refused","text":"ёжx"}`, false},
		{"refusal includes appended remarks", loopv1.ToolComputerTask, 8192, refusalWithRemarks, false},
		{"ordinary action", loopv1.ToolSay, 0, untagged, true},
		{"ordinary refusal may carry remarks", loopv1.ToolSay, 0, refusalWithRemarks, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client := hostclient.New(loopReceiptTransport(tt.reply), "host").Loops()
			request := loopv1.ActRequest{Tool: tt.tool}
			if tt.limit > 0 {
				err := request.BindHelperTextLimits(loopv1.Manifest{
					ToolProfile: loopv1.ToolProfileComputer, HelperTextLimitRunes: tt.limit,
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			reply, err := client.Act(t.Context(), request)
			if (err == nil) != tt.ok || (!tt.ok && reply.Text != "") {
				t.Fatalf("Act returned %d bytes, err=%v, want accepted=%v", len(reply.Text), err, tt.ok)
			}
		})
	}
}
