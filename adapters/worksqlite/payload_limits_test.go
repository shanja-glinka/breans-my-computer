package worksqlite

import (
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestServiceLimitsStayOutOfTheJournal (10E-0, K120): the limits of the policy are the host's own configuration; no event
// carries them, so the payload of a work with every limit set is the bytes of one without them, and a change of only a
// limit writes the row of the work but no work entity into an event.
func TestServiceLimitsStayOutOfTheJournal(t *testing.T) {
	prev, _ := legacyPair()
	plain, err := encodeChanges(changedPayload(work.State{}, false, prev))
	if err != nil {
		t.Fatal(err)
	}
	limited := prev
	limited.Work.Limits = work.Limits{
		MaxParallelPerParticipant: 1, MaxAttempts: 2, InboxTurnsPerHour: 5, ReconsiderMinMs: 30_000, ReconsiderMaxMs: 7_200_000,
		ContinuesPerItem: 11, ProviderDeferralMs: 600_000, CooperatorTurnsPerHour: 7, NoProgressTurns: 2, AmbientTurnsPerHour: 3,
		AnswerWindowMs: 900_000,
	}
	withLimits, err := encodeChanges(changedPayload(work.State{}, false, limited))
	if err != nil {
		t.Fatal(err)
	}
	if string(withLimits) != string(plain) {
		t.Fatalf("the limits reached the registration payload:\n got %s\nwant %s", withLimits, plain)
	}
	if workScalarsEqual(prev.Work, limited.Work) {
		t.Error("a change of only the new limits is not seen by the row of the work, which would not be written")
	}
	if !workPayloadEqual(prev.Work, limited.Work) {
		t.Error("a change of only the new limits is seen by the payload of the work, which would journal a work entity")
	}
	again := limited
	again.Work.Limits.AnswerWindowMs++
	if workScalarsEqual(limited.Work, again.Work) {
		t.Error("the answer window is not part of the comparison of the row")
	}
}
