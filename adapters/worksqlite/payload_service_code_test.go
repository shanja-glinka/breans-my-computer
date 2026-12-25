package worksqlite

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestServiceCodeTravelsWithTheTextOnce: a new question and a new peer message carry their service code beside their text; the same
// question answered later is sent without it, and a line without a code has no member for it.
func TestServiceCodeTravelsWithTheTextOnce(t *testing.T) {
	_, base := legacyPair()
	prev := base
	prev.Questions, prev.PeerMessages = nil, nil
	next := base
	params := []work.ServiceParam{{Key: "peer", Value: "Anna"}}
	next.Questions = []work.Question{{ID: "q-new", ItemID: "i1", AskedBy: "p1", Text: "Did it go out?", ServiceAction: "telegram_ask", ServiceParams: params}}
	next.PeerMessages = []work.PeerMessage{{ID: "progress-1", From: "p1", To: "owner", Kind: work.PeerNote, Text: "sent", ItemID: "i1", ServiceAction: "telegram_sent", ServiceParams: params}}
	raw, err := encodeChanges(changedPayload(prev, true, next))
	if err != nil {
		t.Fatal(err)
	}
	var p workbridgev1.Payload
	want := []workbridgev1.PayloadServiceParam{{Key: "peer", Value: "Anna"}}
	if err := json.Unmarshal(raw, &p); err != nil || len(p.Questions) != 1 || len(p.PeerMessages) != 1 ||
		p.Questions[0].ServiceAction != "telegram_ask" || !reflect.DeepEqual(p.Questions[0].ServiceParams, want) ||
		p.PeerMessages[0].ServiceAction != "telegram_sent" || !reflect.DeepEqual(p.PeerMessages[0].ServiceParams, want) {
		t.Fatalf("the code does not travel with the text: %v %+v %+v", err, p.Questions, p.PeerMessages)
	}
	answered := next
	answered.Questions = append([]work.Question(nil), next.Questions...)
	answered.Questions[0].AnswerMessageID = "m-1"
	raw, err = encodeChanges(changedPayload(next, true, answered))
	if err != nil || strings.Contains(string(raw), "serviceAction") || strings.Contains(string(raw), "serviceParams") {
		t.Fatalf("an answered question is sent again with its code (%v):\n%s", err, raw)
	}
	chunks, err := snapshotChunks(next)
	if err != nil || !strings.Contains(string(chunks[0]), `"serviceAction":"telegram_ask"`) || !strings.Contains(string(chunks[0]), `"serviceParams":[{"key":"peer","value":"Anna"}]`) {
		t.Fatalf("the baseline lacks the code (%v):\n%s", err, chunks[0])
	}
	plain := base
	raw, err = encodeChanges(changedPayload(prev, true, plain))
	if err != nil || strings.Contains(string(raw), "serviceParams") {
		t.Fatalf("a line without a code has a member for it (%v):\n%s", err, raw)
	}
}
