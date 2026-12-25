package worksqlite

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// The payload of a result carries the facts of its files once, and a result without files encodes as it did before them.
func TestAResultPayloadCarriesTheFactsOfItsFilesAndOnlyThem(t *testing.T) {
	plain, err := json.Marshal(resultOf(work.Result{ItemID: "i1", AttemptID: "a1", SubmittedBy: "p1", Text: "done"}, nil))
	if err != nil || strings.Contains(string(plain), "files") {
		t.Fatalf("a result without files has a files member (%v): %s", err, plain)
	}
	files := []work.OutFile{{ID: "10000000-0000-4000-8000-00000000000a", Ordinal: 0, Name: "r.txt", ContentType: "text/plain", Bytes: 3, SHA256: strings.Repeat("ab", 32), State: work.OutFileStored, Reason: ""}}
	raw, err := json.Marshal(resultOf(work.Result{ItemID: "i1", AttemptID: "a1", SubmittedBy: "p1", Text: "done"}, files))
	if err != nil || !strings.Contains(string(raw), `"files":[{"id":"10000000-0000-4000-8000-00000000000a","ordinal":0,"name":"r.txt","contentType":"text/plain","bytes":3,"sha256":"`) {
		t.Fatalf("the files are missing (%v): %s", err, raw)
	}
	if strings.Contains(string(raw), "stored") || strings.Contains(string(raw), "state") {
		t.Fatalf("the state of a transfer travels with the text: %s", raw)
	}
}

// A transition that attaches files to a result and to a question puts them into the payload with the text, and the baseline carries them too.
func TestTheChangedPayloadAndTheBaselineCarryTheFilesOfTheirTexts(t *testing.T) {
	prev := work.State{}
	next := work.State{
		Attempts:  []work.Attempt{{ID: "a1", ItemID: "i1", Result: &work.Result{ItemID: "i1", AttemptID: "a1", SubmittedBy: "p1", Text: "done"}}},
		Questions: []work.Question{{ID: "q1", ItemID: "i1", Text: "which?"}},
		OutFiles: []work.OutFile{
			{ID: "10000000-0000-4000-8000-00000000000a", TextKind: work.OutTextResult, TextID: "a1", Name: "r.txt", ContentType: "text/plain", Bytes: 3, SHA256: strings.Repeat("ab", 32), State: work.OutFileAnnounced},
			{ID: "10000000-0000-4000-8000-00000000000b", TextKind: work.OutTextQuestion, TextID: "q1", Name: "q.txt", ContentType: "text/plain", Bytes: 3, SHA256: strings.Repeat("ab", 32), State: work.OutFileAnnounced},
		},
	}
	sp := changedPayload(prev, true, next)
	if len(sp.Attempts) != 1 || sp.Attempts[0].Result == nil || len(sp.Attempts[0].Result.Files) != 1 || sp.Attempts[0].Result.Files[0].Name != "r.txt" {
		t.Fatalf("attempts %+v", sp.Attempts)
	}
	if len(sp.Questions) != 1 || len(sp.Questions[0].Files) != 1 || sp.Questions[0].Files[0].Name != "q.txt" {
		t.Fatalf("questions %+v", sp.Questions)
	}
	// A settled file is no change of the text: the payload names no text again.
	settled := next
	settled.OutFiles = append([]work.OutFile(nil), next.OutFiles...)
	settled.OutFiles[0].State = work.OutFileStored
	if again := changedPayload(next, true, settled); len(again.Attempts) != 0 || len(again.Questions) != 0 {
		t.Fatalf("settling a file changed a text: %+v %+v", again.Attempts, again.Questions)
	}
}
