package worksqlite

import (
	"fmt"
	"slices"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestTheJournalCarriesWhetherAFailedTaskMayStartAgain (IMPL-119): Core shows the button of a failed task by the answer of the core in the journal,
// so the answer must be the one RetryItem gives at the same revision. Each case changes something else of the work and leaves the task as it is.
func TestTheJournalCarriesWhetherAFailedTaskMayStartAgain(t *testing.T) {
	failed := func(set func(*work.Item)) work.State {
		it := work.Item{ID: "f", WorkID: "w", AssigneeID: "bob", State: work.ItemFailed, FailureReason: "memory_limit", Revision: 4, Generation: 1}
		set(&it)
		return work.State{
			Work:     work.Work{ID: "w", OwnerID: "owner", RepresentativeID: "bob", ConfigRevision: "r1", Participants: []work.Participant{{ID: "bob"}}, Limits: work.Limits{MaxAttempts: 3, MaxParallelPerParticipant: 1}},
			NextSeq:  50,
			Items:    []work.Item{{ID: "x", State: work.ItemSubmitted, Revision: 1}, {ID: "b", State: work.ItemWaiting, WaitReason: work.WaitDependency, Revision: 1}, it},
			Attempts: []work.Attempt{{ID: "a", ItemID: "f", Generation: 1, ParticipantID: "bob", Outcome: work.OutcomeFailed, FailureReason: "memory_limit"}},
		}
	}
	part := func(it *work.Item) { it.ParentID, it.AuthorID = "b", "bob" }
	inProject := func() work.State {
		s := failed(part)
		s.Project = &work.Project{Version: 1, Groups: []work.ProjectGroup{{Board: "b", Blocker: "failed memory_limit"}}}
		return s
	}
	for _, tc := range []struct {
		name   string
		before work.State
		change func(*work.State)
		may    bool
	}{
		{"the project is paused", inProject(), func(s *work.State) { s.Project = &work.Project{Version: 2, Paused: true, Groups: s.Project.Groups} }, false},
		{"the board was replaced", inProject(), func(s *work.State) {
			s.Project = &work.Project{Version: 2, Groups: []work.ProjectGroup{{Board: "b2", Previous: []string{"b"}}}}
		}, false},
		{"another review is open", failed(func(it *work.Item) { it.ReviewOf = "x" }), func(s *work.State) {
			s.Items = append(s.Items, work.Item{ID: "r2", ReviewOf: "x", State: work.ItemReady, Revision: 1})
		}, false},
		{"the task of the fix waits for as much as it may", failed(func(it *work.Item) { it.ParentID, it.FixOf = "x", "x" }), func(s *work.State) {
			for i := range work.MaxDependsOn {
				s.Items[0].DependsOn = append(s.Items[0].DependsOn, fmt.Sprintf("d%d", i))
			}
		}, false},
		{"the task above was stopped", failed(part), func(s *work.State) { s.Items[1].State = work.ItemStopped }, false},
		{"the outcome became known", func() work.State {
			s := failed(part)
			s.Attempts[0].Outcome = work.OutcomeUnknownEffect
			return s
		}(), func(s *work.State) { s.Attempts[0].Outcome = work.OutcomeFailed }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			next := tc.before
			next.Items, next.Attempts = slices.Clone(next.Items), slices.Clone(next.Attempts)
			tc.change(&next)
			_, _, _, refusal := next.RetryItem(work.RetryItemInput{CommandRef: "c", Origin: threadcore.OriginHuman, ItemID: "f", ExpectedRevision: 4, ActorID: "owner"})
			if (refusal == nil) != tc.may {
				t.Fatalf("the core answers %v", refusal)
			}
			p := changedPayload(tc.before, true, next)
			i := slices.IndexFunc(p.Items, func(it itemPayload) bool { return it.ID == "f" })
			if i < 0 || p.Items[i].Revision != 4 || p.Items[i].Retryable == nil || *p.Items[i].Retryable != tc.may {
				t.Fatalf("the journal carries %+v", p.Items)
			}
		})
	}
	stopped := failed(part)
	stopped.StoppedSeq = 49
	if p := changedPayload(failed(part), true, stopped); len(p.Items) != 0 {
		t.Fatalf("the stop of the work repeats its tasks: %+v", p.Items)
	}
	if p := itemIn(stopped, 2, false); p.Retryable == nil || *p.Retryable {
		t.Fatalf("a snapshot of a stopped work: %+v", p)
	}
}
