package worksqlite

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestTheExchangesTravelToCoreOnceWithTheirText (IMPL-072 A8): a recorded exchange is in the payload of its transition with its text, a step of its
// life travels without the text, a transition that does not touch it names none, and the snapshot holds every exchange with its text; a work without
// exchanges has no member for them, so every payload of before encodes as it did.
func TestTheExchangesTravelToCoreOnceWithTheirText(t *testing.T) {
	base := work.State{Work: work.Work{ID: "w1", Exchange: true}}
	if raw, _ := json.Marshal(changedPayload(base, true, base)); strings.Contains(string(raw), "exchanges") {
		t.Fatalf("a payload without exchanges names them: %s", raw)
	}
	x := work.Exchange{ID: "wx-" + strings.Repeat("a", 32), PeerWorkID: "w2", Kind: work.ExchangeRequest, Text: "Build the client.", AuthorID: "svc:cooperator", State: work.ExchangeReceived, Seq: 4}
	sent := base
	sent.Exchanges = []work.Exchange{x}
	sp := changedPayload(base, true, sent)
	if len(sp.Exchanges) != 1 || sp.Exchanges[0].Text == nil || sp.Exchanges[0].Text.Text != "Build the client." || sp.Exchanges[0].State != work.ExchangeReceived || sp.Exchanges[0].Out {
		t.Fatalf("the recorded exchange: %+v", sp.Exchanges)
	}
	moved := sent
	moved.Exchanges = []work.Exchange{x}
	moved.Exchanges[0].State, moved.Exchanges[0].ItemID = work.ExchangeAccepted, "item-1"
	sp = changedPayload(sent, true, moved)
	if len(sp.Exchanges) != 1 || sp.Exchanges[0].Text != nil || sp.Exchanges[0].State != work.ExchangeAccepted || sp.Exchanges[0].ItemID != "item-1" {
		t.Fatalf("a step of the exchange: %+v", sp.Exchanges)
	}
	if sp := changedPayload(moved, true, moved); len(sp.Exchanges) != 0 {
		t.Fatalf("an unchanged exchange travels again: %+v", sp.Exchanges)
	}
	chunks, err := snapshotChunks(moved)
	if err != nil || len(chunks) != 1 || !strings.Contains(string(chunks[0]), "Build the client.") || !strings.Contains(string(chunks[0]), "\"exchanges\"") {
		t.Fatalf("the snapshot (%v): %q", err, chunks)
	}
}

// TestAWorkCoreDoesNotAllowExportsTheStateOfItsExchangesWithoutWords (IMPL-072 A8, D-148 item 9; review a8-4 P2): a work whose exchange Core does
// not allow now (Work.Exchange false, never announced or its audience is no more personal) sends the state of its exchanges to Core — so the owner
// sees a refusal that turned the exchange off — but none of their words: no text, no title of the source task, no reason that is no code, neither
// in the payload of a transition nor in a snapshot.
func TestAWorkCoreDoesNotAllowExportsTheStateOfItsExchangesWithoutWords(t *testing.T) {
	x := work.Exchange{ID: "wx-" + strings.Repeat("b", 32), Out: true, PeerWorkID: "w2", Kind: work.ExchangeNote, Text: "Private words.", SourceItemID: "it-1", SourceTitle: "Secret plan", AuthorID: "svc:cooperator", State: work.ExchangeSent, Seq: 3}
	base := work.State{Work: work.Work{ID: "w1"}}
	next := base
	next.Exchanges = []work.Exchange{x}
	sp := changedPayload(base, true, next)
	if len(sp.Exchanges) != 1 || sp.Exchanges[0].Text != nil || sp.Exchanges[0].SourceTitle != "" || sp.Exchanges[0].State != work.ExchangeSent {
		t.Fatalf("a new exchange of a work without the exchange: %+v", sp.Exchanges)
	}
	refused := next
	refused.Exchanges = []work.Exchange{x}
	refused.Exchanges[0].State, refused.Exchanges[0].Reason = work.ExchangeRefused, work.ExchangeNotPersonal
	if sp := changedPayload(next, true, refused); len(sp.Exchanges) != 1 || sp.Exchanges[0].State != work.ExchangeRefused || sp.Exchanges[0].Reason != work.ExchangeNotPersonal {
		t.Fatalf("a refusal of a work without the exchange: %+v", sp.Exchanges)
	}
	worded := next
	worded.Exchanges = []work.Exchange{x}
	worded.Exchanges[0].State, worded.Exchanges[0].Reason = work.ExchangeRefused, "Private refusal."
	if sp := changedPayload(next, true, worded); len(sp.Exchanges) != 1 || sp.Exchanges[0].Reason != "" {
		t.Fatalf("the words of a refusal of a work without the exchange: %+v", sp.Exchanges)
	}
	chunks, err := snapshotChunks(worded)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range chunks {
		for _, words := range []string{"Private words.", "Secret plan", "Private refusal."} {
			if strings.Contains(string(c), words) {
				t.Fatalf("the snapshot of a work without the exchange keeps %q: %q", words, chunks)
			}
		}
	}
	allowed := worded
	allowed.Work.Exchange = true
	if chunks, err := snapshotChunks(allowed); err != nil || !strings.Contains(string(chunks[0]), "Secret plan") || !strings.Contains(string(chunks[0]), "Private refusal.") {
		t.Fatalf("the snapshot of an allowed work (%v): %q", err, chunks)
	}
}
