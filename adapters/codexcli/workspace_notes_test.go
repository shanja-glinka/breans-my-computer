package codexcli

import (
	"strings"
	"testing"
)

// TestWorkspaceSettingsCloseTheDirectoriesOfNotes: the directories of the notes of works (IMPL-071 Z7) are denied for reading and writing in
// read mode and in write mode, at the top of the folder and at any depth.
func TestWorkspaceSettingsCloseTheDirectoriesOfNotes(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"read", "write"} {
		got := joined(workspaceSettings(workProfile(t, mode), nil))
		for _, want := range []string{`".breans"="deny"`, `".breans/**"="deny"`, `"**/.breans/**"="deny"`, `".git/breans"="deny"`, `"**/.git/breans/**"="deny"`} {
			if !strings.Contains(got, want) {
				t.Errorf("%s: missing %s in %s", mode, want, got)
			}
		}
	}
}
