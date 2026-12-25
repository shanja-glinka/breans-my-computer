package worksqlite

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

func TestProjectPortfolioJournalKeepsOnlySemanticRequestFacts(t *testing.T) {
	t.Parallel()
	state := work.State{
		Work: work.Work{OwnerID: "owner"},
		Project: &work.Project{
			Version: 12, LastChangeMs: 1800000000000, LastReviewMs: 1800000000100, Continuous: true, Delivery: "ci",
			Pages: []work.ProjectPage{
				{Numbers: []int{1, 2, 3, 4, 5, 6}, Planned: true},
				{Numbers: []int{7, 8}, Root: "inbox", Organizer: "organizer"},
			},
			Groups: []work.ProjectGroup{
				{Numbers: []int{1, 2}, Board: "verified", VerifiedBy: "independent"},
				{Numbers: []int{3, 4}, Board: "review"},
				{Numbers: []int{5}, After: []int{2}},
				{Numbers: []int{6}, Blocker: "private blocker"},
			},
		},
		Items: []work.Item{
			{ID: "inbox"},
			{ID: "organizer", ParentID: "inbox", State: work.ItemWaiting, WaitReason: work.WaitQuestion},
			{ID: "review"},
			{ID: "check", ReviewOf: "review", State: work.ItemWaiting, WaitReason: work.WaitReview},
			{ID: "independent-planning-turn", State: work.ItemDone},
		},
		Questions: []work.Question{{ID: "q", ItemID: "organizer", Text: "private question"}},
	}
	for i := range 8 {
		author := "owner"
		if i == 7 {
			author = "coordinator"
		}
		state.Project.Needs = append(state.Project.Needs, work.ProjectNeed{Origin: author, Text: "private request"})
	}
	want := workbridgev1.PayloadProjectPortfolio{
		Version: 12, LastProgressMs: 1800000000000, LastReviewMs: 1800000000100, Mode: "continuous", State: "active", Delivery: "ci",
		Requested: 8, OwnerRequests: 7, Planned: 6, Verified: 2, Blocked: 6, NeedsOwner: 4, DeliveryConfirmed: 2,
		Facts: []workbridgev1.ProjectPortfolioFact{
			{Source: "planning_page", Number: 2, Requests: 2, Blocker: "owner_question", OwnerDecision: "answer_question"},
			{Source: "delivery_group", Number: 2, Requests: 2, Blocker: "review_exhausted", OwnerDecision: "review_result"},
			{Source: "delivery_group", Number: 3, Requests: 1, Blocker: "blocked_dependency"},
			{Source: "delivery_group", Number: 4, Requests: 1, Blocker: "reported_blocker"},
		},
	}
	initial := changedPayload(work.State{}, true, state)
	if initial.ProjectPortfolio == nil || !reflect.DeepEqual(*initial.ProjectPortfolio, want) {
		t.Fatalf("the summary counted runtime items instead of requests: %+v", initial.ProjectPortfolio)
	}
	data, err := json.Marshal(initial.ProjectPortfolio)
	if err != nil || strings.Contains(string(data), "private") || strings.Contains(string(data), "organizer") || strings.Contains(string(data), "independent-planning-turn") {
		t.Fatalf("project metadata crossed its privacy boundary: %s %v", data, err)
	}
	if again := changedPayload(state, true, state); again.ProjectPortfolio != nil {
		t.Fatal("an unrelated journal event repeats the project portfolio")
	}
	answered := state
	answered.Questions = []work.Question{{ID: "q", ItemID: "organizer", AnswerMessageID: "answer"}}
	answered.Items = append([]work.Item(nil), state.Items...)
	answered.Items[1].State, answered.Items[1].WaitReason = work.ItemReady, ""
	if changed := changedPayload(state, true, answered).ProjectPortfolio; changed == nil || changed.Blocked != 4 || changed.NeedsOwner != 2 || changed.Version != 12 {
		t.Fatalf("a resolved owner question did not update its requirements: %+v", changed)
	}
	chunks, err := snapshotChunks(state)
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, chunk := range chunks {
		var p workbridgev1.Payload
		if err := json.Unmarshal(chunk, &p); err != nil {
			t.Fatal(err)
		}
		if p.ProjectPortfolio != nil {
			seen++
			if !reflect.DeepEqual(*p.ProjectPortfolio, want) {
				t.Fatalf("baseline changed the summary: %+v", p.ProjectPortfolio)
			}
		}
	}
	if seen != 1 {
		t.Fatalf("baseline summary appeared %d times", seen)
	}
}
