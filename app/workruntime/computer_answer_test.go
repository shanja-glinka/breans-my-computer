package workruntime

import (
	"context"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/workids"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestSiteGivesTheLeadTheAnswerOfTheComputer: the command opens one assignment of the lead under the reserved author, a second delivery opens no other,
// and a command whose id is not that of its request is refused.
func TestSiteGivesTheLeadTheAnswerOfTheComputer(t *testing.T) {
	ctx := context.Background()
	r := newRig()
	r.registerRoles(t)
	r.send(t, "c1", "item-1", "lead", "build the report")
	p := &fakeProjector{}
	uc := NewSiteCommands(r.st, &fakeJournal{receipts: r.st}, p)
	run := func(id string) workstate.CommandAck {
		t.Helper()
		p.leased = []workstate.SiteCommand{siteCmd(id, workbridgev1.OpComputerAnswer, `{"handoffId":"h-1","itemId":"item-1","state":"failed","title":"Тесты"}`)}
		if _, err := uc.Execute(ctx, workbridgev1.MaxCommandsPerPoll); err != nil {
			t.Fatal(err)
		}
		return p.acks[len(p.acks)-1]
	}
	if ack := run("computer-answer:another"); ack.Outcome != workstate.AckRefused || ack.Code != "invalid" {
		t.Fatalf("a foreign id: %+v", ack)
	}
	const id = "computer-answer:h-1"
	if ack := run(id); ack.Outcome != workstate.AckAccepted {
		t.Fatalf("answer: %+v", ack)
	}
	if ack := run(id); ack.Outcome != workstate.AckAlreadyAccepted {
		t.Fatalf("a repeated delivery: %+v", ack)
	}
	it := r.item(t, workids.ItemID(sitePrefix+id))
	if it.State != work.ItemReady || it.AssigneeID != "lead" || it.AuthorID != work.ComputerAuthorID || len(r.st.states[testWorkID].Items) != 2 {
		t.Fatalf("assignment: %+v", it)
	}
	if err := refuseReserved(work.ComputerAuthorID); err == nil {
		t.Fatal("a participant may take the id of the agent of the computer")
	}
}
