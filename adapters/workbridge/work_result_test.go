package workbridge

import (
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// TestTheChangesOfAResultAlwaysFitOneAnswer: markup grows six times in JSON, and the answer that does not fit would be no answer at all.
func TestTheChangesOfAResultAlwaysFitOneAnswer(t *testing.T) {
	c := workstate.ResultChanges{Version: strings.Repeat("0", 32), Total: 200}
	for i := range 200 {
		f := workstate.ResultFile{Path: strings.Repeat("d/", 200) + string(rune('a'+i%26)), Kind: workstate.ResultFileAdded}
		if i < 4 {
			f.Patch = strings.Repeat("+<p>&</p>\n", 2000)
		}
		c.Files = append(c.Files, f)
	}
	out := wireResult(c)
	ans := workbridgev1.FolderAnswer{ID: "q", WorkID: "w", Outcome: workbridgev1.FolderOutcomeOK, Result: out}
	if !workbridgev1.ValidFolderAnswer(ans) {
		t.Fatal("the answer does not fit the contract")
	}
	if len(out.Files) != 200 || out.Files[3].Patch != "" || !out.Files[3].Truncated {
		t.Fatalf("%d files, the last diff kept: %v", len(out.Files), out.Files[3].Patch != "")
	}
}
