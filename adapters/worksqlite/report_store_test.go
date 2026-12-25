package worksqlite_test

import (
	"context"
	"slices"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestTheMarksOfAReportSurviveTheStore (IMPL-077 O2): the root task of the person a part belongs to (AnswerOf), the answer a
// report item follows (ReportOf) and the root task a request is about (PeerMessage.ForAnswer) read back after a restart, written by an insert and by an update alike. Without them a report
// reads back as an ordinary task that waits for the owner, and a part loses the assignment it was handed out for.
func TestTheMarksOfAReportSurviveTheStore(t *testing.T) {
	ctx := context.Background()
	r := &nativeRig{dir: dataDir(t)}
	r.store = openStore(t, r.dir)
	w := work.Work{
		ID: workID, OwnerID: "owner", ConfigRevision: "rp-config", RepresentativeID: "lead",
		Participants: []work.Participant{{ID: "lead", AgentID: "agent-lead", Roles: []string{"member"}, DefaultRole: "member"}},
		Roles:        []work.RoleSpec{{Key: "member"}}, Limits: work.Limits{MaxParallelPerParticipant: 1, MaxAttempts: 5},
	}
	r.apply(t, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.RegisterWork(work.RegisterWorkInput{CommandRef: "rp-register", Origin: threadcore.OriginSystem, Work: w})
	})
	r.addTask(t, "task-1", "lead")
	r.apply(t, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		n := s
		n.Items = slices.Clone(s.Items)
		i := slices.IndexFunc(n.Items, func(it work.Item) bool { return it.ID == "task-1" })
		n.Items[i].AnswerOf = "root-a"
		n.Items[i].Revision++
		report := n.Items[i]
		report.ID, report.AnswerOf, report.ReportOf, report.Revision = "report:9", "", "root-a", 1
		n.Items = append(n.Items, report)
		n.PeerMessages = append(slices.Clone(s.PeerMessages), work.PeerMessage{
			ID: "rp-r1", From: "lead", To: "lead", Kind: work.PeerRequest, Text: "check", ItemID: "task-1", Seq: s.NextSeq, ForAnswer: "root-a",
		})
		return n, nil, nil, nil
	})
	closeStore(t, r.store)
	reopened := openStore(t, r.dir)
	defer closeStore(t, reopened)
	st, err := reopened.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	if it, ok := st.Item("task-1"); !ok || it.AnswerOf != "root-a" || it.ReportOf != "" {
		t.Fatalf("the part after the restart: %+v", it)
	}
	if it, ok := st.Item("report:9"); !ok || it.ReportOf != "root-a" || it.AnswerOf != "" {
		t.Fatalf("the report after the restart: %+v", it)
	}
	if i := slices.IndexFunc(st.PeerMessages, func(m work.PeerMessage) bool { return m.ID == "rp-r1" }); i < 0 || st.PeerMessages[i].ForAnswer != "root-a" {
		t.Fatalf("the request after the restart: %+v", st.PeerMessages)
	}
}
