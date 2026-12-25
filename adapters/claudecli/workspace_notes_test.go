package claudecli

import (
	"slices"
	"testing"
)

// TestWorkSettingsCloseTheDirectoriesOfNotesForReadingAndWriting: the directories of the notes of works (IMPL-071 Z7) are closed for reading and
// writing in every mode of the folder, at the top and at any depth, by the name of the component, whether or not the directory exists.
func TestWorkSettingsCloseTheDirectoriesOfNotesForReadingAndWriting(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"read", "write"} {
		ws := workProfile(t, mode)
		s := sandboxOf(t, workSettings(ws, nil, testCLITmp))
		denyWrite := list(s["sandbox"].(map[string]any)["filesystem"].(map[string]any)["denyWrite"])
		perms := list(s["permissions"].(map[string]any)["deny"])
		for _, glob := range []string{".breans", ".breans/**", "**/.breans", "**/.breans/**", ".git/breans", ".git/breans/**", "**/.git/breans/**"} {
			if !slices.Contains(denyWrite, ws.Folder+"/"+glob) {
				t.Errorf("%s: the shell may write %s: %v", mode, glob, denyWrite)
			}
			for _, tool := range []string{"Read", "Edit"} {
				if !slices.Contains(perms, globRule(tool, ws.Folder, glob)) {
					t.Errorf("%s: %s may reach %s: %v", mode, tool, glob, perms)
				}
			}
		}
	}
}
