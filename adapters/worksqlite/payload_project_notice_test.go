package worksqlite

import (
	"encoding/json"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestJournalClassifiesOnlyRoutineProjectReviews preserves ordinary result
// payloads, even when evidence uses the same word outside an accepted review.
func TestJournalClassifiesOnlyRoutineProjectReviews(t *testing.T) {
	for _, tc := range []struct {
		name, cause, author, serviceAction string
		evidence                           []string
		want                               bool
	}{
		{name: "progress", cause: "progress", author: "lead", evidence: []string{"routine"}, want: true},
		{name: "periodic", cause: "periodic", author: "lead", evidence: []string{"routine"}, want: true},
		{name: "legacy", author: "lead", evidence: []string{"routine"}},
		{name: "ordinary", cause: "periodic", author: "lead", evidence: []string{"report"}},
		{name: "pivot", cause: "periodic", author: "lead", evidence: []string{"pivot", "reason", "goal"}},
		{name: "initiative", cause: "periodic", author: "lead", evidence: []string{"initiative", "reason", "goal"}},
		{name: "blocked", cause: "blocker", author: "lead", evidence: []string{"routine"}},
		{name: "direct", cause: "direct", author: "lead", evidence: []string{"routine"}},
		{name: "final", cause: "final", author: "lead", evidence: []string{"routine"}},
		{name: "owner", cause: "owner:status", author: "lead", evidence: []string{"routine"}},
		{name: "internal", cause: "progress", author: "worker", evidence: []string{"routine"}},
		{name: "stale", cause: "progress", author: "lead", serviceAction: "project_stale", evidence: []string{"routine"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := work.State{Work: work.Work{RepresentativeID: "lead"}}
			if tc.cause != "" {
				s.Project = &work.Project{Reviews: []work.ProjectReview{{ItemID: "review", Cause: tc.cause}}}
			}
			attempt := work.Attempt{ID: "attempt", ItemID: "review", Result: &work.Result{
				ItemID: "review", AttemptID: "attempt", SubmittedBy: tc.author, Text: "Details", Evidence: tc.evidence, ServiceAction: tc.serviceAction,
			}}
			raw, err := json.Marshal(journalResult(s, attempt))
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(raw, &fields); err != nil {
				t.Fatal(err)
			}
			flag, marked := fields["routineProjectUpdate"]
			if marked != tc.want || marked && string(flag) != "true" {
				t.Fatalf("routineProjectUpdate = %s present=%t, want present=%t", flag, marked, tc.want)
			}
		})
	}
}
