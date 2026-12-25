package workruntime

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/workids"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

func TestSiteAnswerSourceSheetRequiresTrustedExactForm(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name        string
		sheet       bool
		source      bool
		refuse      bool
		exactSource bool
	}{
		{name: "verified owner form", sheet: true, source: true, exactSource: true},
		{name: "ordinary answer to form", sheet: true},
		{name: "source for another question", sheet: true, source: true, refuse: true},
		{name: "source for a question without a form", source: true, exactSource: true, refuse: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := newRig()
			r.registerRoles(t)
			r.send(t, "send-1", "item-1", "dev", "draft the work")
			r.run(t)
			a := workbridgev1.Action{Action: workbridgev1.ActionAsk, Question: "Which period?"}
			if tt.sheet {
				a.Sheet = json.RawMessage(askedSheet)
			}
			if _, err := r.report(t, r.execOf(t, "item-1"), action(t, a)); err != nil {
				t.Fatal(err)
			}
			st := r.st.states[testWorkID]
			q := st.Questions[0].ID
			const body = "The owner's answer."
			local := CommandRequest{
				WorkID: testWorkID, CommandID: "cli-1", Actor: st.Work.OwnerID, Origin: threadcore.OriginHuman,
				Op: work.AnswerInput{QuestionID: q, SourceSheetID: q, AnswerMessageID: "local-answer", Text: body},
			}
			if _, err := NewCommand(r.st).Execute(t.Context(), local); !errors.Is(err, work.ErrForbidden) {
				t.Fatalf("local command forged form provenance: %v", err)
			}
			args := workbridgev1.AnswerArgs{QuestionID: q, Text: body}
			if tt.source {
				args.SourceSheetID = "another-question"
				if tt.exactSource {
					args.SourceSheetID = q
				}
			}
			raw, err := json.Marshal(args)
			if err != nil {
				t.Fatal(err)
			}
			cmd := siteCmd("answer-1", workbridgev1.OpAnswer, string(raw))
			acks := runSite(t, r, cmd)
			st = r.st.states[testWorkID]
			if tt.refuse {
				if len(acks) != 1 || acks[0].Outcome != workstate.AckRefused || st.Questions[0].AnswerMessageID != "" {
					t.Fatalf("invalid source affected the question: %+v", acks)
				}
				return
			}
			m := st.Messages[len(st.Messages)-1]
			if len(acks) != 1 || acks[0].Outcome != workstate.AckAccepted || m.ID != workids.MessageID("site:answer-1") ||
				m.AuthorID != st.Work.OwnerID || m.ReplyToQuestionID != q || m.SourceSheetID != args.SourceSheetID {
				t.Fatalf("wrong site answer or provenance: %+v, %+v", acks, m)
			}
			if acks := runSite(t, r, cmd); len(acks) != 1 || acks[0].Outcome != workstate.AckAlreadyAccepted {
				t.Fatalf("exact redelivery: %+v", acks)
			}
		})
	}
}
