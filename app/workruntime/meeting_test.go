package workruntime

import (
	"slices"
	"strconv"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/meetingv1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestOnlyTheOwnersOwnWordsOfTheWorkGiveALink is IMPL-117 item 5: a participant, an agent, the duty or a quotation cannot send
// the bot to a meeting.
func TestOnlyTheOwnersOwnWordsOfTheWorkGiveALink(t *testing.T) {
	state := work.State{
		Work: work.Work{OwnerID: "owner"},
		Messages: []work.Message{
			{ID: "1", AuthorID: "owner", Text: "зайди на https://meet.jit.si/old"},
			{ID: "2", AuthorID: "agent", Text: "https://meet.jit.si/agent"},
			{ID: "3", AuthorID: DutyAuthorID, Text: "https://meet.jit.si/duty"},
			{ID: "4", AuthorID: "owner", Text: "и https://meet.jit.si/new", Reply: &work.ReplyContext{Entries: []work.ReplyEntry{{Excerpt: "https://meet.jit.si/quoted"}}}},
		},
	}
	want := []meetingv1.Link{{URL: "https://meet.jit.si/new", Message: "4"}, {URL: "https://meet.jit.si/old", Message: "1"}}
	if got := OwnerMeetingLinks(state); !slices.Equal(got, want) {
		t.Fatalf("%+v", got)
	}
	// A running meeting keeps its basis however many meetings the owner wrote about since.
	for i := range 2 * meetingv1.MaxLinks {
		state.Messages = append(state.Messages, work.Message{ID: strconv.Itoa(10 + i), AuthorID: "owner", Text: "https://meet.jit.si/later" + strconv.Itoa(i)})
	}
	wrote := func(link string) bool { return OwnerWroteLink(state, func(l string) bool { return l == link }) }
	if !wrote("https://meet.jit.si/old") || wrote("https://meet.jit.si/agent") {
		t.Fatal("the basis of a running meeting is the owner's own message, wherever it is")
	}
	state.Work.OwnerID = ""
	if got := OwnerMeetingLinks(state); got != nil {
		t.Fatalf("links without an owner: %+v", got)
	}
}
