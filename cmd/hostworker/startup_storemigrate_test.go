package main

import (
	"context"
	"slices"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// The login store migration runs after the vault import and before the holds are released
// (IMPL-059 B2b N6), and only once the contract is verified and the stops are proven.
func TestStartupMigratesTheLoginStoreAfterTheVaultImportAndBeforeRelease(t *testing.T) {
	t.Parallel()
	var ran []string
	mark := func(name string) func(context.Context) { return func(context.Context) { ran = append(ran, name) } }
	stage := startupStage{
		Verify:       launcherVerifier(contractLauncher(t, "breans-login-store-v3"), true),
		Prove:        func(context.Context) error { ran = append(ran, "prove"); return nil },
		Retire:       func(context.Context) []string { ran = append(ran, "retire"); return nil },
		Migrate:      mark("import"),
		StoreMigrate: mark("store-migrate"),
		Release:      mark("release"),
	}
	if err := stage.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if want := []string{"prove", "retire", "import", "store-migrate", "release"}; !slices.Equal(ran, want) {
		t.Fatalf("steps %v, want %v", ran, want)
	}
}

func TestStartupDoesNotMigrateTheLoginStoreWhenTheContractIsRefused(t *testing.T) {
	t.Parallel()
	called := false
	stage := startupStage{
		Verify:       launcherVerifier(contractLauncher(t, "breans-login-store-v2"), true),
		StoreMigrate: func(context.Context) { called = true },
	}
	if err := stage.run(context.Background()); err == nil || called {
		t.Fatalf("a v2 launcher must refuse the start before the migration (err=%v called=%v)", err, called)
	}
}

func TestCodexCredentialFilesNameOnlyTheCodexLoginFile(t *testing.T) {
	t.Parallel()
	principals := []ports.PrincipalInfo{
		{ID: "h-claude", Provider: "claude", AuthMode: "cli_login"},
		{ID: "h-codex", Provider: "codex", AuthMode: "cli_login"},
		{ID: "h-own", Provider: "codex", AuthMode: "api_key"},
	}
	got := codexCredentialFiles(principals, map[string][]string{"h-codex": {"auth.json", "config.toml"}, "h-claude": {".credentials.json"}})
	if len(got) != 1 || got["h-codex"] != "auth.json" {
		t.Fatalf("credential files %v", got)
	}
	if ids := codexPrincipals(principals); !slices.Equal(ids, []string{"h-codex"}) {
		t.Fatalf("codex principals %v", ids)
	}
}
