package agentlauncher

import "testing"

// TestProfileCLIFolderNamesTheFolderOfThePrincipalsCLI: a Codex principal's profile record belongs to .codex, and a Claude principal's
// (or any other) to .claude.
func TestProfileCLIFolderNamesTheFolderOfThePrincipalsCLI(t *testing.T) {
	t.Parallel()
	for principal, want := range map[string]string{"viena-codex": ".codex", "viena-claude": ".claude", "other": ".claude"} {
		if got := profileCLIFolder(principal); got != want {
			t.Fatalf("profileCLIFolder(%q) = %q, want %q", principal, got, want)
		}
	}
}
