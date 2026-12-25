package workruntime

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/workids"
	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workconvv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// ErrAssistantAttemptNotLive reports an action that names no started attempt of its Work, or whose identity, scope, participant
// or context differs from the start the lane recorded.
var ErrAssistantAttemptNotLive = errors.New("the action does not name a live attempt of this work")

// ErrAssistantPreviewUnavailable reports that no Messenger relay renders the visible messages of a Work.
var ErrAssistantPreviewUnavailable = errors.New("the visible preview of the work message is not available")

// AssistantActAttempts reads the start record of one native attempt by its execution id, and the input set the journal holds for it.
// pending is true while the start is reserved and not yet offered to the host, so the attempt has not started. found is false for an
// execution id the journal does not hold.
type AssistantActAttempts interface {
	ReadAssistantStart(ctx context.Context, executionID string) (workleasev1.StartRequest, int64, bool, error)
	ReadAssistantSet(ctx context.Context, executionID string) (set workleasev1.InputSetReceipt, found bool, err error)
}

// AssistantRender is the canonical visible message of one reply and the publication binding it is staged under.
type AssistantRender struct {
	Message     workconvv1.VisibleWorkMessageV1
	Publication workconvv1.PublicationScope
}

// AssistantPreview is the Messenger side of the visible preview (IMPL-083 phase 4 §5.3). Render builds the canonical message of a reply
// from the action's input set, its text and the render facts of the Work. Receipt binds that exact message to its input set and
// policy. The default UnavailableAssistantPreview refuses both, so no visible action is accepted without a receipt.
type AssistantPreview interface {
	// Render names the text identity, and the question identity of a question, that this use case assigned; the relay never computes them.
	Render(ctx context.Context, req workconvv1.ActRequest, kind workconvv1.WorkTextKind, text string, affect *workconvv1.RenderAffect, textID, questionID string) (AssistantRender, error)
	// Receipt presents the message rendered for the action req names.
	Receipt(ctx context.Context, req workconvv1.ActRequest, message workconvv1.VisibleWorkMessageV1) (workconvv1.PreviewReceipt, error)
}

// AssistantExpression applies an expression of the representative, a reaction, in the conversation and returns the receipt of the
// conversation (IMPL-083 phase 4 R1). A preview that implements it delivers reactions; without it a reaction is refused as unavailable.
type AssistantExpression interface {
	Expression(ctx context.Context, req workconvv1.ActRequest) (workconvv1.ActReceipt, error)
}

// UnavailableAssistantPreview is the preview of a Workcore without a Messenger relay. It refuses every visible message.
type UnavailableAssistantPreview struct{}

// Render refuses: the render facts of a reply come only from the relay.
func (UnavailableAssistantPreview) Render(context.Context, workconvv1.ActRequest, workconvv1.WorkTextKind, string, *workconvv1.RenderAffect, string, string) (AssistantRender, error) {
	return AssistantRender{}, ErrAssistantPreviewUnavailable
}

// Receipt refuses: a receipt is issued only for a message the relay has rendered.
func (UnavailableAssistantPreview) Receipt(context.Context, workconvv1.ActRequest, workconvv1.VisibleWorkMessageV1) (workconvv1.PreviewReceipt, error) {
	return workconvv1.PreviewReceipt{}, ErrAssistantPreviewUnavailable
}

// AssistantAct applies one native representative action of a live attempt: the semantic transition, its staged candidate and the
// receipt of the action (IMPL-083 phase 4 §4.6, §5.3). Its arguments are checked before any write, and the journal commits the action.
type AssistantAct struct {
	attempts AssistantActAttempts
	journal  AssistantFinalJournal
	preview  AssistantPreview
	delegate *AssistantDelegation
	clock    ports.Clock
	github   GitHubReader
	// refresh asks the host for the state of an attempt and journals the provider turn it attests; nil when no lane is wired.
	refresh func(context.Context, string) error
}

// WithNativeTurnRefresh lets a compact call reach an attempt whose provider turn the journal has not observed yet: the host
// attests its turn on the lane before the call is completed, so a call that races the lane's own status pass is not refused.
func (uc *AssistantAct) WithNativeTurnRefresh(refresh func(context.Context, string) error) *AssistantAct {
	uc.refresh = refresh
	return uc
}

// WithGitHub enables the representative's transient read through the signed Work bridge.
func (uc *AssistantAct) WithGitHub(github GitHubReader) *AssistantAct {
	uc.github = github
	return uc
}

// NewAssistantAct wires the action to the attempts it checks, the journal that commits it, the preview of its visible messages and
// the clock of its deadlines. Every argument is required, so a missing one refuses to build instead of failing an action later.
func NewAssistantAct(attempts AssistantActAttempts, journal AssistantFinalJournal, preview AssistantPreview, clock ports.Clock) (*AssistantAct, error) {
	if attempts == nil || journal == nil || preview == nil || clock == nil {
		return nil, workleasev1.ErrInvalid
	}
	return &AssistantAct{attempts: attempts, journal: journal, preview: preview, delegate: NewAssistantDelegation(journal, clock), clock: clock}, nil
}

// assistantText is the argument object of the visible actions. Kind names the reply of a preview only: "say" or "ask".
type assistantText struct {
	Kind      string `json:"kind,omitempty"`
	Text      string `json:"text"`
	Emotion   string `json:"emotion,omitempty"`
	Intensity int    `json:"intensity,omitempty"`
}

// Execute runs one action of a live attempt and returns its receipt. A refusal the representative can act on again is a receipt
// with its reason and writes nothing; a request that does not fit the attempt is an error and writes nothing either. A repeated
// action of the same key returns the receipt of the first one, as the journal replays it.
func (uc *AssistantAct) Execute(ctx context.Context, req workconvv1.ActRequest) (workconvv1.ActReceipt, error) {
	if err := req.Validate(); err != nil {
		return workconvv1.ActReceipt{}, err
	}
	start, err := uc.live(ctx, req)
	if err != nil {
		return workconvv1.ActReceipt{}, err
	}
	if req.Tool == workbridgev1.GitHubToolName {
		return uc.assistantGitHubRead(ctx, req)
	}
	// The tool must be one the attempt was frozen with; any other name is refused before a write.
	if start.Manifest == nil || !slices.Contains(start.Manifest.ToolNames, req.Tool) {
		return workconvv1.ActReceipt{}, workleasev1.ErrInvalid
	}
	digest, err := workleasev1.DigestOf(req)
	if err != nil {
		return workconvv1.ActReceipt{}, err
	}
	keyDigest, err := workleasev1.DigestOf(req.InputSet.ActionKey)
	if err != nil {
		return workconvv1.ActReceipt{}, err
	}
	env := settleEnv{ref: "assistant-" + req.Tool + ":" + keyDigest, origin: threadcore.OriginAgent, nowMs: nowMs(uc.clock)}
	switch req.Tool {
	case "delegate":
		return uc.delegate.Execute(ctx, req)
	case "preview":
		return uc.previewAction(ctx, req, digest)
	case "silent":
		return uc.journal.CommitAssistantFinal(ctx, req, nil, silentTransition(env))
	case "react":
		return uc.reactAction(ctx, req, digest, env)
	case "say":
		return uc.visibleAction(ctx, req, start, digest, workconvv1.WorkFinal, env)
	case "ask":
		return uc.visibleAction(ctx, req, start, digest, workconvv1.WorkQuestion, env)
	}
	return workconvv1.ActReceipt{}, workleasev1.ErrInvalid
}

// ExecuteCall runs one action the host forwarded in its compact form. The work core completes the full request from the journal of the
// attempt: the scope, the participant, the item, the context, the start digest and the input set. A call that names no journaled
// attempt, or another native turn of it, is refused as not live before any write.
func (uc *AssistantAct) ExecuteCall(ctx context.Context, call workconvv1.ActCall) (workconvv1.ActReceipt, error) {
	if err := call.Validate(); err != nil {
		return workconvv1.ActReceipt{}, err
	}
	set, found, err := uc.attempts.ReadAssistantSet(ctx, call.ExecutionRequestID)
	if err != nil {
		return workconvv1.ActReceipt{}, err
	}
	if found && set.ActionKey.NativeTurnID == "" && uc.refresh != nil {
		// The provider turn is learned from the host's attested status, never from the call itself.
		if err := uc.refresh(ctx, call.ExecutionRequestID); err != nil {
			return workconvv1.ActReceipt{}, err
		}
		if set, found, err = uc.attempts.ReadAssistantSet(ctx, call.ExecutionRequestID); err != nil {
			return workconvv1.ActReceipt{}, err
		}
	}
	if !found || set.ActionKey.NativeTurnID != call.NativeTurnID {
		return workconvv1.ActReceipt{}, ErrAssistantAttemptNotLive
	}
	start, _, _, err := uc.attempts.ReadAssistantStart(ctx, call.ExecutionRequestID)
	if err != nil {
		return workconvv1.ActReceipt{}, err
	}
	// The set digest does not cover the call id, so naming the call after the digest keeps the digest exact.
	set.ActionKey.CallID = call.CallID
	args := call.Arguments
	if call.Tool == "react" {
		args = reactionTarget(args, set)
	}
	return uc.Execute(ctx, workconvv1.ActRequest{
		Header: wire.V1(), Scope: start.Scope, AgentID: start.Participant.AgentID, ItemID: start.ItemID,
		ContextClass: start.Context.Class, MoodEpoch: start.Context.MoodEpoch, InputSet: set, StartDigest: start.RequestDigest,
		Tool: call.Tool, Arguments: args, Reaction: call.Reaction, Preview: call.Preview, ActionVersion: call.ActionVersion,
	})
}

// live reads the start of the action's attempt and proves it is a started attempt of the same Work, participant, item and context.
func (uc *AssistantAct) live(ctx context.Context, req workconvv1.ActRequest) (workleasev1.StartRequest, error) {
	id := req.InputSet.ActionKey.ExecutionRequestID
	start, _, pending, err := uc.attempts.ReadAssistantStart(ctx, id)
	if err != nil {
		return workleasev1.StartRequest{}, err
	}
	if pending || start.ExecutionRequestID != id || start.Scope != req.Scope || start.Participant.AgentID != req.AgentID ||
		start.ItemID != req.ItemID || start.RequestDigest != req.StartDigest || start.Context.Class != req.ContextClass ||
		start.Context.MoodEpoch != req.MoodEpoch {
		return workleasev1.StartRequest{}, ErrAssistantAttemptNotLive
	}
	return start, nil
}

// previewAction renders the reply named by the arguments and returns the receipt that binds it to the action's input set. It writes
// nothing: the receipt is what a later say or ask of the same message presents.
func (uc *AssistantAct) previewAction(ctx context.Context, req workconvv1.ActRequest, digest string) (workconvv1.ActReceipt, error) {
	if req.ActionVersion != workconvv1.AssistantActionVersion {
		return workconvv1.ActReceipt{}, workleasev1.ErrInvalid
	}
	args, err := parseAssistantText(req.Arguments)
	if err != nil {
		return workconvv1.ActReceipt{}, err
	}
	kind, err := previewKind(args.Kind)
	if err != nil {
		return workconvv1.ActReceipt{}, err
	}
	if err := args.check(kind); err != nil {
		return workconvv1.ActReceipt{}, err
	}
	rendered, err := uc.render(ctx, req, kind, args)
	if errors.Is(err, ErrAssistantPreviewUnavailable) {
		return assistantDenied(req, digest, "denied", "preview_unavailable"), nil
	}
	if err != nil {
		return workconvv1.ActReceipt{}, err
	}
	receipt, err := uc.preview.Receipt(ctx, req, rendered.Message)
	if errors.Is(err, ErrAssistantPreviewUnavailable) {
		return assistantDenied(req, digest, "denied", "preview_unavailable"), nil
	}
	if err != nil {
		return workconvv1.ActReceipt{}, err
	}
	if receipt.ActionKey != req.InputSet.ActionKey || receipt.InputSetRevision != req.InputSet.InputSetRevision || receipt.InputSetDigest != req.InputSet.Digest {
		return workconvv1.ActReceipt{}, workleasev1.ErrInvalid
	}
	out := workconvv1.ActReceipt{
		Header: wire.V1(), ActionKey: req.InputSet.ActionKey, InputSetRevision: req.InputSet.InputSetRevision,
		InputSetDigest: req.InputSet.Digest, RequestDigest: digest, Outcome: "applied", ActionVersion: req.ActionVersion, Preview: &receipt,
	}
	if err := out.Validate(); err != nil {
		return workconvv1.ActReceipt{}, err
	}
	return out, nil
}

// visibleAction commits a say or an ask. The action must carry the receipt of its own preview, and the message rendered now must be the
// one that receipt covers; a changed message is refused without a write.
func (uc *AssistantAct) visibleAction(ctx context.Context, req workconvv1.ActRequest, start workleasev1.StartRequest, digest string, kind workconvv1.WorkTextKind, env settleEnv) (workconvv1.ActReceipt, error) {
	args, err := parseAssistantText(req.Arguments)
	if err != nil {
		return workconvv1.ActReceipt{}, err
	}
	if args.Kind != "" {
		return workconvv1.ActReceipt{}, workleasev1.ErrInvalid
	}
	if err := args.check(kind); err != nil {
		return workconvv1.ActReceipt{}, err
	}
	if req.Preview == nil {
		return assistantDenied(req, digest, "denied", "preview_required"), nil
	}
	// The visible message carries the input set of the call that previewed it, so a say of another call renders the bytes the preview
	// covered (IMPL-083 phase 4 §5.3). The identity of the preview must still name this attempt, checked after the render, as before.
	renderReq := req
	if req.Preview.ActionKey.Valid() {
		renderReq.InputSet.ActionKey = req.Preview.ActionKey
	}
	rendered, err := uc.render(ctx, renderReq, kind, args)
	if errors.Is(err, ErrAssistantPreviewUnavailable) {
		return assistantDenied(req, digest, "denied", "preview_unavailable"), nil
	}
	if err != nil {
		return workconvv1.ActReceipt{}, err
	}
	if p := req.Preview.ActionKey; p.WorkID != req.InputSet.ActionKey.WorkID || p.ExecutionRequestID != req.InputSet.ActionKey.ExecutionRequestID ||
		p.NativeTurnID != req.InputSet.ActionKey.NativeTurnID {
		return assistantDenied(req, digest, "preview_mismatch", "render_changed"), nil
	}
	if !req.Preview.Matches(rendered.Message) {
		return assistantDenied(req, digest, "preview_mismatch", "render_changed"), nil
	}
	renderDigest, err := rendered.Message.RenderDigest()
	if err != nil {
		return workconvv1.ActReceipt{}, err
	}
	publication := rendered.Publication
	publication.WorkID, publication.ContainerID, publication.ConversationID = req.Scope.WorkID, req.Scope.ContainerID, req.Scope.ConversationID
	candidate := workconvv1.Candidate{
		PublicationScope: publication, ExecutionRequestID: req.InputSet.ActionKey.ExecutionRequestID, StopEpoch: start.StopEpoch,
		RenderDigest: renderDigest, Preview: *req.Preview, Payload: rendered.Message,
	}
	return uc.journal.CommitAssistantFinal(ctx, req, &candidate, visibleTransition(env, req, kind, args.Text))
}

// render asks the preview port for the canonical message of the reply and checks the parts this use case owns: the work, the item,
// the input set, the kind, the text and question identities, and the affect of the reply.
func (uc *AssistantAct) render(ctx context.Context, req workconvv1.ActRequest, kind workconvv1.WorkTextKind, args assistantText) (AssistantRender, error) {
	question := ""
	if kind == workconvv1.WorkQuestion {
		question = assistantQuestionID(req)
	}
	rendered, err := uc.preview.Render(ctx, req, kind, args.Text, args.affect(kind), assistantTextID(req), question)
	if err != nil {
		return AssistantRender{}, err
	}
	m := rendered.Message
	if m.Kind != kind || m.WorkID != req.Scope.WorkID || m.ConversationID != req.Scope.ConversationID || m.ItemID != req.ItemID ||
		m.InputSet.ActionKey != req.InputSet.ActionKey || m.InputSet.InputSetRevision != req.InputSet.InputSetRevision ||
		m.InputSet.Digest != req.InputSet.Digest || m.TextID != assistantTextID(req) || !sameAffect(m.Affect, args.affect(kind)) {
		return AssistantRender{}, workleasev1.ErrInvalid
	}
	if kind == workconvv1.WorkQuestion && m.QuestionID != assistantQuestionID(req) {
		return AssistantRender{}, workleasev1.ErrInvalid
	}
	return rendered, nil
}

// parseAssistantText decodes the argument object of a visible or preview action strictly.
func parseAssistantText(raw json.RawMessage) (assistantText, error) {
	var args assistantText
	if workleasev1.StrictJSON(raw, &args) != nil {
		return assistantText{}, workleasev1.ErrInvalid
	}
	return args, nil
}

// previewKind maps the kind named in a preview to the kind of its reply.
func previewKind(kind string) (workconvv1.WorkTextKind, error) {
	switch kind {
	case "say":
		return workconvv1.WorkFinal, nil
	case "ask":
		return workconvv1.WorkQuestion, nil
	}
	return "", workleasev1.ErrInvalid
}

// check bounds the text and rejects the affect of a reply that carries none.
func (a assistantText) check(kind workconvv1.WorkTextKind) error {
	if a.Text == "" || len(a.Text) > workleasev1.MaxTextBytes || !utf8.ValidString(a.Text) {
		return workleasev1.ErrInvalid
	}
	if kind == workconvv1.WorkQuestion && (a.Emotion != "" || a.Intensity != 0) {
		return workleasev1.ErrInvalid
	}
	return nil
}

// affect is the affect/v1 of a final reply, and nil for a question.
func (a assistantText) affect(kind workconvv1.WorkTextKind) *workconvv1.RenderAffect {
	if kind != workconvv1.WorkFinal {
		return nil
	}
	return &workconvv1.RenderAffect{Version: "affect/v1", Intensity: a.Intensity, Emotion: a.Emotion}
}

// sameAffect reports whether two affects are equal, both absent included.
func sameAffect(a, b *workconvv1.RenderAffect) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// assistantTextID names the visible text of an input set. A preview and the action that sends its text name the same set digest, so
// the identity does not depend on the call that carried them.
func assistantTextID(req workconvv1.ActRequest) string {
	return workids.ItemID("assistant-text:" + req.InputSet.Digest)
}

// assistantQuestionID names the question an ask opens for an input set, under the same rule as assistantTextID.
func assistantQuestionID(req workconvv1.ActRequest) string {
	return workids.ItemID("assistant-question:" + req.InputSet.Digest)
}

// assistantDenied is the receipt of an action that wrote nothing: its outcome and a reason the representative can act on.
func assistantDenied(req workconvv1.ActRequest, digest, outcome, reason string) workconvv1.ActReceipt {
	return workconvv1.ActReceipt{
		Header: wire.V1(), ActionKey: req.InputSet.ActionKey, InputSetRevision: req.InputSet.InputSetRevision,
		InputSetDigest: req.InputSet.Digest, RequestDigest: digest, Outcome: outcome, Reason: reason, ActionVersion: req.ActionVersion,
	}
}

// reactAction puts the reaction on its message in the conversation first and then closes the semantic step, as a silent turn does
// (IMPL-083 phase 4 R1): a reaction can be the whole answer. The conversation keeps the receipt of the action under its key, so a repeated
// call finds the same receipt there, and a reaction the conversation refuses closes nothing. A reaction the conversation applied stays
// when the step cannot close, such as after a newer input: it marks the message it answered, and the representative goes on.
func (uc *AssistantAct) reactAction(ctx context.Context, req workconvv1.ActRequest, digest string, env settleEnv) (workconvv1.ActReceipt, error) {
	var args struct {
		MessageID string `json:"messageId"`
		Emoji     string `json:"emoji"`
	}
	if workleasev1.StrictJSON(req.Arguments, &args) != nil || !workleasev1.ValidIDs(args.MessageID) || args.Emoji == "" ||
		req.ContextClass == workleasev1.ReactionOnly && req.Reaction == nil {
		return workconvv1.ActReceipt{}, workleasev1.ErrInvalid
	}
	expression, ok := uc.preview.(AssistantExpression)
	if !ok {
		return assistantDenied(req, digest, "denied", "expression_unavailable"), nil
	}
	receipt, err := expression.Expression(ctx, req)
	if errors.Is(err, ErrAssistantPreviewUnavailable) {
		return assistantDenied(req, digest, "denied", "expression_unavailable"), nil
	}
	if err != nil {
		return workconvv1.ActReceipt{}, err
	}
	if !receipt.Matches(req) {
		return workconvv1.ActReceipt{}, workleasev1.ErrInvalid
	}
	if receipt.Outcome != "applied" {
		return receipt, nil
	}
	return uc.journal.CommitAssistantFinal(ctx, req, nil, silentTransition(env))
}

// reactionTarget names the message a reaction answers when the call names none: the newest message of the input set that has a
// source, which is the owner's message the representative answers.
func reactionTarget(args json.RawMessage, set workleasev1.InputSetReceipt) json.RawMessage {
	var fields map[string]json.RawMessage
	if json.Unmarshal(args, &fields) != nil || fields == nil {
		return args
	}
	if _, named := fields["messageId"]; named {
		return args
	}
	for _, input := range slices.Backward(set.Inputs) {
		id := input.SourceMessageID
		if !workleasev1.ValidIDs(id) {
			continue
		}
		raw, err := json.Marshal(id)
		if err != nil {
			return args
		}
		fields["messageId"] = raw
		out, err := json.Marshal(fields)
		if err != nil {
			return args
		}
		return out
	}
	return args
}

// silentTransition closes a semantic step that shows nothing: a silent turn or a reaction without text.
func silentTransition(env settleEnv) workstate.Transition {
	return settled(env, func(st work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return st, nil, nil, nil
	})
}

// visibleTransition is the one domain step of a visible action: a result of the item for a final, a question of the attempt for an ask.
func visibleTransition(env settleEnv, req workconvv1.ActRequest, kind workconvv1.WorkTextKind, text string) workstate.Transition {
	execution := req.InputSet.ActionKey.ExecutionRequestID
	question := assistantQuestionID(req)
	return settled(env, func(st work.State) (work.State, []work.Event, []work.Outgoing, error) {
		if kind == workconvv1.WorkQuestion {
			return st.Ask(work.AskInput{CommandRef: env.ref, Origin: env.origin, ExecutionRequestID: execution, QuestionID: question, Text: text, NowMs: env.nowMs})
		}
		return st.RecordResult(work.RecordResultInput{CommandRef: env.ref, Origin: env.origin, ExecutionRequestID: execution, Text: text})
	})
}
