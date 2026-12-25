package workbridge

import (
	"maps"
	"slices"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

var _ workstate.PushStallReporter = (*Bridge)(nil)

// ReportPushStall implements [workstate.PushStallReporter].
func (b *Bridge) ReportPushStall(s workstate.PushStall) {
	b.stallMu.Lock()
	defer b.stallMu.Unlock()
	if b.stalls == nil {
		b.stalls = map[string]workstate.PushStall{}
	}
	b.stalls[s.WorkID] = s
}

// ClearPushStall implements [workstate.PushStallReporter].
func (b *Bridge) ClearPushStall(workID string) {
	b.stallMu.Lock()
	defer b.stallMu.Unlock()
	delete(b.stalls, workID)
}

// reportedStalls returns the stalls a command poll carries, none once Core refused the report: all of them, or, while there are more
// than one poll takes, the next [workbridgev1.MaxStalledWorks] in the order of the works, so every one is told in its turn. A record
// the contract does not carry is left out by itself, because Core refuses a whole poll for it.
func (b *Bridge) reportedStalls() []workbridgev1.WorkStall {
	if b.stallReportOff.Load() {
		return nil
	}
	b.stallMu.Lock()
	defer b.stallMu.Unlock()
	works := slices.Sorted(maps.Keys(b.stalls))
	if len(works) > workbridgev1.MaxStalledWorks {
		next, found := slices.BinarySearch(works, b.stallLast)
		if found {
			next++
		}
		works = slices.Concat(works[next:], works[:next])
	}
	var out []workbridgev1.WorkStall
	for _, id := range works {
		s := b.stalls[id]
		one := workbridgev1.WorkStall{WorkID: s.WorkID, Events: s.Events, FirstSeq: s.FirstSeq, Since: s.Since.UTC().Format(time.RFC3339Nano), Code: s.Code}
		if !workbridgev1.ValidStalled([]workbridgev1.WorkStall{one}) {
			continue
		}
		out = append(out, one)
		b.stallLast = id
		if len(out) == workbridgev1.MaxStalledWorks {
			break
		}
	}
	return out
}
