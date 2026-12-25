package hostworker_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
)

// TestProviderLimitReachesTheReceiptAsItsCode is OQ-34 at the host: a limit the adapter recognized is an error after the
// send with the code of the limit and its reset time, never a no_send, even when the CLI ended before any answer; the
// receipt carries no text of the CLI. The code is the reason the work core reads.
func TestProviderLimitReachesTheReceiptAsItsCode(t *testing.T) {
	t.Parallel()
	reset := time.Date(2026, 11, 5, 15, 40, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		err  error
		code string
	}{
		"with a reset": {err: &ports.ProviderLimitError{ResetAt: reset, Err: safeExitDiagnostic{}}, code: "provider_limit:2026-11-05T15:40:00Z"},
		"before any answer": {
			err:  errors.Join(&ports.ProviderLimitError{Err: safeExitDiagnostic{}}, ports.ErrNotStarted, errors.New("exit status 1 stderr-secret")),
			code: "provider_limit",
		},
	} {
		l := &link{}
		worker(t, l, &cli{l: l, digest: "x", err: tc.err}).Handle(context.Background(), envelope())
		receipt := l.receipts[len(l.receipts)-1]
		if receipt.Kind != orch.ReceiptError {
			t.Fatalf("%s: receipt %s, want error", name, receipt.Kind)
		}
		var body struct {
			Code   string `json:"code"`
			NoSend bool   `json:"noSend"`
		}
		if err := json.Unmarshal(receipt.Body, &body); err != nil {
			t.Fatal(err)
		}
		if body.Code != tc.code || body.NoSend || strings.Contains(string(receipt.Body), "secret") {
			t.Fatalf("%s: receipt body %s", name, receipt.Body)
		}
		if _, limited := workbridgev1.ParseProviderLimit(body.Code); !limited || ports.ProviderLimitCode != workbridgev1.ReasonProviderLimit {
			t.Fatalf("%s: the work core does not read the code %q as the limit", name, body.Code)
		}
	}
}
