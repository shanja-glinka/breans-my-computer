package workruntime

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workconvv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

type actTestClock struct{}

func (actTestClock) Now() time.Time { return time.UnixMilli(1000) }

type fakeActAttempts struct {
	start   workleasev1.StartRequest
	pending bool
	// unobserved hides the provider turn until the lane observes the attempt.
	unobserved bool
}

func (f *fakeActAttempts) ReadAssistantStart(_ context.Context, id string) (start workleasev1.StartRequest, epoch int64, pending bool, err error) {
	if id != f.start.ExecutionRequestID {
		return workleasev1.StartRequest{}, 0, false, errors.New("no such attempt")
	}
	return f.start, 1, f.pending, nil
}

// ReadAssistantSet returns the set the journal holds for the attempt, with the native turn and the digest of the set.
func (f *fakeActAttempts) ReadAssistantSet(_ context.Context, id string) (workleasev1.InputSetReceipt, bool, error) {
	if id != f.start.ExecutionRequestID {
		return workleasev1.InputSetReceipt{}, false, nil
	}
	set := workleasev1.InputSetReceipt{
		ActionKey:        workleasev1.ActionKey{WorkID: f.start.Scope.WorkID, ExecutionRequestID: id, NativeTurnID: "native-1"},
		InputSetRevision: 1, Inputs: f.inputs(),
	}
	if f.unobserved {
		set.ActionKey.NativeTurnID = ""
	}
	digest, err := set.SetDigest()
	set.Digest = digest
	return set, err == nil, err
}

// inputs is the one owner message the fixture attempt was started from.
func (f *fakeActAttempts) inputs() []workleasev1.InputOrigin {
	return []workleasev1.InputOrigin{{
		InputID: "input-1", SourceKind: workleasev1.OwnerMessage, SourceMessageID: "source-1",
		OriginalAuthor: "owner", OwnerID: "owner", WorkSeq: 1, RightGeneration: 1,
	}}
}

type fakeActJournal struct {
	actions     []workconvv1.ActRequest
	candidates  []*workconvv1.Candidate
	transitions int
}

func (f *fakeActJournal) CommitAssistantFinal(_ context.Context, req workconvv1.ActRequest, c *workconvv1.Candidate, tr workstate.Transition) (workconvv1.ActReceipt, error) {
	f.actions = append(f.actions, req)
	f.candidates = append(f.candidates, c)
	if tr != nil {
		f.transitions++
	}
	digest, err := workleasev1.DigestOf(req)
	if err != nil {
		return workconvv1.ActReceipt{}, err
	}
	return workconvv1.ActReceipt{
		Header: wire.V1(), ActionKey: req.InputSet.ActionKey, InputSetRevision: req.InputSet.InputSetRevision,
		InputSetDigest: req.InputSet.Digest, RequestDigest: digest, Outcome: "applied", ActionVersion: req.ActionVersion,
	}, nil
}

// fakeActPreview renders a reply from its arguments and binds it the way the Messenger relay does.
type fakeActPreview struct{ renders int }

func (f *fakeActPreview) Render(_ context.Context, req workconvv1.ActRequest, kind workconvv1.WorkTextKind, text string, affect *workconvv1.RenderAffect, textID, questionID string) (AssistantRender, error) {
	f.renders++
	if textID != assistantTextID(req) || (kind == workconvv1.WorkQuestion) != (questionID != "") {
		return AssistantRender{}, errors.New("render without the identities the use case assigned")
	}
	representative := workconvv1.RenderAuthor{ID: req.AgentID, Label: "Representative"}
	m := workconvv1.VisibleWorkMessageV1{
		WorkID: req.Scope.WorkID, ConversationID: req.Scope.ConversationID, ItemID: req.ItemID, InputSet: req.InputSet,
		Author: representative, Representative: representative, Audience: []string{"owner"}, TextID: textID,
		Kind: kind, Thread: text, Conversation: text, Affect: affect, AttachmentIDs: []string{},
	}
	if kind == workconvv1.WorkQuestion {
		m.QuestionID = questionID
	}
	return AssistantRender{Message: m, Publication: workconvv1.PublicationScope{PublicationEpoch: 1, BindingSnapshotID: "binding-1"}}, nil
}

func (f *fakeActPreview) Receipt(_ context.Context, _ workconvv1.ActRequest, m workconvv1.VisibleWorkMessageV1) (workconvv1.PreviewReceipt, error) {
	digest, err := m.RenderDigest()
	if err != nil {
		return workconvv1.PreviewReceipt{}, err
	}
	p := workconvv1.PreviewReceipt{
		Token: "preview-token", ActionKey: m.InputSet.ActionKey, InputSetRevision: m.InputSet.InputSetRevision,
		InputSetDigest: m.InputSet.Digest, RenderDigest: digest, PolicyVersion: "render-v1", RightGeneration: 1, WriterGeneration: 1,
	}
	p.Digest, err = p.PolicyDigest()
	return p, err
}

func testStart() workleasev1.StartRequest {
	scope := workleasev1.WorkScope{OwnerID: "owner", WorkID: "work-1", ContainerID: "container-1", ConversationID: "conv-1", BindingEpoch: 1, RouteEpoch: 1}
	return workleasev1.StartRequest{
		Scope: scope, LeaseID: "lease-1", ExecutionRequestID: "exec-1", RequestDigest: workleasev1.Digest([]byte("start")),
		ItemID: "item-1", StopEpoch: 3,
		Participant: workleasev1.ParticipantGrant{AgentID: "agent-1"},
		Context:     workleasev1.ContextKey{Class: workleasev1.OwnerDialogue, MoodEpoch: 2},
		Manifest:    &workleasev1.ManifestV1{ToolNames: []string{"preview", "say", "ask", "silent", "react"}},
	}
}

func testAction(t *testing.T, start workleasev1.StartRequest, tool, call, args string, preview *workconvv1.PreviewReceipt) workconvv1.ActRequest {
	t.Helper()
	set := workleasev1.InputSetReceipt{
		ActionKey:        workleasev1.ActionKey{WorkID: start.Scope.WorkID, ExecutionRequestID: start.ExecutionRequestID, NativeTurnID: "native-1", CallID: call},
		InputSetRevision: 1,
		Inputs: []workleasev1.InputOrigin{{
			InputID: "input-1", SourceKind: workleasev1.OwnerMessage, SourceMessageID: "source-1",
			OriginalAuthor: "owner", OwnerID: "owner", WorkSeq: 1, RightGeneration: 1,
		}},
	}
	digest, err := set.SetDigest()
	if err != nil {
		t.Fatal(err)
	}
	set.Digest = digest
	return workconvv1.ActRequest{
		Header: wire.V1(), Scope: start.Scope, AgentID: start.Participant.AgentID, ItemID: start.ItemID,
		ContextClass: start.Context.Class, MoodEpoch: start.Context.MoodEpoch, InputSet: set, StartDigest: start.RequestDigest,
		Tool: tool, Arguments: json.RawMessage(args), ActionVersion: workconvv1.AssistantActionVersion, Preview: preview,
	}
}

func newTestAct(t *testing.T, attempts *fakeActAttempts, journal *fakeActJournal, preview AssistantPreview) *AssistantAct {
	t.Helper()
	uc, err := NewAssistantAct(attempts, journal, preview, actTestClock{})
	if err != nil {
		t.Fatal(err)
	}
	return uc
}

func previewFor(t *testing.T, uc *AssistantAct, start workleasev1.StartRequest, kind, args string) workconvv1.ActReceipt {
	t.Helper()
	req := testAction(t, start, "preview", "call-preview", args, nil)
	receipt, err := uc.Execute(t.Context(), req)
	if err != nil || receipt.Outcome != "applied" || receipt.Preview == nil {
		t.Fatalf("preview %s: %+v %v", kind, receipt, err)
	}
	return receipt
}

func TestAssistantActSayWithoutPreviewIsDeniedWithoutWrite(t *testing.T) {
	start := testStart()
	journal, preview := &fakeActJournal{}, &fakeActPreview{}
	uc := newTestAct(t, &fakeActAttempts{start: start}, journal, preview)
	req := testAction(t, start, "say", "call-say", `{"text":"hello","emotion":"warm","intensity":1}`, nil)
	receipt, err := uc.Execute(t.Context(), req)
	if err != nil || receipt.Outcome != "denied" || receipt.Reason != "preview_required" {
		t.Fatalf("say without preview: %+v %v", receipt, err)
	}
	if err := receipt.Validate(); err != nil || !receipt.Matches(req) {
		t.Fatalf("denied receipt does not answer its action: %v", err)
	}
	if len(journal.actions) != 0 || preview.renders != 0 {
		t.Fatalf("a denied say wrote or rendered: journal=%d renders=%d", len(journal.actions), preview.renders)
	}
}

func TestAssistantActPreviewThenSayCommitsOneFinal(t *testing.T) {
	start := testStart()
	journal, preview := &fakeActJournal{}, &fakeActPreview{}
	uc := newTestAct(t, &fakeActAttempts{start: start}, journal, preview)
	args := `{"text":"hello","emotion":"warm","intensity":1}`
	receipt := previewFor(t, uc, start, "say", `{"kind":"say","text":"hello","emotion":"warm","intensity":1}`)
	if len(journal.actions) != 0 {
		t.Fatalf("preview wrote a semantic step: %d", len(journal.actions))
	}
	// The preview and the say share the call identity here: the rendered message carries the call of its action.
	say := testAction(t, start, "say", "call-preview", args, receipt.Preview)
	for range 2 {
		got, err := uc.Execute(t.Context(), say)
		if err != nil || got.Outcome != "applied" || !got.Matches(say) {
			t.Fatalf("say: %+v %v", got, err)
		}
	}
	if len(journal.actions) != 2 || journal.transitions != 2 {
		t.Fatalf("say calls: actions=%d transitions=%d", len(journal.actions), journal.transitions)
	}
	c := journal.candidates[0]
	if c == nil || c.Payload.Kind != workconvv1.WorkFinal || c.Preview != *receipt.Preview || c.StopEpoch != start.StopEpoch ||
		c.ExecutionRequestID != start.ExecutionRequestID || c.WorkID != start.Scope.WorkID {
		t.Fatalf("staged candidate: %+v", c)
	}
	if rd, err := c.Payload.RenderDigest(); err != nil || rd != c.RenderDigest {
		t.Fatalf("candidate render digest: %v", err)
	}
}

func TestAssistantActChangedTextIsRefusedAsPreviewMismatch(t *testing.T) {
	start := testStart()
	journal, preview := &fakeActJournal{}, &fakeActPreview{}
	uc := newTestAct(t, &fakeActAttempts{start: start}, journal, preview)
	receipt := previewFor(t, uc, start, "say", `{"kind":"say","text":"hello","emotion":"warm","intensity":1}`)
	say := testAction(t, start, "say", "call-preview", `{"text":"bye","emotion":"warm","intensity":1}`, receipt.Preview)
	got, err := uc.Execute(t.Context(), say)
	if err != nil || got.Outcome != "preview_mismatch" {
		t.Fatalf("changed text: %+v %v", got, err)
	}
	if len(journal.actions) != 0 {
		t.Fatalf("a mismatched say wrote %d times", len(journal.actions))
	}
}

func TestAssistantActAskCommitsQuestionWithItsOwnIdentity(t *testing.T) {
	start := testStart()
	journal, preview := &fakeActJournal{}, &fakeActPreview{}
	uc := newTestAct(t, &fakeActAttempts{start: start}, journal, preview)
	receipt := previewFor(t, uc, start, "ask", `{"kind":"ask","text":"which one?"}`)
	ask := testAction(t, start, "ask", "call-preview", `{"text":"which one?"}`, receipt.Preview)
	got, err := uc.Execute(t.Context(), ask)
	if err != nil || got.Outcome != "applied" {
		t.Fatalf("ask: %+v %v", got, err)
	}
	c := journal.candidates[0]
	if c == nil || c.Payload.Kind != workconvv1.WorkQuestion || c.Payload.QuestionID != assistantQuestionID(ask) || c.Payload.QuestionID == "" {
		t.Fatalf("ask candidate: %+v", c)
	}
}

func TestAssistantActSilentAndReactStageNoCandidate(t *testing.T) {
	start := testStart()
	journal := &fakeActJournal{}
	uc := newTestAct(t, &fakeActAttempts{start: start}, journal, &fakeActPreview{})
	silent := testAction(t, start, "silent", "call-silent", `{}`, nil)
	if got, err := uc.Execute(t.Context(), silent); err != nil || got.Outcome != "applied" {
		t.Fatalf("silent: %+v %v", got, err)
	}
	if _, err := uc.Execute(t.Context(), testAction(t, start, "react", "call-react", `{}`, nil)); !errors.Is(err, workleasev1.ErrInvalid) {
		t.Fatalf("react without a reaction key: %v", err)
	}
	if len(journal.candidates) != 1 || journal.candidates[0] != nil || journal.transitions != 1 {
		t.Fatalf("silent staged something: candidates=%v transitions=%d", journal.candidates, journal.transitions)
	}
}

func TestAssistantActForeignOrPendingAttemptWritesNothing(t *testing.T) {
	start := testStart()
	journal := &fakeActJournal{}
	uc := newTestAct(t, &fakeActAttempts{start: start}, journal, &fakeActPreview{})
	foreign := start
	foreign.ExecutionRequestID = "exec-other"
	if _, err := uc.Execute(t.Context(), testAction(t, foreign, "silent", "call-x", `{}`, nil)); err == nil {
		t.Fatal("an action of an unknown attempt was accepted")
	}
	pendingUC := newTestAct(t, &fakeActAttempts{start: start, pending: true}, journal, &fakeActPreview{})
	if _, err := pendingUC.Execute(t.Context(), testAction(t, start, "silent", "call-y", `{}`, nil)); !errors.Is(err, ErrAssistantAttemptNotLive) {
		t.Fatalf("a not yet started attempt was accepted: %v", err)
	}
	moved := start
	moved.Scope.ConversationID = "conv-other"
	if _, err := uc.Execute(t.Context(), testAction(t, moved, "silent", "call-z", `{}`, nil)); !errors.Is(err, ErrAssistantAttemptNotLive) {
		t.Fatalf("an action of another conversation was accepted: %v", err)
	}
	if len(journal.actions) != 0 {
		t.Fatalf("refused actions wrote %d times", len(journal.actions))
	}
}

func TestAssistantActWithoutRelayRefusesEveryVisibleAction(t *testing.T) {
	start := testStart()
	journal := &fakeActJournal{}
	uc := newTestAct(t, &fakeActAttempts{start: start}, journal, UnavailableAssistantPreview{})
	preview := testAction(t, start, "preview", "call-p", `{"kind":"say","text":"hello","emotion":"warm","intensity":0}`, nil)
	if got, err := uc.Execute(t.Context(), preview); err != nil || got.Outcome != "denied" || got.Reason != "preview_unavailable" {
		t.Fatalf("preview without relay: %+v %v", got, err)
	}
	say := testAction(t, start, "say", "call-s", `{"text":"hello","emotion":"warm","intensity":0}`, &workconvv1.PreviewReceipt{Token: "t", PolicyVersion: "v", RightGeneration: 1, WriterGeneration: 1})
	if got, err := uc.Execute(t.Context(), say); err != nil || got.Outcome != "denied" || got.Reason != "preview_unavailable" {
		t.Fatalf("say without relay: %+v %v", got, err)
	}
	if len(journal.actions) != 0 {
		t.Fatalf("an action without relay wrote %d times", len(journal.actions))
	}
}

func TestNewAssistantActRefusesMissingPorts(t *testing.T) {
	if _, err := NewAssistantAct(nil, &fakeActJournal{}, UnavailableAssistantPreview{}, actTestClock{}); !errors.Is(err, workleasev1.ErrInvalid) {
		t.Fatalf("missing attempts accepted: %v", err)
	}
}
