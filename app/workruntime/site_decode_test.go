package workruntime

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/workids"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestSiteOperationsDecodeTheArgumentsCoreStores checks review B3b-machine F1 for all seven operations: the argument
// bytes are the wire structs encoded as Core stores them (camelCase members), and each one decodes into the input of
// package work with the ids derived from the site reference.
func TestSiteOperationsDecodeTheArgumentsCoreStores(t *testing.T) {
	const cmd = "cmd-1"
	ref := sitePrefix + cmd
	cases := []struct {
		name string
		op   string
		args any
		want any
	}{
		{
			name: "accept_message",
			op:   workbridgev1.OpAcceptMessage,
			args: workbridgev1.AcceptMessageArgs{Text: "write the summary", AddressedTo: "alice"},
			want: work.AcceptMessageInput{ItemID: workids.ItemID(ref), MessageID: workids.MessageID(ref), Text: "write the summary", AddressedTo: "alice"},
		},
		{
			name: "answer",
			op:   workbridgev1.OpAnswer,
			args: workbridgev1.AnswerArgs{QuestionID: "q-1", Text: "yes"},
			want: work.AnswerInput{QuestionID: "q-1", AnswerMessageID: workids.MessageID(ref), Text: "yes"},
		},
		{
			// expectedRevision 0 is a value Core stores on every assign, and it must still count as present.
			name: "assign",
			op:   workbridgev1.OpAssign,
			args: workbridgev1.AssignArgs{ItemID: "item-1", AssigneeID: "bob", ExpectedRevision: 0},
			want: work.AssignInput{ItemID: "item-1", AssigneeID: "bob", ExpectedRevision: 0},
		},
		{
			name: "clarify",
			op:   workbridgev1.OpClarify,
			args: workbridgev1.ClarifyArgs{MessageID: "m-1", AddressedTo: "alice"},
			want: work.ClarifyInput{MessageID: "m-1", AddressedTo: "alice", ItemID: workids.ItemID(ref)},
		},
		{
			name: "stop",
			op:   workbridgev1.OpStop,
			args: workbridgev1.StopArgs{ItemID: "item-1"},
			want: work.StopInput{ItemID: "item-1"},
		},
		{
			name: "accept_result",
			op:   workbridgev1.OpAcceptResult,
			args: workbridgev1.AcceptResultArgs{ItemID: "item-1"},
			want: work.AcceptResultInput{ItemID: "item-1"},
		},
		{
			name: "reconcile",
			op:   workbridgev1.OpReconcile,
			args: workbridgev1.ReconcileArgs{ItemID: "item-1", ExecutionRequestID: "ex-1", Finding: "happened", Evidence: []string{"log line"}},
			want: work.ReconcileInput{ItemID: "item-1", ExecutionRequestID: "ex-1", Finding: work.FindingHappened, Evidence: []string{"log line"}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(tc.args)
			if err != nil {
				t.Fatalf("encode arguments: %v", err)
			}
			got, err := siteInput(tc.op, ref, raw)
			if err != nil {
				t.Fatalf("siteInput of %s: %v; arguments %s", tc.op, err, raw)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("siteInput of %s = %+v, want %+v", tc.op, got, tc.want)
			}
		})
	}
}

// TestSiteArgumentsRefuseTheSnakeCaseSpelling checks that the members Core does not store are refused as invalid, so
// no second spelling of an argument is accepted.
func TestSiteArgumentsRefuseTheSnakeCaseSpelling(t *testing.T) {
	for _, tc := range []struct{ op, args string }{
		{workbridgev1.OpStop, `{"item_id":"item-1"}`},
		{workbridgev1.OpAssign, `{"item_id":"item-1","assignee_id":"bob","expected_revision":0}`},
		{workbridgev1.OpAnswer, `{"question_id":"q-1","text":"yes"}`},
	} {
		if _, err := siteInput(tc.op, sitePrefix+"cmd-1", json.RawMessage(tc.args)); !errors.Is(err, work.ErrInvalid) {
			t.Fatalf("%s with %s: err %v, want invalid", tc.op, tc.args, err)
		}
	}
}

// TestAssignRequiresTheExpectedRevisionMember checks that an assign without the member, or with null in its place, is
// refused as invalid, and that a negative revision is refused too.
func TestAssignRequiresTheExpectedRevisionMember(t *testing.T) {
	for _, args := range []string{
		`{"itemId":"item-1","assigneeId":"bob"}`,
		`{"itemId":"item-1","assigneeId":"bob","expectedRevision":null}`,
		`{"itemId":"item-1","assigneeId":"bob","expectedRevision":-1}`,
	} {
		if _, err := siteInput(workbridgev1.OpAssign, sitePrefix+"cmd-1", json.RawMessage(args)); !errors.Is(err, work.ErrInvalid) {
			t.Fatalf("assign with %s: err %v, want invalid", args, err)
		}
	}
}

// TestSiteReconcileBoundsMatchCore checks that the evidence bounds are the shared wire bounds: a value longer than
// workbridgev1.MaxEvidenceBytes is refused, as Core refuses it on intake.
func TestSiteReconcileBoundsMatchCore(t *testing.T) {
	long := strings.Repeat("e", workbridgev1.MaxEvidenceBytes+1)
	raw, err := json.Marshal(workbridgev1.ReconcileArgs{ItemID: "item-1", ExecutionRequestID: "ex-1", Finding: "happened", Evidence: []string{long}})
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	if _, err := siteInput(workbridgev1.OpReconcile, sitePrefix+"cmd-1", raw); !errors.Is(err, work.ErrInvalid) {
		t.Fatalf("evidence of %d bytes: err %v, want invalid", len(long), err)
	}
}

// TestSiteMessageWithFilesDecodesTheirFacts: a message whose arguments carry files decodes them as pending facts in the order of the
// message, a message of files alone has no text and is taken, a message with neither is refused, and so is one with more files than a
// message may carry; the same message without files decodes as before.
func TestSiteMessageWithFilesDecodesTheirFacts(t *testing.T) {
	ref := sitePrefix + "cmd-files"
	files := []workbridgev1.MessageFile{
		{ID: "00000000-0000-0000-0000-00000000f001", Name: "a.txt", ContentType: "text/plain", Bytes: 3, SHA256: strings.Repeat("ab", 32)},
		{ID: "00000000-0000-0000-0000-00000000f002", Name: "b.png", ContentType: "image/png", Bytes: 9, SHA256: strings.Repeat("cd", 32)},
	}
	raw, err := json.Marshal(workbridgev1.AcceptMessageArgs{Text: "see the file", Files: files})
	if err != nil {
		t.Fatal(err)
	}
	in, err := siteInput(workbridgev1.OpAcceptMessage, ref, raw)
	if err != nil {
		t.Fatalf("a message with files: %v", err)
	}
	got, ok := in.(work.AcceptMessageInput)
	want := []work.MessageFileFacts{
		{ID: files[0].ID, Name: "a.txt", ContentType: "text/plain", Bytes: 3, SHA256: files[0].SHA256},
		{ID: files[1].ID, Name: "b.png", ContentType: "image/png", Bytes: 9, SHA256: files[1].SHA256},
	}
	if !ok || got.Text != "see the file" || !reflect.DeepEqual(got.Files, want) {
		t.Fatalf("decoded %+v", in)
	}
	raw, err = json.Marshal(workbridgev1.AcceptMessageArgs{Files: files[:1]})
	if err != nil {
		t.Fatal(err)
	}
	if in, err = siteInput(workbridgev1.OpAcceptMessage, ref, raw); err != nil || in.(work.AcceptMessageInput).Text != "" || len(in.(work.AcceptMessageInput).Files) != 1 {
		t.Fatalf("a message of files alone: %+v, %v", in, err)
	}
	if _, err = siteInput(workbridgev1.OpAcceptMessage, ref, json.RawMessage(`{}`)); !errors.Is(err, work.ErrInvalid) {
		t.Fatalf("a message with neither text nor files: %v, want invalid", err)
	}
	many := make([]workbridgev1.MessageFile, workbridgev1.MaxMessageFiles+1)
	raw, _ = json.Marshal(workbridgev1.AcceptMessageArgs{Files: many})
	if _, err = siteInput(workbridgev1.OpAcceptMessage, ref, raw); !errors.Is(err, work.ErrInvalid) {
		t.Fatalf("too many files: %v, want invalid", err)
	}
	raw, _ = json.Marshal(workbridgev1.AcceptMessageArgs{Text: "see the file"})
	in, err = siteInput(workbridgev1.OpAcceptMessage, ref, raw)
	if err != nil || in.(work.AcceptMessageInput).Files != nil {
		t.Fatalf("a message without files: %+v, %v", in, err)
	}
}

// TestSiteMessageWithAReplyBlockDecodesItsContextAndResources (IMPL-071 P8): the block of the message replied to becomes the context the state
// keeps, the files of the replied message that carry an id become the resources the computer fetches (the ids and hashes Core set), an
// ancestor's files are only named, and a block out of its contract is refused for good; a message with no block decodes as before.
func TestSiteMessageWithAReplyBlockDecodesItsContextAndResources(t *testing.T) {
	ref := sitePrefix + "cmd-reply"
	const resource = "00000000-0000-0000-0000-00000000f001"
	block := &workbridgev1.ReplyBlock{More: true, Entries: []workbridgev1.ReplyEntry{
		{
			ID: "q0", State: workbridgev1.ReplyStateLive, Revision: 2, Digest: "sha256:aa", AuthorKind: "human", AuthorLabel: "requester", Excerpt: "the report",
			Files: []workbridgev1.ReplyFile{{Name: "orig.xlsx", ContentType: "text/plain", Bytes: 8, BindingKey: "messenger:q0:m", Ordinal: 0, ID: resource, SHA256: strings.Repeat("ab", 32)}},
		},
		{
			ID: "q1", State: workbridgev1.ReplyStateLive, Revision: 1, Digest: "sha256:bb", Own: true, Excerpt: "earlier",
			Files: []workbridgev1.ReplyFile{{Name: "old.txt", Bytes: 2, BindingKey: "messenger:q1:m"}},
		},
	}}
	raw, err := json.Marshal(workbridgev1.AcceptMessageArgs{Text: "fix it", Reply: block})
	if err != nil {
		t.Fatal(err)
	}
	in, err := siteInput(workbridgev1.OpAcceptMessage, ref, raw)
	if err != nil {
		t.Fatalf("a message with a reply block: %v", err)
	}
	got := in.(work.AcceptMessageInput)
	wantFiles := []work.MessageFileFacts{{ID: resource, Name: "orig.xlsx", ContentType: "text/plain", Bytes: 8, SHA256: strings.Repeat("ab", 32)}}
	if got.Reply == nil || len(got.Reply.Entries) != 2 || !got.Reply.More || got.Reply.Entries[0].Revision != 2 || got.Reply.Entries[0].Files[0].ID != resource ||
		got.Reply.Entries[1].Own != true || got.Reply.Entries[1].Files[0].ID != "" || !reflect.DeepEqual(got.ReplyFiles, wantFiles) {
		t.Fatalf("decoded %+v", got)
	}
	bad, err := json.Marshal(workbridgev1.AcceptMessageArgs{Text: "x", Reply: &workbridgev1.ReplyBlock{Entries: []workbridgev1.ReplyEntry{{ID: "q0", State: "live"}}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := siteInput(workbridgev1.OpAcceptMessage, ref, bad); err == nil {
		t.Fatal("a live entry with no revision was taken")
	}
	plain, err := siteInput(workbridgev1.OpAcceptMessage, ref, []byte(`{"text":"x"}`))
	if err != nil || plain.(work.AcceptMessageInput).Reply != nil || plain.(work.AcceptMessageInput).ReplyFiles != nil {
		t.Fatalf("a message with no block: %+v, %v", plain, err)
	}
}
