package hostworker

import (
	"encoding/json"
	"testing"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

// localErrorReceipt is an error receipt of a local attempt with the code.
func localErrorReceipt(t *testing.T, code string) orch.Receipt {
	t.Helper()
	body, err := json.Marshal(failure{Code: code})
	if err != nil {
		t.Fatal(err)
	}
	return orch.Receipt{Kind: orch.ReceiptError, Seq: 1, Body: body}
}

// A local turn that ended at the limit of its login reports the reset on its terminal, so the lane pauses the work instead of failing the
// attempt (IMPL-084 D-192 §5, r6 item 1); every other error, a limit without a reset included, ends as it always did, without a reason.
func TestALocalTerminalCarriesTheResetOfAProviderLimit(t *testing.T) {
	t.Parallel()
	const execution = "ex-limit-1"
	tests := []struct {
		name  string
		code  string
		until string
	}{
		{"limit with a reset", "provider_limit:2026-12-09T15:40:00Z", "2026-12-09T15:40:00Z"},
		{"limit with a reset in another zone", "provider_limit:2026-12-09T18:40:00+03:00", "2026-12-09T15:40:00Z"},
		{"limit without a reset", "provider_limit", ""},
		{"limit with a reset that cannot be read", "provider_limit:soon", ""},
		{"another error", "executor_error", ""},
		{"timeout", "timeout", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			local := &localAttempt{receipts: []orch.Receipt{localErrorReceipt(t, tc.code)}}
			term := localTerminal(execution, local, false, nil)
			if term.EndState != workleasev1.Failed || term.ProviderLimitUntil != tc.until {
				t.Fatalf("terminal %s until %q, want %s until %q", term.EndState, term.ProviderLimitUntil, workleasev1.Failed, tc.until)
			}
			if err := term.Validate(); err != nil {
				t.Fatalf("the terminal is invalid: %v", err)
			}
		})
	}

	// The reason belongs to the last end of the turn: a limit before a result, or a result alone, leaves none.
	result := orch.Receipt{Kind: orch.ReceiptResult, Seq: 2, Body: []byte("{}")}
	local := &localAttempt{receipts: []orch.Receipt{localErrorReceipt(t, "provider_limit:2026-12-09T15:40:00Z"), result}}
	if term := localTerminal(execution, local, false, nil); term.ProviderLimitUntil != "" {
		t.Fatalf("a terminal after a later result carries the reset %q", term.ProviderLimitUntil)
	}
}
