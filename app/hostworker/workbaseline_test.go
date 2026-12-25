package hostworker

import (
	"slices"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
)

// journalsStub is a reader of CLI journals that finds nothing; only its presence matters to the announcement.
type journalsStub struct{ ports.SessionJournals }

// TestTheExperimentalBaselinesWithholdTheHandoffAndTheSession (IMPL-072 P9, HOST_WORK_EXPERIMENT_BASELINE): by default a live core announces the handoff and
// the session of a task; without journals (B1) only the handoff; withholding the handoff (B0) neither.
func TestTheExperimentalBaselinesWithholdTheHandoffAndTheSession(t *testing.T) {
	for name, tc := range map[string]struct {
		journals          ports.SessionJournals
		withhold          bool
		handoff, sessions bool
	}{
		"default":         {journalsStub{}, false, true, true},
		"no-task-session": {nil, false, true, false},
		"no-handoff":      {nil, true, false, false},
		// the handoff is withheld even when the host could read journals: B0 withholds both markers
		"no-handoff with journals": {journalsStub{}, true, false, false},
	} {
		w := &Worker{}
		w.cfg.TaskJournals, w.cfg.WithholdHandoff = tc.journals, tc.withhold
		w.cfg.WorkCore = func() WorkCoreState { return WorkCoreState{Enabled: true, Live: true} }
		// the inherited features are rebuilt: a marker of the inventory does not outlive the baseline
		got := w.withWorkCore([]string{workbridgev1.CapabilityWorkHandoffV1, workbridgev1.CapabilityWorkTaskSessionV1, workbridgev1.CapabilityWorkSessionSettingsV1})
		if h := slices.Contains(got, workbridgev1.CapabilityWorkHandoffV1); h != tc.handoff {
			t.Fatalf("%s: handoff announced %v, want %v (%v)", name, h, tc.handoff, got)
		}
		if s := slices.Contains(got, workbridgev1.CapabilityWorkTaskSessionV1); s != tc.sessions {
			t.Fatalf("%s: session announced %v, want %v (%v)", name, s, tc.sessions, got)
		}
		// The memory of a task (IMPL-072, D-148) goes with the session it bounds.
		if m := slices.Contains(got, workbridgev1.CapabilityWorkSessionSettingsV1); m != tc.sessions {
			t.Fatalf("%s: session settings announced %v, want %v (%v)", name, m, tc.sessions, got)
		}
		if !slices.Contains(got, workbridgev1.CapabilityWorkDecisionsV1) || !slices.Contains(got, workbridgev1.CapabilityWorkCore) {
			t.Fatalf("%s: the rest of the announcement changed: %v", name, got)
		}
	}
}
