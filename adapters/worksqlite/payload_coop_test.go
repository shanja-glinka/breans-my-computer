package worksqlite

import (
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestCooperationMembersAppearOnlyWhenSet: the members the cooperation added to the payload (the kind of an item and of a
// participant, the addressee of a question, the messages between participants, the time of an attempt) are written when
// they carry a value, and the payload of a state that carries none is the bytes it was (TestLegacyPayloadBytesAreUnchanged).
func TestCooperationMembersAppearOnlyWhenSet(t *testing.T) {
	prev, next := legacyPair()
	next.Work.Participants = append(next.Work.Participants, work.Participant{ID: work.CooperatorID, AgentID: "system:cooperator", Kind: work.ParticipantCooperator, InboxCursor: 9})
	next.Items[0].Kind, next.Items[0].Continues = work.ItemKindInbox, 2
	next.Items[0].WaitReason, next.Items[0].Condition, next.Items[0].ReconsiderAtMs = work.WaitCondition, "CI", 1234
	next.Items[0].RequestMessageID = "pm-1"
	next.Attempts[0].StartedAtMs = 99
	next.Questions = []work.Question{{ID: "q1", ItemID: "i1", AskedBy: "p1", Text: "which?", AddressedTo: "p2", ToPerson: true, Seq: 5}}
	next.PeerMessages = []work.PeerMessage{{ID: "pm-1", From: "p1", To: "p2", Kind: work.PeerNote, Text: "fyi", ItemID: "i1", Seq: 6}}
	raw, err := encodeChanges(changedPayload(prev, true, next))
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)
	for _, want := range []string{
		`"kind":"cooperator"`, `"kind":"inbox"`, `"continues":2`, `"condition":"CI"`, `"reconsiderAtMs":1234`, `"requestMessageId":"pm-1"`,
		`"startedAtMs":99`, `"addressedTo":"p2","toPerson":true,"seq":5`, `"peerMessages":[{"id":"pm-1","from":"p1","to":"p2","kind":"note","itemId":"i1","seq":6,`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("payload lacks %s:\n%s", want, got)
		}
	}
	if strings.Contains(got, "inboxCursor") {
		t.Errorf("the running inbox cursor is no part of the payload:\n%s", got)
	}
	// The cursor alone does not change the configuration a payload carries.
	moved := next
	moved.Work.Participants = append([]work.Participant(nil), next.Work.Participants...)
	moved.Work.Participants[1].InboxCursor = 99
	if !workPayloadEqual(next.Work, moved.Work) {
		t.Error("a moved inbox cursor changed the work entity of a payload")
	}
	metadataOnly := next.Work
	metadataOnly.Participants = append([]work.Participant(nil), next.Work.Participants...)
	metadataOnly.Participants[0].RoleGrants = []work.RoleGrant{{Key: "dev", Workspace: "read", Capabilities: []string{"mcp:ci:read"}}}
	if !workPayloadEqual(next.Work, metadataOnly) {
		t.Error("local role grants entered the existing work payload")
	}
}

// TestThePayloadOfAQuestionForThePersonIsWhatItWas (M1): a question of a work without cooperation, as the domain makes it
// now (no addressee, no sequence), encodes exactly as it did before the cooperation.
func TestThePayloadOfAQuestionForThePersonIsWhatItWas(t *testing.T) {
	prev, next := legacyPair()
	next.Questions = []work.Question{{ID: "q1", ItemID: "i1", AskedBy: "p1", Text: "which?"}}
	raw, err := encodeChanges(changedPayload(prev, true, next))
	if err != nil {
		t.Fatal(err)
	}
	const want = `"questions":[{"id":"q1","itemId":"i1","askedBy":"p1","answerMessageId":"","text":{"text":"which?","truncated":false,"size":6,"sha256":"`
	if !strings.Contains(string(raw), want) {
		t.Fatalf("question encoding changed:\n%s", raw)
	}
	if strings.Contains(string(raw), "toPerson") || strings.Contains(string(raw), `"seq"`) || strings.Contains(string(raw), "peerMessages") {
		t.Fatalf("a member of the cooperation leaked into the payload of a question for the person:\n%s", raw)
	}
}
