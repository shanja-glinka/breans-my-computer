package worksqlite_test

import (
	"context"
	"testing"
)

// TestTelegramToolCallsPastRetentionGoOnlyWhenTheirWriteEnded (IMPL-084 R14, D-191 item 6): an old call of a Telegram tool goes once the latest
// row of its write is a settled outcome, a write still authorized or unknown keeps every row, a fresh call stays, and a call of another tool
// is not touched.
func TestTelegramToolCallsPastRetentionGoOnlyWhenTheirWriteEnded(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openStore(t, dataDir(t))
	defer closeStore(t, store)
	const work = "work-r14"
	record := func(exec, tool, digest, outcome string, at int64) {
		t.Helper()
		if err := store.RecordToolCall(ctx, work, exec, "implementer", tool, digest, outcome, at); err != nil {
			t.Fatal(err)
		}
	}
	// An ended write: its authorization, an unknown outcome, then the owner's word.
	record("ex-1", "telegram_send", "ended", "telegram_authorized", 1_000)
	record("ex-1", "telegram_send", "ended", "telegram_unknown", 2_000)
	record("ex-1", "telegram_send", "ended", "telegram_confirmed_by_owner", 3_000)
	// A write that still waits for the owner: old, and unsettled.
	record("ex-2", "telegram_send", "waiting", "telegram_authorized", 1_000)
	record("ex-2", "telegram_send", "waiting", "telegram_unknown", 2_000)
	// A fresh receipt and an old call of another tool.
	record("ex-3", "telegram_send", "fresh", "telegram_confirmed", 500_000)
	record("ex-4", "echo_text", "other", "ok", 1_000)
	removed, err := store.PruneSettledTelegramCalls(ctx, 100_000, 100)
	if err != nil || removed != 3 {
		t.Fatalf("removed %d rows, err %v; want the three rows of the ended write", removed, err)
	}
	calls, err := store.ToolCalls(ctx, work)
	if err != nil {
		t.Fatal(err)
	}
	got := ""
	for _, c := range calls {
		got += c.ExecutionRequestID + "/" + c.Outcome + " "
	}
	const want = "ex-2/telegram_authorized ex-2/telegram_unknown ex-3/telegram_confirmed ex-4/ok "
	if got != want {
		t.Fatalf("kept calls %q, want %q", got, want)
	}
}
