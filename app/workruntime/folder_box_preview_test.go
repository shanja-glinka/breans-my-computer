package workruntime

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

type fakePreviewer struct {
	entries  []workstate.BoxEntry
	total    int
	terminal string
	err      error
}

func (f fakePreviewer) Preview(context.Context, string) ([]workstate.BoxEntry, int, error) {
	return f.entries, f.total, f.err
}

func (f fakePreviewer) TerminalState(context.Context, string) (string, error) {
	return f.terminal, f.err
}

// TestABoxRequestIsAnsweredWithNamesInsideTheCopy (IMPL-071, D-143): the entries keep their order and sizes, a name the contract would refuse is
// made showable, and the answer passes the validation of the wire.
func TestABoxRequestIsAnsweredWithNamesInsideTheCopy(t *testing.T) {
	uc := (&FolderRequests{}).WithBoxPreview(fakePreviewer{
		entries:  []workstate.BoxEntry{{Name: "node_modules", Bytes: 7, Dir: true, Ignored: true}, {Name: "a\nb/c", Bytes: -4}, {Name: strings.Repeat("x", 600)}},
		total:    40,
		terminal: workbridgev1.BoxTerminalStarting,
	})
	ans := uc.serve(context.Background(), workstate.FolderRequest{ID: "r", WorkID: "w", Kind: workbridgev1.FolderKindBox})
	if ans.Outcome != workstate.FolderOK || ans.Box == nil || ans.Box.Total != 40 || ans.Box.Terminal != workbridgev1.BoxTerminalStarting || len(ans.Box.Entries) != 3 {
		t.Fatalf("answer: %+v", ans)
	}
	if e := ans.Box.Entries[1]; e.Name != "a?b_c" || e.Bytes != 0 {
		t.Fatalf("a name the contract refuses: %+v", e)
	}
	wire := workbridgev1.FolderAnswer{ID: "r", WorkID: "w", Outcome: "ok", Box: &workbridgev1.FolderBoxPreview{Total: ans.Box.Total, Terminal: ans.Box.Terminal}}
	for _, e := range ans.Box.Entries {
		wire.Box.Entries = append(wire.Box.Entries, workbridgev1.FolderBoxEntry{Name: e.Name, Bytes: e.Bytes, Dir: e.Dir, Ignored: e.Ignored})
	}
	if !workbridgev1.ValidFolderAnswer(wire) {
		t.Fatalf("the answer does not fit the contract: %+v", wire)
	}
}

// TestABoxRequestWithoutTheScenarioOrWithAFailureIsRefusedWithAWord: nothing to ask is failed, and so is an error of the disk.
func TestABoxRequestWithoutTheScenarioOrWithAFailureIsRefusedWithAWord(t *testing.T) {
	for name, uc := range map[string]*FolderRequests{
		"no scenario": {},
		"a failure":   (&FolderRequests{}).WithBoxPreview(fakePreviewer{err: errors.New("/secret/path exploded")}),
	} {
		ans := uc.serve(context.Background(), workstate.FolderRequest{ID: "r", WorkID: "w", Kind: workbridgev1.FolderKindBox})
		if ans.Outcome != workstate.FolderRefused || ans.Reason != workbridgev1.FolderReasonFailed || ans.Box != nil {
			t.Errorf("%s: %+v", name, ans)
		}
	}
}
