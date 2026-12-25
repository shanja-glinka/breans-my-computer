package worksqlite_test

import (
	"strconv"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// A question to the person asked out of the inbox moves to an assignment of the owner and settles the inbox in the same command. The journal takes
// events in the order of their numbers alone: the question used to be put first, and the store refused the whole turn (IMPL-119).
func TestAQuestionAskedOutOfTheInboxIsKept(t *testing.T) {
	ctx := t.Context()
	store := openStore(t, dataDir(t))
	defer closeStore(t, store)
	commands := 0
	do := func(op func(ref string, s work.State) (work.State, []work.Event, []work.Outgoing, error)) work.State {
		t.Helper()
		commands++
		ref := "cmd-" + strconv.Itoa(commands)
		if _, _, err := store.Apply(ctx, "w", ref, ref, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) { return op(ref, s) }); err != nil {
			t.Fatalf("command %d: %v", commands, err)
		}
		s, err := store.Load(ctx, "w")
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	says := func(id string, followup bool) {
		t.Helper()
		to := "alice"
		if followup {
			to = ""
		}
		do(func(ref string, s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return s.AcceptMessage(work.AcceptMessageInput{CommandRef: ref, Origin: threadcore.OriginHuman, ItemID: "item-" + id, MessageID: id, AuthorID: "owner", Text: "words of " + id, AddressedTo: to, CoordinateOwnerFollowup: followup})
		})
	}
	runs := func(attempt string) {
		t.Helper()
		do(func(ref string, s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return s.Schedule(work.ScheduleInput{CommandRef: ref, Origin: threadcore.OriginSystem, ParticipantID: "alice", NowMs: 1_000, Attempts: []work.AttemptSlot{{AttemptID: attempt, ExecutionRequestID: "req-" + attempt}}})
		})
	}
	asks := func(attempt, question string) work.State {
		t.Helper()
		return do(func(ref string, s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return s.Ask(work.AskInput{CommandRef: ref, Origin: threadcore.OriginAgent, ExecutionRequestID: "req-" + attempt, QuestionID: question, Text: "Which one?"})
		})
	}
	do(func(ref string, s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.RegisterWork(work.RegisterWorkInput{CommandRef: ref, Origin: threadcore.OriginSystem, Work: work.Work{
			ID: "w", OwnerID: "owner", RepresentativeID: "alice", ConfigRevision: "rev-1", Limits: work.Limits{MaxParallelPerParticipant: 2, MaxAttempts: 2},
			Participants: []work.Participant{{ID: "alice", AgentID: "agent-a", Roles: []string{"represent"}, DefaultRole: "represent"}}, Roles: []work.RoleSpec{{Key: "represent"}},
		}})
	})
	says("own", false)
	runs("a1")
	asks("a1", "q-own")
	says("figures", true)
	says("chart", true)
	runs("a2")
	s := asks("a2", "q-inbox")
	taken := 0
	for _, m := range s.Messages {
		if (m.ID == "figures" || m.ID == "chart") && !m.NeedsClarification && m.ItemID != "" {
			taken++
		}
	}
	if taken != 2 || len(s.Questions) != 2 || s.Questions[1].ID != "q-inbox" {
		t.Fatalf("the messages %+v and the questions %+v", s.Messages, s.Questions)
	}
}
