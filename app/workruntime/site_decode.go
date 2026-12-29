package workruntime

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/workids"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// The arguments of the site operations (IMPL-067 B3b, F1, F6 and F7) are the wire structs of package workbridgev1, the
// same structs Core decodes on intake and stores, so a command Core accepted decodes here with the same field names.
// A site command names only what exists: the ids of the items and messages that the operation creates are derived
// from the command reference "site:"+command id, the reference that keys its receipt.

// invalidSite returns a refusal that matches work.ErrInvalid, so the site path reports it with the code invalid.
func invalidSite(format string, args ...any) error {
	return fmt.Errorf("%w: %s", work.ErrInvalid, fmt.Sprintf(format, args...))
}

// decodeSiteArgs decodes the arguments of one site operation into v. The arguments are one JSON object of at most
// workbridgev1.MaxCommandArgsBytes bytes with no field the operation does not declare; an absent or null object is
// empty. The error never carries the argument text.
func decodeSiteArgs(raw json.RawMessage, v any) error {
	if len(raw) > workbridgev1.MaxCommandArgsBytes {
		return invalidSite("arguments are longer than %d bytes", workbridgev1.MaxCommandArgsBytes)
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return invalidSite("arguments do not fit the operation")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return invalidSite("arguments carry data after the object")
	}
	return nil
}

// hasArgument reports whether the argument object raw carries the member name with a value other than null. It is
// for the one argument that must be present even when it is zero.
func hasArgument(raw json.RawMessage, name string) bool {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(raw, &members); err != nil {
		return false
	}
	v, ok := members[name]
	return ok && !bytes.Equal(bytes.TrimSpace(v), []byte("null"))
}

// namesMember reports whether the argument object raw carries the member name, whatever its value: a string, an empty
// one and null alike. The member is found by the decoder itself, which matches names without regard to letter case, so
// every spelling the typed decode would take for the field is found too. It is for the member whose absence means
// something other than any value of it. Raw that is not an object names nothing; the typed decode refuses it.
func namesMember(raw json.RawMessage, name string) bool {
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(bytes.TrimSpace(raw), &probe); err != nil {
		return false
	}
	for member := range probe {
		if strings.EqualFold(member, name) {
			return true
		}
	}
	return false
}

// checkSiteID refuses an id argument that is empty or longer than workbridgev1.MaxIDBytes. An empty id is refused
// only when required is true.
func checkSiteID(name, id string, required bool) error {
	if id == "" {
		if required {
			return invalidSite("argument %s is required", name)
		}
		return nil
	}
	if len(id) > workbridgev1.MaxIDBytes {
		return invalidSite("argument %s is longer than %d bytes", name, workbridgev1.MaxIDBytes)
	}
	return nil
}

// checkSiteText refuses a text argument longer than workbridgev1.MaxTextBytes, and an empty one when required is true.
func checkSiteText(name, text string, required bool) error {
	if text == "" && required {
		return invalidSite("argument %s is required", name)
	}
	if len(text) > workbridgev1.MaxTextBytes {
		return invalidSite("argument %s is longer than %d bytes", name, workbridgev1.MaxTextBytes)
	}
	return nil
}

// replyInput turns the reply block of an accept_message into the context the state keeps and the facts of the reply resources the
// computer fetches (the files of the replied message Core registered, which carry an id). A block out of its contract is refused for
// good. No block is no context and no resources.
func replyInput(b *workbridgev1.ReplyBlock) (*work.ReplyContext, []work.MessageFileFacts, error) {
	if b == nil {
		return nil, nil, nil
	}
	if !b.Valid() {
		return nil, nil, invalidSite("argument reply is out of its contract")
	}
	rc := &work.ReplyContext{More: b.More, FileCounts: b.FileCounts, HeaderOnly: b.HeaderOnly}
	var resources []work.MessageFileFacts
	for i, e := range b.Entries {
		out := work.ReplyEntry{
			ID: e.ID, State: e.State, Revision: e.Revision, Digest: e.Digest, AuthorKind: e.AuthorKind, AuthorLabel: e.AuthorLabel, Own: e.Own,
			Format: e.Format, Excerpt: e.Excerpt, Truncated: e.Truncated, FilesMore: e.FilesMore,
		}
		for _, f := range e.Files {
			out.Files = append(out.Files, work.ReplyFile{Name: f.Name, ContentType: f.ContentType, Bytes: f.Bytes, BindingKey: f.BindingKey, Ordinal: f.Ordinal, ID: f.ID})
			if i == 0 && f.ID != "" {
				resources = append(resources, work.MessageFileFacts{ID: f.ID, Name: f.Name, ContentType: f.ContentType, Bytes: f.Bytes, SHA256: f.SHA256})
			}
		}
		rc.Entries = append(rc.Entries, out)
	}
	return rc, resources, nil
}

// siteInput decodes the arguments of op for the command reference ref, which is "site:"+command id, and returns the
// input value of package work. The command reference, the origin and the actor are set by the command use case. The
// site operation rebind is not an input of package work and is handled by SiteCommands.
func siteInput(op, ref string, raw json.RawMessage) (any, error) {
	if err := checkSiteID("commandRef", ref, true); err != nil {
		return nil, err
	}
	switch op {
	case workbridgev1.OpAcceptMessage:
		var a workbridgev1.AcceptMessageArgs
		if err := decodeSiteArgs(raw, &a); err != nil {
			return nil, err
		}
		// A message of files alone has no text; the text of a message that has files is optional (IMPL-071 P7).
		if err := errors.Join(checkSiteText("text", a.Text, len(a.Files) == 0), checkSiteID("addressedTo", a.AddressedTo, false),
			checkSiteID("replyToQuestionId", a.ReplyToQuestionID, false), checkSiteID("authorId", a.AuthorID, false)); err != nil {
			return nil, err
		}
		// The files of a message are kept pending in the journal of the work, with the text, and the computer fetches them afterwards
		// (IMPL-071 P7, stage 4): the text is accepted whatever becomes of a file.
		if len(a.Files) > workbridgev1.MaxMessageFiles {
			return nil, invalidSite("argument files holds more than %d files", workbridgev1.MaxMessageFiles)
		}
		var files []work.MessageFileFacts
		for _, f := range a.Files {
			facts := work.MessageFileFacts{ID: f.ID, Name: f.Name, ContentType: f.ContentType, Bytes: f.Bytes, SHA256: f.SHA256}
			if f.Voice != nil {
				facts.VoiceDurationMs, facts.VoiceOwn = f.Voice.DurationMs, f.Voice.Own
			}
			files = append(files, facts)
		}
		reply, replyFiles, err := replyInput(a.Reply)
		if err != nil {
			return nil, err
		}
		// A member that is present must name an author: null and "" are no author, not the absence of one, which would
		// make the owner the actor.
		if a.AuthorID == "" && namesMember(raw, "authorId") {
			return nil, invalidSite("argument authorId is empty")
		}
		// AuthorID is the human author of a delegated message (D-114); the site command then runs under it. Only an
		// absent member leaves the field empty and the owner of the work stays the actor.
		return work.AcceptMessageInput{
			ItemID: workids.ItemID(ref), MessageID: workids.MessageID(ref), Text: a.Text,
			AddressedTo: a.AddressedTo, ReplyToQuestionID: a.ReplyToQuestionID, AuthorID: a.AuthorID, Files: files, Reply: reply, ReplyFiles: replyFiles,
		}, nil
	case workbridgev1.OpAnswer:
		var a workbridgev1.AnswerArgs
		if err := decodeSiteArgs(raw, &a); err != nil {
			return nil, err
		}
		if err := errors.Join(checkSiteID("questionId", a.QuestionID, true), checkSiteText("text", a.Text, true)); err != nil {
			return nil, err
		}
		if namesMember(raw, "sourceSheetId") && a.SourceSheetID != a.QuestionID {
			return nil, invalidSite("argument sourceSheetId must identify the answered question")
		}
		return work.AnswerInput{QuestionID: a.QuestionID, AnswerMessageID: workids.MessageID(ref), Text: a.Text, SourceSheetID: a.SourceSheetID}, nil
	case workbridgev1.OpAssign:
		var a workbridgev1.AssignArgs
		if err := decodeSiteArgs(raw, &a); err != nil {
			return nil, err
		}
		// Core stores expectedRevision on every assign, so a missing member can only come from outside Core; the
		// zero value of the field cannot tell the two apart, so the presence is checked on the object.
		if !hasArgument(raw, "expectedRevision") || a.ExpectedRevision < 0 {
			return nil, invalidSite("argument expectedRevision is required and not negative")
		}
		if err := errors.Join(checkSiteID("itemId", a.ItemID, true), checkSiteID("assigneeId", a.AssigneeID, true)); err != nil {
			return nil, err
		}
		return work.AssignInput{ItemID: a.ItemID, AssigneeID: a.AssigneeID, ExpectedRevision: a.ExpectedRevision}, nil
	case workbridgev1.OpRetryItem:
		var a workbridgev1.RetryItemArgs
		if err := decodeSiteArgs(raw, &a); err != nil {
			return nil, err
		}
		if !hasArgument(raw, "expectedRevision") || a.ExpectedRevision < 0 {
			return nil, invalidSite("argument expectedRevision is required and not negative")
		}
		if err := checkSiteID("itemId", a.ItemID, true); err != nil {
			return nil, err
		}
		return work.RetryItemInput{ItemID: a.ItemID, ExpectedRevision: a.ExpectedRevision}, nil
	case workbridgev1.OpClarify:
		var a workbridgev1.ClarifyArgs
		if err := decodeSiteArgs(raw, &a); err != nil {
			return nil, err
		}
		if err := errors.Join(checkSiteID("messageId", a.MessageID, true), checkSiteID("replyToQuestionId", a.ReplyToQuestionID, false),
			checkSiteID("addressedTo", a.AddressedTo, false)); err != nil {
			return nil, err
		}
		if (a.ReplyToQuestionID == "") == (a.AddressedTo == "") {
			return nil, invalidSite("exactly one of replyToQuestionId and addressedTo is required")
		}
		return work.ClarifyInput{
			MessageID: a.MessageID, ReplyToQuestionID: a.ReplyToQuestionID, AddressedTo: a.AddressedTo,
			ItemID: workids.ItemID(ref),
		}, nil
	case workbridgev1.OpStop:
		var a workbridgev1.StopArgs
		if err := decodeSiteArgs(raw, &a); err != nil {
			return nil, err
		}
		if err := checkSiteID("itemId", a.ItemID, true); err != nil {
			return nil, err
		}
		return work.StopInput{ItemID: a.ItemID}, nil
	case workbridgev1.OpStopWork:
		var a workbridgev1.StopWorkArgs
		if err := decodeSiteArgs(raw, &a); err != nil {
			return nil, err
		}
		return work.StopWorkInput{}, nil
	case workbridgev1.OpProjectCondition:
		var a workbridgev1.ProjectConditionArgs
		if err := decodeSiteArgs(raw, &a); err != nil {
			return nil, err
		}
		if !a.Valid() {
			return nil, invalidSite("invalid project condition key or action")
		}
		return a, nil
	case workbridgev1.OpMoreReview:
		var a workbridgev1.MoreReviewArgs
		if err := decodeSiteArgs(raw, &a); err != nil {
			return nil, err
		}
		if err := checkSiteID("itemId", a.ItemID, true); err != nil {
			return nil, err
		}
		// The fix of the round is named after the command, so a redelivered command names the same fix.
		return work.MoreReviewInput{ItemID: a.ItemID, FixItemID: "fix-" + ref + "/more"}, nil
	case workbridgev1.OpAcceptResult:
		var a workbridgev1.AcceptResultArgs
		if err := decodeSiteArgs(raw, &a); err != nil {
			return nil, err
		}
		if err := checkSiteID("itemId", a.ItemID, true); err != nil {
			return nil, err
		}
		return work.AcceptResultInput{ItemID: a.ItemID}, nil
	case workbridgev1.OpReconcile:
		return reconcileInput(raw)
	case workbridgev1.OpResumeWork:
		// The owner lifts the hold of the work before its time (OQ-34); the arguments are the empty object.
		var a workbridgev1.ResumeWorkArgs
		if err := decodeSiteArgs(raw, &a); err != nil {
			return nil, err
		}
		return work.ResumeWorkInput{}, nil
	case workbridgev1.OpPauseCooperator:
		// The owner pauses the cooperator of the work; the arguments are the empty object.
		var a workbridgev1.PauseCooperatorArgs
		if err := decodeSiteArgs(raw, &a); err != nil {
			return nil, err
		}
		return work.PauseCooperatorInput{}, nil
	case workbridgev1.OpResumeCooperator:
		var a workbridgev1.ResumeCooperatorArgs
		if err := decodeSiteArgs(raw, &a); err != nil {
			return nil, err
		}
		return work.ResumeCooperatorInput{}, nil
	}
	return nil, invalidSite("operation %q is not a site operation", op)
}

// reconcileInput decodes the arguments of a reconciliation and checks its finding and bounds.
func reconcileInput(raw json.RawMessage) (any, error) {
	var a workbridgev1.ReconcileArgs
	if err := decodeSiteArgs(raw, &a); err != nil {
		return nil, err
	}
	finding := work.ReconcileFinding(a.Finding)
	switch finding {
	case work.FindingHappened, work.FindingNotHappened, work.FindingFailed:
	default:
		return nil, invalidSite("argument finding is not a finding of reconciliation")
	}
	if len(a.Evidence) > workbridgev1.MaxEvidenceItems {
		return nil, invalidSite("evidence has more than %d values", workbridgev1.MaxEvidenceItems)
	}
	errs := []error{
		checkSiteID("itemId", a.ItemID, true), checkSiteID("executionRequestId", a.ExecutionRequestID, true),
		checkSiteText("text", a.Text, false),
	}
	for _, v := range a.Evidence {
		if v == "" || len(v) > workbridgev1.MaxEvidenceBytes {
			errs = append(errs, invalidSite("evidence values are 1 to %d bytes", workbridgev1.MaxEvidenceBytes))
		}
	}
	if len(a.Reason) > workbridgev1.MaxReasonBytes {
		errs = append(errs, invalidSite("argument reason is longer than %d bytes", workbridgev1.MaxReasonBytes))
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return work.ReconcileInput{
		ItemID: a.ItemID, ExecutionRequestID: a.ExecutionRequestID, Finding: finding,
		Text: a.Text, Evidence: a.Evidence, Reason: a.Reason,
	}, nil
}

// serviceID reports whether id belongs to a service actor: "system:" names the platform (the duty author among them) and
// "host:" the owner of a work that a computer created on its own. A delegated author is a person, never one of them.
func serviceID(id string) bool {
	return strings.HasPrefix(id, "system:") || strings.HasPrefix(id, "host:")
}

// siteActor returns the actor a site command runs under. It is the owner of the work, except for the message of a
// delegated author (D-114): accept_message with an authorId runs under that person, so the message is recorded with
// the real author. Accepting a result, stopping and clarifying stay with the owner. A delegated author must be a
// valid person id: not empty, not longer than workbridgev1.MaxIDBytes, not a participant, an agent or the
// representative of the work, and not a service id.
func siteActor(w work.Work, op any) (string, error) {
	in, ok := op.(work.AcceptMessageInput)
	if !ok || in.AuthorID == "" || in.AuthorID == w.OwnerID {
		return w.OwnerID, nil
	}
	id := in.AuthorID
	if len(id) > workbridgev1.MaxIDBytes || !utf8.ValidString(id) || strings.TrimSpace(id) == "" {
		return "", invalidSite("argument authorId is not a valid author")
	}
	if id == w.RepresentativeID {
		return "", invalidSite("argument authorId names a participant of the work")
	}
	for _, p := range w.Participants {
		if id == p.ID || id == p.AgentID {
			return "", invalidSite("argument authorId names a participant of the work")
		}
	}
	if err := refuseReserved(id); err != nil {
		return "", err
	}
	if serviceID(id) {
		return "", invalidSite("argument authorId names a service actor")
	}
	return id, nil
}
