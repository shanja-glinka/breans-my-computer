package hostjournal_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/telemetry"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostjournal"
)

func TestRestartRetainsPendingReceiptsAndExecutionFence(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	j, err := hostjournal.New(root)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := j.Begin(ctx, "attempt", 7); !ok || err != nil {
		t.Fatalf("begin %v %v", ok, err)
	}
	if err = j.Dispatch(ctx, "attempt", 7); err != nil {
		t.Fatal(err)
	}
	usage := orch.Receipt{AttemptID: "attempt", Fence: 7, Kind: orch.ReceiptUsage, Seq: 1, Body: []byte(`{"complete":true}`)}
	result := orch.Receipt{AttemptID: "attempt", Fence: 7, Kind: orch.ReceiptResult, Seq: 2, Body: []byte(`{"output":"private"}`)}
	for _, r := range []orch.Receipt{usage, result} {
		if err = j.Put(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	if err = j.Close(); err != nil {
		t.Fatal(err)
	}
	j, err = hostjournal.New(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := j.Close(); err != nil {
			t.Errorf("close journal: %v", err)
		}
	})
	if err = j.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	pending, err := j.Pending(ctx)
	if err != nil || len(pending) != 2 || pending[0].Kind != orch.ReceiptUsage || pending[1].Kind != orch.ReceiptResult {
		t.Fatalf("pending %+v %v", pending, err)
	}
	if ok, err := j.Begin(ctx, "attempt", 7); ok || err != nil {
		t.Fatalf("rerun %v %v", ok, err)
	}
	for _, r := range pending {
		if err = j.Ack(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	pending, err = j.Pending(ctx)
	if err != nil || len(pending) != 0 {
		t.Fatalf("acked %+v %v", pending, err)
	}
	// The accepted payload is erased but its durable identity still rejects reruns.
	if err = j.Put(ctx, result); err != nil {
		t.Fatal(err)
	}
	conflict := result
	conflict.Body = []byte(`{"output":"different"}`)
	if err = j.Put(ctx, conflict); !errors.Is(err, orch.ErrIdempotencyConflict) {
		t.Fatalf("conflicting retry %v", err)
	}
	files, _ := os.ReadDir(root)
	for _, f := range files {
		if filepath.Ext(f.Name()) == ".json" {
			raw, _ := os.ReadFile(filepath.Join(root, f.Name()))
			if strings.Contains(string(raw), "private") {
				t.Fatal("accepted content retained")
			}
			info, _ := f.Info()
			if info.Mode().Perm() != 0o600 {
				t.Fatalf("permissions %v", info.Mode())
			}
		}
	}
}

func TestRecoveryDistinguishesUnsentFromPossibleSend(t *testing.T) {
	for _, dispatch := range []bool{false, true} {
		t.Run(map[bool]string{false: "preparation", true: "dispatch"}[dispatch], func(t *testing.T) {
			ctx := context.Background()
			root := t.TempDir()
			j, err := hostjournal.New(root)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = j.Begin(ctx, "a", 3); err != nil {
				t.Fatal(err)
			}
			if dispatch {
				if err = j.Dispatch(ctx, "a", 3); err != nil {
					t.Fatal(err)
				}
			}
			if err := j.Close(); err != nil {
				t.Fatal(err)
			}
			j, err = hostjournal.New(root)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := j.Close(); err != nil {
					t.Errorf("close journal: %v", err)
				}
			})
			for range 2 {
				if err = j.Recover(ctx); err != nil {
					t.Fatal(err)
				}
			}
			pending, err := j.Pending(ctx)
			expected := orch.ReceiptNoSend
			if dispatch {
				expected = orch.ReceiptError
			}
			if err != nil || len(pending) != 1 || pending[0].Kind != expected {
				t.Fatalf("pending %+v %v", pending, err)
			}
		})
	}
}

func TestJournalExclusiveOwnerAndCorruptionFailClosed(t *testing.T) {
	root := t.TempDir()
	j, err := hostjournal.New(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := j.Close(); err != nil {
			t.Errorf("close journal: %v", err)
		}
	})
	if other, err := hostjournal.New(root); err == nil {
		if err := other.Close(); err != nil {
			t.Fatal(err)
		}
		t.Fatal("two owners")
	}
	if err = os.WriteFile(filepath.Join(root, "invalid.json"), []byte("broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err = j.Recover(context.Background()); err == nil {
		t.Fatal("corrupt journal accepted")
	}
}

func TestJournalRejectsLockOutsideItsDirectory(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside")
	content := []byte("must remain untouched")
	if err := os.WriteFile(outside, content, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, ".lock")); err != nil {
		t.Fatal(err)
	}
	j, err := hostjournal.New(root)
	if err == nil {
		if err := j.Close(); err != nil {
			t.Fatal(err)
		}
		t.Fatal("journal followed an outside lock symlink")
	}
	got, err := os.ReadFile(outside)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(content) {
		t.Fatalf("outside file changed: %q", got)
	}
}

// The parent given when an attempt begins is kept with its record across a restart and names the receipt Recover adds; a
// malformed parent leaves the attempt without one (IMPL-083 F20).
func TestRecoverNamesTheParentOfTheAttempt(t *testing.T) {
	const parent = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	cases := []struct{ name, parent, want string }{
		{name: "valid", parent: parent, want: parent},
		{name: "malformed", parent: "not a traceparent", want: ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			ctxTraced := telemetry.ContextFromTraceparent(ctx, c.parent)
			root := t.TempDir()
			j, err := hostjournal.New(root)
			if err != nil {
				t.Fatal(err)
			}
			if ok, err := j.Begin(ctxTraced, "attempt", 7); !ok || err != nil {
				t.Fatalf("begin %v %v", ok, err)
			}
			if err = j.Dispatch(ctx, "attempt", 7); err != nil {
				t.Fatal(err)
			}
			if err = j.Close(); err != nil {
				t.Fatal(err)
			}
			j, err = hostjournal.New(root)
			if err != nil {
				t.Fatal(err)
			}
			if err = j.Recover(ctx); err != nil {
				t.Fatal(err)
			}
			pending, err := j.Pending(ctx)
			if err != nil || len(pending) != 1 || pending[0].Kind != orch.ReceiptError {
				t.Fatalf("pending %+v %v", pending, err)
			}
			if pending[0].Trace != c.want {
				t.Fatalf("interrupted receipt names %q, want %q", pending[0].Trace, c.want)
			}
			if err = j.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
