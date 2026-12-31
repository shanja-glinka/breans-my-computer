package hostworker

import (
	"slices"
	"testing"
)

type countedStandIns struct {
	noted []string
	swept int
}

func (c *countedStandIns) Note(protected []string) { c.noted = append(c.noted, protected...) }
func (c *countedStandIns) Sweep() int              { c.swept++; return 1 }

// Turns that share a folder share its stand-ins: taking one away under a running sandbox would open what it closes, so the last turn
// cleans up. What each of them closes is noted.
func TestTheLastTurnOfAFolderTakesTheStandInsAway(t *testing.T) {
	t.Parallel()
	f := newWorkFixture(t)
	var looked []*countedStandIns
	f.w.cfg.StandIns = func(string) StandIns {
		looked = append(looked, &countedStandIns{})
		return looked[len(looked)-1]
	}
	first, second := f.w.watchStandIns(t.Context(), f.folder, []string{"a"}), f.w.watchStandIns(t.Context(), f.folder, []string{"b"})
	other := f.w.watchStandIns(t.Context(), f.home, nil)
	first()
	if len(looked) != 2 || looked[0].swept != 0 || !slices.Equal(looked[0].noted, []string{"a", "b"}) {
		t.Fatalf("while a turn still runs: %d folders, the first %+v", len(looked), looked[0])
	}
	second()
	if looked[0].swept != 1 || looked[1].swept != 0 {
		t.Fatalf("after the last turn: %+v, the other folder %+v", looked[0], looked[1])
	}
	other()
	f.w.watchStandIns(t.Context(), f.folder, nil)()
	if len(looked) != 3 || looked[1].swept != 1 || looked[2].swept != 1 {
		t.Fatalf("a later turn: %d folders", len(looked))
	}
	f.w.cfg.StandIns = nil
	f.w.watchStandIns(t.Context(), f.folder, nil)()
}
