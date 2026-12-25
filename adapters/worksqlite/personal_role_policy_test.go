package worksqlite_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/workrole"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
)

func TestPersonalRolePolicyReadsOnlyExactOwnerFingerprintAndFailsClosedOnDatabaseError(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	owner := sampleState().Work.OwnerID
	tool := workrole.Tool{Name: "version", Purpose: "Report a version.", WhenToUse: "When asked.", Command: "printf ready"}
	fingerprint := tool.Fingerprint()
	policy := worksqlite.NewPersonalRolePolicy(dir)

	if got, err := policy.ToolDecision(ctx, owner, fingerprint); err != nil || got != worksqlite.ToolAllowed {
		t.Fatalf("missing decision = %q, %v", got, err)
	}
	if err := store.DecideTool(ctx, owner, fingerprint, false, 100); err != nil {
		t.Fatal(err)
	}
	if got, err := policy.ToolDecision(ctx, owner, fingerprint); err != nil || got != worksqlite.ToolRefused {
		t.Fatalf("matching refusal = %q, %v", got, err)
	}
	if got, err := policy.ToolDecision(ctx, "another-owner", fingerprint); err != nil || got != worksqlite.ToolAllowed {
		t.Fatalf("another owner's decision = %q, %v", got, err)
	}
	changed := tool
	changed.Command = "printf changed"
	if got, err := policy.ToolDecision(ctx, owner, changed.Fingerprint()); err != nil || got != worksqlite.ToolAllowed {
		t.Fatalf("changed fingerprint decision = %q, %v", got, err)
	}
	closeStore(t, store)

	if got, err := worksqlite.NewPersonalRolePolicy(filepath.Join(t.TempDir(), "absent")).ToolDecision(ctx, owner, fingerprint); err != nil || got != worksqlite.ToolAllowed {
		t.Fatalf("absent database default = %q, %v", got, err)
	}

	corruptDir := filepath.Join(t.TempDir(), "corrupt")
	if err := os.Mkdir(corruptDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(corruptDir, "work.db"), []byte("not sqlite"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := worksqlite.NewPersonalRolePolicy(corruptDir).ToolDecision(ctx, owner, fingerprint); err == nil || got != "" {
		t.Fatalf("corrupt database decision = %q, %v", got, err)
	}
}
