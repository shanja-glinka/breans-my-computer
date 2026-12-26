package hostworker

import (
	"encoding/json"
	"errors"
	"testing"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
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

// TestOnlyAnIdleWorkTurnCarriesTheProofOfItsLimit (IMPL-129): the work core goes on by itself after a limit only with the proof of the adapter that the
// turn did nothing; a chat turn, a turn of the local lane, a turn without the proof and another failure keep their code.
func TestOnlyAnIdleWorkTurnCarriesTheProofOfItsLimit(t *testing.T) {
	t.Parallel()
	const limit = "provider_limit:2026-12-09T15:40:00Z"
	work := ports.Envelope{Authority: &orch.ProviderAuthority{Origin: orch.OriginCoreWork.Scope()}}
	chat := ports.Envelope{Authority: &orch.ProviderAuthority{Origin: "messenger"}}
	refused := errors.Join(&ports.ProviderLimitError{}, ports.ErrRefusedBeforeWork)
	for name, tc := range map[string]struct {
		a    *attempt
		code string
		err  error
		want string
	}{
		"an idle Work turn":          {a: &attempt{env: work}, code: limit, err: refused, want: limit + ":idle"},
		"no proof":                   {a: &attempt{env: work}, code: limit, err: &ports.ProviderLimitError{}, want: limit},
		"a chat turn":                {a: &attempt{env: chat}, code: limit, err: refused, want: limit},
		"a turn of the local lane":   {a: &attempt{env: work, local: &localAttempt{}}, code: limit, err: refused, want: limit},
		"a sign-in that was refused": {a: &attempt{env: work}, code: "provider_logins_exhausted:needs_login", err: refused, want: "provider_logins_exhausted:needs_login"},
	} {
		if got := tc.a.limitCode(tc.code, tc.err); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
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
