package workruntime

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

const testFileOne = "11111111-1111-4111-8111-111111111111"

// filesMessage is an owner message of the test item with the text and the files given, as the Bridge host sends it.
func filesMessage(t *testing.T, scope workleasev1.WorkScope, text string, files ...workbridgev1.MessageFile) (workbridgev1.WorkInput, workstate.SiteCommand) {
	t.Helper()
	args, err := json.Marshal(workbridgev1.AcceptMessageArgs{Text: text, Files: files})
	if err != nil {
		t.Fatal(err)
	}
	c := workstate.SiteCommand{CommandID: "cmd-1", WorkID: "work-1", Op: workbridgev1.OpAcceptMessage, Args: args}
	in := workbridgev1.WorkInput{Scope: scope, Origin: workleasev1.InputOrigin{InputID: "cmd-1", SourceKind: workleasev1.OwnerMessage, OwnerID: "owner", WorkSeq: 3, RightGeneration: 1}}
	return in, c
}

// A message with files, with or without text, is not started on the local lane: it goes back to the general schedule at once, whose
// Bridge turn copies the files into the session of the turn (IMPL-071 P7). Its claim carries the files, so the refusal does not depend on
// the text.
func TestAssistantMessageWithFilesGoesToTheGeneralSchedule(t *testing.T) {
	l := selectLease(t, 1)
	file := workbridgev1.MessageFile{ID: testFileOne, Name: "report.pdf", ContentType: "application/pdf", Bytes: 10, SHA256: strings.Repeat("a", 64)}
	for name, text := range map[string]string{"files only": "", "text and files": "look at this"} {
		j := &claimJournal{}
		s := NewAssistantSelector(selectLeases{lease: l}, j, NewAssistantDispatch(j, nil), func() (string, error) { return "turn-1", nil }, assistantTestClock{})
		in, c := filesMessage(t, l.Grant.Scope, text, file)
		claim, err := ownerInputClaim(in, c)
		if err != nil || len(claim.Files) != 1 || claim.Files[0].ID != testFileOne || claim.Text != text {
			t.Fatalf("%s: claim %+v %v", name, claim, err)
		}
		if err := s.RouteOwnerInput(t.Context(), in, c); !errors.Is(err, ErrAssistantNoRoute) || len(j.starts) != 0 ||
			len(j.released) != 1 || len(j.deferred) != 0 {
			t.Fatalf("%s: route %v, starts %d released %d deferred %d", name, err, len(j.starts), len(j.released), len(j.deferred))
		}
	}
}

// The Start of a text-only message is the same as before files: its payload carries the text and no context or attachments, so its digest
// is the digest of the text alone (IMPL-083 phase 4).
func TestAssistantTextOnlyStartKeepsItsDigest(t *testing.T) {
	l := selectLease(t, 1)
	j := &selectJournal{used: 1}
	s := NewAssistantSelector(selectLeases{lease: l}, j, NewAssistantDispatch(j, nil), func() (string, error) { return "turn-1", nil }, assistantTestClock{})
	in, c := selectCommand(t, "Hello")
	in.Scope = l.Grant.Scope
	if err := s.RouteOwnerInput(t.Context(), in, c); err != nil || len(j.starts) != 1 {
		t.Fatalf("route %v, starts %d", err, len(j.starts))
	}
	want, err := workleasev1.LocalInput{Text: "Hello"}.InputDigest()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(j.starts[0].Payload)
	if err != nil {
		t.Fatal(err)
	}
	if j.starts[0].Payload.Digest != want || string(raw) != `{"text":"Hello","digest":"`+want+`"}` {
		t.Fatalf("payload %s, digest %s, want %s", raw, j.starts[0].Payload.Digest, want)
	}
}
