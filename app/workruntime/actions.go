package workruntime

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/richtext"
	"github.com/shanja-glinka/agent-threads/services/main/internal/app/workids"
	"github.com/shanja-glinka/agent-threads/services/main/internal/app/workprojection"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/agentsheet"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/attachment"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// errActionOutput marks the output of a run that was sent with the action schema and does not pass the checks of an
// action: it is not JSON of the schema, its kind is unknown, or a bound of the action is exceeded (B4 N1). It is
// never returned to a caller: it makes the attempt fail with work.ReasonInvalidActionOutput.
var errActionOutput = errors.New("workruntime: invalid action output")

// maxActionBytes bounds the output of a run that the local core parses as an action: the largest text of an action, a
// list of the largest parts, the messages of the turn and the framing of the JSON. A longer output is invalid before it
// is parsed.
const maxActionBytes = (work.MaxDelegatedParts+4)*(work.MaxTextBytes+1024) + work.MaxMessagesPerTurn*(work.MaxMessageBytes+1024)

// maxReconsiderSeconds bounds the reconsideration a wait may ask for, so the time in milliseconds cannot overflow. The
// work holds the wait within its own limits (a day by default) whatever is asked.
const maxReconsiderSeconds = 366 * 24 * 3600

const maxAcceptedParts = 12

// reportTransition returns the transition that records a succeeded report of an execution request. A run that was
// sent without the action schema reports plain text, which is a submit. A run that was sent with it reports the JSON
// of one workbridgev1.Action, which becomes the operation of the domain whose actor is the participant of the attempt
// (the domain checks the attempt and its generation). Output that does not pass the checks, and an action that the
// domain refuses, fail the attempt as work.ReasonInvalidActionOutput with the raw output kept as history, so the
// attempt never stays open on a report the runtime has consumed (B4 N1); the attempt keeps the code of a refusal of the domain
// (work.RefusalCode), which the next turn shows the model. The one refusal that is not an invalid output is
// observe_repeat on a coordination turn: that turn ends as an idle one (idleObserveTurn, F-010).
//
// nowMs is the time of the report in milliseconds from the clock of the host. Only the wait action needs it, to hold
// its reconsideration time; zero means the report carries none, and a wait is then an invalid action.
func reportTransition(ref string, rep workstate.ExecutionReport, nowMs int64, trees map[string]work.AcceptanceTree, facts *projectFacts) workstate.Transition {
	id := rep.ExecutionRequestID
	return func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		snap, known := s.AttemptSnapshot(id)
		if !known || !snap.Schema {
			return recordText(s, ref, id, rep.Result, agentEvidence(rep.Evidence), true)
		}
		act, err := parseAction(rep.Result)
		act.Evidence = agentEvidence(act.Evidence)
		if err == nil {
			err = allowedBySchema(snap.SchemaKind, act)
		}
		if err == nil && s.ResultDisposition(id) != threadcore.DispositionJudge {
			// The attempt is not the current one: it ended, its item is stopping or stopped, or the work moved past it. What
			// it reports is history and changes nothing else, so no action of the output is applied, whichever it is: an
			// assignment, the acceptance of a part, a message, an observation or a status would act for a turn the work no
			// longer has (K124). A plain submit is kept as the result of the attempt, as it was; any other output is kept
			// as the raw output of a failed attempt.
			return lateReport(s, ref, id, act, rep)
		}
		if err == nil {
			next, evs, outs, aerr := applyProjectAction(s, ref, id, act, nowMs, work.AcceptancePageCoverage{TreeFixed: rep.TreeFixed, TreeDigest: rep.TreeDigest, Trees: trees}, *facts)
			if aerr == nil {
				return next, evs, outs, nil
			}
			err = aerr
		}
		if !errors.Is(err, errActionOutput) && !work.IsRefusal(err) {
			return s, nil, nil, err
		}
		// The reason stays invalid_action_output (S1 and the turns the model answered read it as before); the code of a
		// refusal of the domain goes with it, so the next turn shows the model why its action was refused. A code the work
		// does not keep is left out rather than failing the report.
		code := work.RefusalCode(err)
		if !work.KnownRefusalCode(code) {
			code = ""
		}
		return s.FailAttempt(work.FailAttemptInput{
			CommandRef: ref, Origin: reportOrigin, ExecutionRequestID: id, Outcome: work.OutcomeFailed,
			Reason: work.ReasonInvalidActionOutput, Raw: rep.Result, RefusalCode: code,
		})
	}
}

// lateReport records the output of an attempt that is no longer current, as history and without applying its action (see
// reportTransition). A submit without messages is the result of the attempt; the domain keeps it apart from the item, as it
// keeps every late result. Any other output is kept as the raw output of the attempt, which the domain records without
// changing the item.
func lateReport(s work.State, ref, id string, act workbridgev1.Action, rep workstate.ExecutionReport) (work.State, []work.Event, []work.Outgoing, error) {
	if act.Action == workbridgev1.ActionSubmit && len(act.Messages) == 0 {
		return recordText(s, ref, id, act.Text, act.Evidence, false)
	}
	return s.FailAttempt(work.FailAttemptInput{
		CommandRef: ref, Origin: reportOrigin, ExecutionRequestID: id, Outcome: work.OutcomeFailed,
		Reason: work.ReasonInvalidActionOutput, Raw: rep.Result,
	})
}

// recordText records the text of a result for the attempt. The result of a role that has a reviewer also names the
// review item it creates, derived from the command reference, so a replay of the same report names the same item.
// plain marks the text as the unstructured output of a run sent without the schema.
func recordText(s work.State, ref, id, text string, evidence []string, plain bool) (work.State, []work.Event, []work.Outgoing, error) {
	return recordResult(s, work.RecordResultInput{CommandRef: ref, Origin: reportOrigin, ExecutionRequestID: id, Text: text, Evidence: evidence, PlainText: plain})
}

// recordResult records the result that in describes for the attempt it names, with the review item a role that has a reviewer needs.
func recordResult(s work.State, in work.RecordResultInput) (work.State, []work.Event, []work.Outgoing, error) {
	id, ref := in.ExecutionRequestID, in.CommandRef
	if s.NeedsReview(id) {
		in.ReviewItemID = workids.Derived("rev-", ref)
	}
	return s.RecordResult(in)
}

// parseAction decodes the output of a run that was sent with the schema. It must be one JSON object that declares
// only the fields of workbridgev1.Action; anything else is errActionOutput. The bound of the whole output is
// checked first, then the action (checkAction), and the action that is returned carries only the fields of its kind
// (normalizeAction).
func parseAction(output string) (workbridgev1.Action, error) {
	return parseActionFiles(output, false)
}

// parseSkillAction decodes the action of a prepare call of the native route: as parseAction, and the files the host of the computer
// resolved may be attached to a submit and an ask. A file entry that is not in the host form is invalid (checkActionFiles).
func parseSkillAction(output string) (workbridgev1.Action, error) {
	return parseActionFiles(output, true)
}

func parseActionFiles(output string, allowFiles bool) (workbridgev1.Action, error) {
	var act workbridgev1.Action
	if len(output) > maxActionBytes {
		return act, fmt.Errorf("%w: the output is longer than %d bytes", errActionOutput, maxActionBytes)
	}
	dec := json.NewDecoder(bytes.NewReader([]byte(output)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&act); err != nil {
		return act, fmt.Errorf("%w: the output is not one action object", errActionOutput)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return act, fmt.Errorf("%w: data after the action", errActionOutput)
	}
	if err := checkAction(act); err != nil {
		return act, err
	}
	if err := checkActionFiles(act, allowFiles); err != nil {
		return act, err
	}
	sheet, err := canonicalSheet(act)
	if err != nil {
		return act, err
	}
	act.Sheet = sheet
	act = normalizeAction(act)
	if err := checkRichAction(act); err != nil {
		return act, err
	}
	return act, nil
}

// storable reports whether a string of an action can be stored in the journal and projected by Core: valid UTF-8 and no
// NUL, the rule of workprojection (a payload with a NUL is refused as a whole and the projection of the work stops, Assignment).
// It is checked before the turn is applied, so a bad string makes the whole output an invalid action and no part of the
// turn is kept.
func storable(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsRune(s, 0)
}

// checkAction checks an action before it is matched to an operation of the domain (B4 N1): the bounds of every field
// first, then the kind, then the fields that the kind needs. The bounds apply to all fields, also to the ones that
// the kind does not use, so an oversized or non-text value is invalid wherever it stands.
//
// Fields that belong to another kind are not an error: the strict structured output of both executors requires every
// property of the schema, so a real run fills the unused ones with prose (a live Codex run of IMPL-067 B4 answered a
// delegate with remarks and every submit with remarks equal to text). The action field alone decides the meaning;
// normalizeAction drops the other fields. What stays invalid is a missing field that the kind needs: a submit
// without text, an ask without a question, a delegate without parts, a handover proposal without a recipient and a
// verdict action without a verdict. Domain rules that need the state (depth of delegation, number of dependencies,
// roles of the target, the value of the verdict) are checked by the domain.
func checkAction(a workbridgev1.Action) error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", errActionOutput, fmt.Sprintf(format, args...))
	}
	for _, t := range []string{a.Text, a.Question, a.Remarks, a.Verdict, a.Reason} {
		if len(t) > work.MaxTextBytes || !storable(t) {
			return bad("a text is longer than %d bytes or not text", work.MaxTextBytes)
		}
	}
	if a.Understanding != nil {
		if _, err := work.ComposeUnderstanding(work.Understanding(*a.Understanding)); err != nil {
			return bad("%s", err)
		}
	}
	if a.Audience != "" && a.Audience != workbridgev1.AudienceOwner && a.Audience != workbridgev1.AudienceTeam {
		return bad("audience must be owner or team")
	}
	for _, id := range []string{a.AddressedTo, a.HandoverTo, a.QuestionID, a.RequestMessageID, a.ItemID} {
		if len(id) > workv1.MaxIDBytes || !storable(id) {
			return bad("an id is longer than %d bytes or not text", workv1.MaxIDBytes)
		}
	}
	if err := checkOptions(a.Options); err != nil {
		return err
	}
	if err := checkSheet(a); err != nil {
		return err
	}
	if len(a.Condition) > work.MaxConditionBytes || !storable(a.Condition) {
		return bad("a condition is longer than %d bytes or not text", work.MaxConditionBytes)
	}
	if a.SinceSeq < 0 || a.BasisSeq < 0 {
		return bad("a sequence number is negative")
	}
	if a.ReconsiderAfterSeconds < 0 || a.ReconsiderAfterSeconds > maxReconsiderSeconds {
		return bad("a reconsideration of %d seconds is out of its bounds", a.ReconsiderAfterSeconds)
	}
	if err := checkMessages(a.Messages); err != nil {
		return err
	}
	if len(a.Evidence) > work.MaxEvidenceItems {
		return bad("%d evidence values, more than %d", len(a.Evidence), work.MaxEvidenceItems)
	}
	for _, e := range a.Evidence {
		if len(e) > work.MaxEvidenceBytes || !storable(e) {
			return bad("an evidence value is longer than %d bytes or not text", work.MaxEvidenceBytes)
		}
	}
	if len(a.Parts) > work.MaxDelegatedParts {
		return bad("%d parts, more than %d", len(a.Parts), work.MaxDelegatedParts)
	}
	for i, p := range a.Parts {
		if len(p.Goal) > work.MaxTextBytes || len(p.AssigneeID) > workv1.MaxIDBytes || len(p.Role) > work.MaxRoleKeyBytes ||
			!storable(p.Goal) || !storable(p.AssigneeID) || !storable(p.Role) {
			return bad("a part is out of its bounds")
		}
		if len(p.After)+len(p.AfterItems) > work.MaxAfter {
			return bad("part %d follows %d parts, more than %d", i, len(p.After)+len(p.AfterItems), work.MaxAfter)
		}
		for _, id := range p.AfterItems {
			if id == "" || len(id) > workv1.MaxIDBytes || !storable(id) {
				return bad("part %d follows an id that is empty, longer than %d bytes or not text", i, workv1.MaxIDBytes)
			}
		}
		for _, n := range p.After {
			if n < 0 || n >= i {
				return bad("part %d follows part %d, which is not a part listed before it", i, n)
			}
		}
	}
	if err := checkAssignments(a); err != nil {
		return err
	}
	if err := checkDecisionFields(a); err != nil {
		return err
	}
	if err := checkEngineerAction(a); err != nil {
		return err
	}
	if err := checkReturnGrounds(a); err != nil {
		return err
	}
	if err := checkHandoffFields(a.Handoff); err != nil {
		return err
	}
	missing := func(what string) error { return bad("a %s action has no %s", a.Action, what) }
	switch a.Action {
	case workbridgev1.ActionSubmit:
		if a.Text == "" {
			return missing("text")
		}
	case workbridgev1.ActionAsk:
		if a.Question == "" {
			return missing("question")
		}
	case workbridgev1.ActionRelayQuestion, workbridgev1.ActionDismissQuestion:
		if a.QuestionID == "" {
			return missing("question")
		}
	case workbridgev1.ActionLeadProject:
		if a.Text == "" {
			return missing("reason in text")
		}
		if a.ProjectMode != workbridgev1.ProjectModeFinite && a.ProjectMode != workbridgev1.ProjectModeContinuous {
			return missing("projectMode, finite or continuous")
		}
	case workbridgev1.ActionRouteOwnerMessage:
		if a.RequestMessageID == "" {
			return missing("owner message")
		}
		if a.Question != "" && a.QuestionID == "" {
			return missing("question for the incomplete answer")
		}
	case workbridgev1.ActionDelegate:
		if len(a.Parts) == 0 {
			return missing("parts")
		}
	case workbridgev1.ActionProposeHandover:
		if a.HandoverTo == "" {
			return missing("recipient")
		}
	case workbridgev1.ActionReviewVerdict:
		if a.Verdict == "" {
			return missing("verdict")
		}
	case workbridgev1.ActionAcceptHandover:
	case workbridgev1.ActionReleaseBox:
	case workbridgev1.ActionNoteDecision:
		if a.Text == "" {
			return missing("text")
		}
	case workbridgev1.ActionReviseDecisions:
		if len(a.Remove) == 0 && len(a.Add) == 0 {
			return missing("entry to remove or to add")
		}
	case workbridgev1.ActionMessageWork:
		if a.WorkID == "" || a.ExchangeKind == "" || a.Text == "" {
			return missing("work, kind or text")
		}
		if len(a.WorkID) > workv1.MaxIDBytes || len(a.ReplyToExchange) > workv1.MaxIDBytes || len(a.Text) > work.MaxExchangeBytes ||
			!storable(a.WorkID) || !storable(a.ReplyToExchange) || !storable(a.Text) {
			return bad("the exchange is out of its bounds")
		}
	case workbridgev1.ActionAcceptExchange, workbridgev1.ActionAcceptExchangeResult, workbridgev1.ActionRefuseExchange:
		if a.ExchangeID == "" {
			return missing("exchange")
		}
		if a.Action == workbridgev1.ActionRefuseExchange && a.Text == "" {
			return missing("text")
		}
		if len(a.ExchangeID) > workv1.MaxIDBytes || len(a.Text) > work.MaxExchangeReasonBytes || !storable(a.ExchangeID) || !storable(a.Text) {
			return bad("the exchange is out of its bounds")
		}
	case workbridgev1.ActionRenewSession:
		if a.ItemID == "" {
			return missing("item")
		}
	case workbridgev1.ActionSessionPolicy:
		if a.OnLimit != workbridgev1.OnLimitRenew && a.OnLimit != workbridgev1.OnLimitPause {
			return bad("a session_policy takes onLimit renew or pause")
		}
	case workbridgev1.ActionContinue:
	case workbridgev1.ActionWait:
		if a.Condition == "" {
			return missing("condition")
		}
	case workbridgev1.ActionAnswer:
		if a.QuestionID == "" {
			return missing("question")
		}
		if a.Text == "" {
			return missing("text")
		}
	case workbridgev1.ActionAcceptRequest:
		if a.RequestMessageID == "" {
			return missing("request")
		}
	case workbridgev1.ActionAcceptPart, workbridgev1.ActionStopPart, workbridgev1.ActionReturnPart:
		if strings.TrimSpace(a.ItemID) == "" {
			return missing("part")
		}
	case workbridgev1.ActionAssign:
		if len(a.Assignments) == 0 {
			return missing("assignments")
		}
	case workbridgev1.ActionObstacle:
		if a.Text == "" {
			return missing("text")
		}
	case workbridgev1.ActionRetask:
		if a.ItemID == "" {
			return missing("item")
		}
		if a.Text == "" {
			return missing("goal")
		}
	case workbridgev1.ActionObserve:
		if a.Text == "" {
			return missing("goal")
		}
		if a.ItemID == "" {
			return missing("item")
		}
		if len(a.Text) > workbridgev1.MaxObserveGoalBytes {
			return bad("an observation goal is longer than %d bytes", workbridgev1.MaxObserveGoalBytes)
		}
	case workbridgev1.ActionStatus:
		if a.Text == "" {
			return missing("text")
		}
		if len(a.Text) > workbridgev1.MaxStatusBytes {
			return bad("a status is longer than %d bytes", workbridgev1.MaxStatusBytes)
		}
		if a.BasisSeq == 0 {
			return missing("basis")
		}
	default:
		return bad("unknown action %q", a.Action)
	}
	return nil
}

// checkReturnGrounds checks the bounds of the grounds of a return. Whether the condition exists and the owner said the words, the domain decides.
func checkReturnGrounds(a workbridgev1.Action) error {
	if a.Criterion < 0 {
		return fmt.Errorf("%w: criterion is the number of a Done when condition, from 1", errActionOutput)
	}
	if q := a.OwnerQuote; q != nil && (len(q.MessageID) > workv1.MaxIDBytes || len(q.Text) > work.MaxTextBytes || !storable(q.MessageID) || !storable(q.Text)) {
		return fmt.Errorf("%w: ownerQuote is out of its bounds", errActionOutput)
	}
	return nil
}

// checkEngineerAction validates the shape of the engineering actions before they can change the board.
func checkEngineerAction(a workbridgev1.Action) error {
	if a.Action == workbridgev1.ActionStopPart && (len(a.Parts) > 1 || strings.TrimSpace(a.Text) == "" || utf8.RuneCountInString(a.Text) > 400) {
		return fmt.Errorf("%w: stop_part needs a reason in text (up to 400 characters) and allows one replacement", errActionOutput)
	}
	if a.Action == workbridgev1.ActionReturnPart && strings.TrimSpace(a.Reason) == "" {
		return fmt.Errorf("%w: return_part needs a reason", errActionOutput)
	}
	if a.Reason != "" && a.Action != workbridgev1.ActionReturnPart {
		return fmt.Errorf("%w: reason belongs to return_part", errActionOutput)
	}
	if a.Decision != nil {
		if a.Action != workbridgev1.ActionDelegate {
			return fmt.Errorf("%w: decision belongs to delegate", errActionOutput)
		}
		if _, err := work.ComposeDecision(*cooperatorDecision(a.Decision)); err != nil {
			return fmt.Errorf("%w: %s", errActionOutput, err.Error())
		}
	}
	if len(a.Accept) == 0 {
		return nil
	}
	switch a.Action {
	case workbridgev1.ActionDelegate, workbridgev1.ActionSubmit, workbridgev1.ActionAsk,
		workbridgev1.ActionObstacle, workbridgev1.ActionWait, workbridgev1.ActionContinue,
		workbridgev1.ActionStopPart, workbridgev1.ActionReturnPart:
	default:
		return fmt.Errorf("%w: accept cannot accompany %s", errActionOutput, a.Action)
	}
	if len(a.Accept) > maxAcceptedParts {
		return fmt.Errorf("%w: accept allows at most %d parts", errActionOutput, maxAcceptedParts)
	}
	seen := make(map[string]bool, len(a.Accept))
	for _, id := range a.Accept {
		if strings.TrimSpace(id) == "" || len(id) > workv1.MaxIDBytes || !storable(id) || seen[id] {
			return fmt.Errorf("%w: accept needs distinct, valid part ids", errActionOutput)
		}
		if id == a.ItemID && (a.Action == workbridgev1.ActionStopPart || a.Action == workbridgev1.ActionReturnPart) {
			return fmt.Errorf("%w: accept cannot include the part being stopped or returned", errActionOutput)
		}
		seen[id] = true
	}
	return nil
}

// cooperatorDecision maps the four answers from the action to the domain.
func cooperatorDecision(d *workbridgev1.ActionCooperatorDecision) *work.CooperatorDecision {
	if d == nil {
		return nil
	}
	return &work.CooperatorDecision{Breaks: d.Breaks, Verify: d.Verify, Simpler: d.Simpler, Undo: d.Undo}
}

// checkActionFiles checks the files of an action (IMPL-071 P7, stage 5). Files belong to a submit, a review verdict and an ask on the native route, and
// each entry is in the host form: the id the host derived and the facts it measured on its own copy, or that id and the id of a file the
// work already has. An entry that still names a path, or an agent's own claim of facts together with a source, was not made by the host and
// is invalid, so an agent cannot announce bytes the computer does not hold.
func checkActionFiles(a workbridgev1.Action, allow bool) error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", errActionOutput, fmt.Sprintf(format, args...))
	}
	if len(a.Files) == 0 {
		return nil
	}
	switch {
	case !allow:
		return bad("files are attached only through the native route")
	case a.Action != workbridgev1.ActionSubmit && a.Action != workbridgev1.ActionAsk && a.Action != workbridgev1.ActionReviewVerdict:
		return bad("a %s action carries files, which only a submit, a review verdict and an ask have", a.Action)
	case len(a.Files) > workbridgev1.MaxActionFiles:
		return bad("%d files, more than %d", len(a.Files), workbridgev1.MaxActionFiles)
	}
	for i, f := range a.Files {
		if f.Path != "" || !work.ValidFileID(f.FileID) || (f.Name != "" && !work.ValidFileName(f.Name)) || !storable(f.Name) || !storable(f.ContentType) {
			return bad("file %d is not in the host form", i)
		}
		if f.ID != "" {
			if !work.ValidFileID(f.ID) || f.ContentType != "" || f.Bytes != 0 || f.SHA256 != "" {
				return bad("file %d names a source and its own facts", i)
			}
			continue
		}
		if f.Name == "" || f.Bytes < 1 || f.SHA256 == "" {
			return bad("file %d has no name, size or sha256", i)
		}
	}
	return nil
}

// attachFiles turns the file entries of an action into the input of the domain.
func attachFilesInput(state work.State, ref, id, questionID string, a workbridgev1.Action) work.AttachFilesInput {
	in := work.AttachFilesInput{CommandRef: ref, Origin: reportOrigin, ExecutionRequestID: id, TextKind: work.OutTextResult}
	if a.Action == workbridgev1.ActionAsk {
		in.TextKind, in.QuestionID = work.OutTextQuestion, questionID
	}
	for _, f := range a.Files {
		name := f.Name
		if f.ID != "" {
			if source, ok := state.OutFile(f.ID); ok && attachment.IsDesktopSelection(source.Name) {
				name = source.Name
			}
		}
		in.Files = append(in.Files, work.OutFileInput{ID: f.FileID, Name: name, ContentType: f.ContentType, Bytes: f.Bytes, SHA256: f.SHA256, SourceID: f.ID})
	}
	return in
}

// checkAssignments checks the package of assignments of an action (K121, K124): it belongs to the assign action alone, so
// any other action carries none; it holds at most workbridgev1.MaxAssignmentsPerTurn assignments, each with an item and a
// participant, and every value within its bound. Which role an assignment names, and whether the item and the participant
// exist, the domain decides on the state: the cooperator never changes the role of an item, so a role is empty or the
// role the item has.
func checkAssignments(a workbridgev1.Action) error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", errActionOutput, fmt.Sprintf(format, args...))
	}
	if a.Action != workbridgev1.ActionAssign {
		if len(a.Assignments) > 0 {
			return bad("a %s action carries assignments, which only an assign action has", a.Action)
		}
		return nil
	}
	if len(a.Assignments) > workbridgev1.MaxAssignmentsPerTurn {
		return bad("%d assignments, more than %d", len(a.Assignments), workbridgev1.MaxAssignmentsPerTurn)
	}
	for _, as := range a.Assignments {
		if as.ItemID == "" || as.AssigneeID == "" {
			return bad("an assignment names no item or no participant")
		}
		if len(as.ItemID) > workv1.MaxIDBytes || len(as.AssigneeID) > workv1.MaxIDBytes || len(as.Role) > work.MaxRoleKeyBytes ||
			!storable(as.ItemID) || !storable(as.AssigneeID) || !storable(as.Role) {
			return bad("an assignment is out of its bounds")
		}
	}
	return nil
}

// checkDecisionFields checks the fields of the journal of decisions of an action, wherever they stand (IMPL-071, D-147): the id of a source and the ids to
// remove are ids of text, and the entries to add and the ids to remove are at most workbridgev1.MaxActionDecisions. Whether the text of an entry is
// a sentence of one line, the source a message of the owner and the id an active entry, the domain decides on the state.
func checkDecisionFields(a workbridgev1.Action) error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", errActionOutput, fmt.Sprintf(format, args...))
	}
	if len(a.Source) > work.MaxDecisionSourceBytes || !storable(a.Source) {
		return bad("a source is longer than %d bytes or not text", work.MaxDecisionSourceBytes)
	}
	if len(a.Remove) > workbridgev1.MaxActionDecisions || len(a.Add) > workbridgev1.MaxActionDecisions {
		return bad("a revision names %d ids and %d entries, more than %d each", len(a.Remove), len(a.Add), workbridgev1.MaxActionDecisions)
	}
	for _, id := range a.Remove {
		if id == "" || len(id) > workv1.MaxIDBytes || !storable(id) {
			return bad("an id to remove is empty, longer than %d bytes or not text", workv1.MaxIDBytes)
		}
	}
	for _, d := range a.Add {
		if len(d.Text) > work.MaxTextBytes || !storable(d.Text) || len(d.Source) > work.MaxDecisionSourceBytes || !storable(d.Source) {
			return bad("an entry to add is out of its bounds")
		}
	}
	return nil
}

// checkHandoffFields checks the handoff of a turn against the bounds of the wire before the domain judges it (IMPL-072, D-148): every text at most
// work.MaxHandoffFieldBytes of storable text, and at most work.MaxHandoffSources references of at most work.MaxHandoffSourceBytes. Whether Done and
// Next are given and the whole fits is the domain's to say (work.ValidHandoff), so its refusal reaches the model with its code.
func checkHandoffFields(h *workbridgev1.ActionHandoff) error {
	if h == nil {
		return nil
	}
	for _, t := range []string{h.Done, h.Remaining, h.Next, h.Rejected, h.Effects} {
		if len(t) > work.MaxHandoffFieldBytes || !storable(t) {
			return fmt.Errorf("%w: a text of the handoff is longer than %d bytes or not text", errActionOutput, work.MaxHandoffFieldBytes)
		}
	}
	if len(h.Sources) > work.MaxHandoffSources {
		return fmt.Errorf("%w: the handoff names %d sources, more than %d", errActionOutput, len(h.Sources), work.MaxHandoffSources)
	}
	for _, s := range h.Sources {
		if len(s) > work.MaxHandoffSourceBytes || !storable(s) {
			return fmt.Errorf("%w: a source of the handoff is longer than %d bytes or not text", errActionOutput, work.MaxHandoffSourceBytes)
		}
	}
	return nil
}

// checkMessages checks the messages of a turn against the bounds of the wire before the domain looks at them: how many,
// the size of each text and id, and the kind. Whether a recipient is a participant of this work, and whether an answer
// has its question, the domain decides on the state; any refusal there fails the whole output (K84).
func checkMessages(msgs []workbridgev1.Message) error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", errActionOutput, fmt.Sprintf(format, args...))
	}
	if len(msgs) > workbridgev1.MaxMessagesPerTurn {
		return bad("%d messages, more than %d", len(msgs), workbridgev1.MaxMessagesPerTurn)
	}
	for _, m := range msgs {
		for _, id := range []string{m.To, m.ReplyTo, m.QuestionID} {
			if len(id) > workv1.MaxIDBytes || !storable(id) {
				return bad("a message id is longer than %d bytes or not text", workv1.MaxIDBytes)
			}
		}
		if len(m.Text) > workbridgev1.MaxMessageBytes || !storable(m.Text) {
			return bad("a message is longer than %d bytes or not text", workbridgev1.MaxMessageBytes)
		}
		switch m.Kind {
		case workbridgev1.MessageNote, workbridgev1.MessageRequest, workbridgev1.MessageAnswer:
		case workbridgev1.MessageCondition:
			// Only an answer names a question, the condition included in the rule the domain applies to every other kind.
			if m.QuestionID != "" {
				return bad("a condition names a question")
			}
		default:
			return bad("unknown message kind %q", m.Kind)
		}
	}
	return nil
}

// checkOptions checks the bounds of the answers an ask offers (D-131), like the bounds of the other fields: the number, the
// size and the text of each. Whether a label is blank or repeated, and whether the question is for the person, is the domain's
// to judge ([work.State.Ask]); its refusal is the refusal of the action.
func checkOptions(options []workbridgev1.ActionOption) error {
	if len(options) > work.MaxQuestionOptions {
		return fmt.Errorf("%w: %d offered answers, more than %d", errActionOutput, len(options), work.MaxQuestionOptions)
	}
	for _, o := range options {
		if utf8.RuneCountInString(o.Label) > work.MaxOptionLabelRunes || len(o.Value) > work.MaxOptionValueBytes || !storable(o.Label) || !storable(o.Value) {
			return fmt.Errorf("%w: an offered answer is out of its bounds", errActionOutput)
		}
	}
	return nil
}

// absentSheet reports whether the sheet field of an action names no window: it is missing or null.
func absentSheet(raw json.RawMessage) bool {
	t := bytes.TrimSpace(raw)
	return len(t) == 0 || bytes.Equal(t, []byte("null"))
}

// checkSheet checks the window an ask opens for the person (D-183, spec 09 §4): the specification as the agent sent it is read by the
// check of the server (domain/agentsheet) whole, and every problem it finds comes back to the agent with its path, so it corrects
// them all at once; nothing is cut or guessed silently (D-183 item 9), and the output is refused as a whole, so no part of the turn
// is kept. The window belongs to an ask: the field of another action is dropped by normalizeAction as the other fields of a kind are,
// but its size is bounded wherever it stands. Buttons and a window are not offered together, the question has one way to be
// answered by choice. Whether the question is for the person is the domain's to judge ([work.State.Ask]).
func checkSheet(a workbridgev1.Action) error {
	if absentSheet(a.Sheet) {
		return nil
	}
	if len(a.Sheet) > agentsheet.MaxSpecBytes {
		return fmt.Errorf("%w: %s", errActionOutput, agentsheet.Describe([]agentsheet.Problem{{Code: agentsheet.CodeTooLarge, Limit: agentsheet.MaxSpecBytes}}))
	}
	if !offersOwnerQuestion(a) {
		return nil
	}
	if len(a.Options) > 0 {
		return fmt.Errorf("%w: a question offers buttons or a window, not both", errActionOutput)
	}
	sheet, problems := agentsheet.Read(a.Sheet)
	if len(problems) > 0 {
		return fmt.Errorf("%w: %s", errActionOutput, agentsheet.Describe(problems))
	}
	// The markdown of the window is read as a message is (D-183 item 9): a chart or a callout that does not pass is a structural error here,
	// with its place, and not a code block the window shows later.
	if sheet.Intro != "" {
		if err := checkRich("intro", sheet.Intro); err != nil {
			return err
		}
	}
	for i, block := range sheet.Blocks {
		if block.Kind != agentsheet.KindMarkdown {
			continue
		}
		if err := checkRich(fmt.Sprintf("blocks[%d].text", i), block.Text); err != nil {
			return err
		}
	}
	return nil
}

// canonicalSheet is the window of an ask in the canonical form the computer stores and Core reads again: trimmed, with the defaults
// filled in. It is nil for an action that is no ask and for an ask with no window. The action passed checkSheet, so it reads; the canonical
// form is the only form that is stored, and it is judged against its own bound (agentsheet.MaxCanonicalBytes), not against the bound of the
// source, which was applied once, to the source: a window whose canonical form is over its bound is refused whole.
func canonicalSheet(a workbridgev1.Action) (json.RawMessage, error) {
	if !offersOwnerQuestion(a) || absentSheet(a.Sheet) {
		return nil, nil
	}
	sheet, problems := agentsheet.Read(a.Sheet)
	if len(problems) == 0 {
		var canonical []byte
		if canonical, problems = sheet.CanonicalChecked(); len(problems) == 0 {
			return canonical, nil
		}
	}
	return nil, fmt.Errorf("%w: %s", errActionOutput, agentsheet.Describe(problems))
}

func offersOwnerQuestion(a workbridgev1.Action) bool {
	return a.Action == workbridgev1.ActionAsk || a.Action == workbridgev1.ActionRouteOwnerMessage && a.Question != ""
}

// maxRichIssues bounds the reasons one refusal of a markdown names, so the answer to the agent stays short.
const maxRichIssues = 8

// checkRichAction reads the markdown the action puts in front of the person, as a message is read (D-183 item 9): the result of a submit,
// the question of an ask, the remarks of a verdict and the messages of the turn. A chart or a callout that does not pass the check of the
// parser is a structural error with its place before anything is recorded, and the agent corrects it and sends again; nothing is cut or
// turned into a code block silently. The action is the normalized one, so only the fields of its kind are read (the others may hold prose,
// see checkAction). A text the parser refuses as a whole (too complex, the reason has no line) is named like a chart with its line: the agent
// is told the code and the place the refusal names (D-183 item 9), since such a text would otherwise be shown as plain source (F05, 27.11).
func checkRichAction(a workbridgev1.Action) error {
	for _, field := range []struct{ in, text string }{{"text", a.Text}, {"question", a.Question}, {"remarks", a.Remarks}} {
		if err := checkRich(field.in, field.text); err != nil {
			return err
		}
	}
	for i, m := range a.Messages {
		if err := checkRich(fmt.Sprintf("messages[%d].text", i), m.Text); err != nil {
			return err
		}
	}
	return nil
}

// checkRich judges one markdown source. A reason that has a line (a chart) is named with its chart and line; a reason with no line is the
// refusal of the whole source (too_complex and the like) and is named with its code and the place it names, never dropped. It names every
// problem with its place so the agent corrects them all at once.
func checkRich(in, source string) error {
	if source == "" {
		return nil
	}
	var parts []string
	for _, issue := range richtext.Check(source).Issues {
		part := issue.Code
		if issue.Path != "" {
			part += " at " + issue.Path
		}
		if issue.Chart > 0 {
			part += fmt.Sprintf(" (chart %d, line %d)", issue.Chart, issue.Line)
		} else if issue.Line > 0 {
			part += fmt.Sprintf(" (line %d)", issue.Line)
		}
		parts = append(parts, part)
	}
	if len(parts) == 0 {
		return nil
	}
	more := ""
	if len(parts) > maxRichIssues {
		more, parts = fmt.Sprintf("; and %d more", len(parts)-maxRichIssues), parts[:maxRichIssues]
	}
	return fmt.Errorf("%w: the markdown in %s is refused: %s%s", errActionOutput, in, strings.Join(parts, "; "), more)
}

// schemaRules is what an action schema allows a run to do: the actions it has and whether the turn may send messages.
type schemaRules struct {
	actions  map[string]bool
	messages bool
	// handoff is whether a turn of the schema leaves a handoff (v3 and coop4, IMPL-072, D-148): required with continue and wait.
	handoff bool
}

// schemaRulesFor returns the rules of an action schema kind and false for a kind the table does not know (K121). The table is
// explicit, kind by kind, and refuses by default: a kind that is not in it allows nothing, and so does an action that is not
// in the row of its kind, so a new action or a new kind never reaches a run that was not sent it. The empty kind is v1, as it
// is stored (work.SchemaKindFor). v2 adds to v1 the actions that came with cooperation and the messages of the turn, coop1
// adds assign, obstacle, observe, status and retask to v2, coop2 adds release_box to coop1 (IMPL-071, D-143), coop3 adds note_decision and revise_decisions to coop2 (IMPL-071, D-147), and the ambient has the action submit alone and no messages: it only observes (INV-10, K91).
func schemaRulesFor(kind string) (schemaRules, bool) {
	v1 := []string{
		workbridgev1.ActionSubmit, workbridgev1.ActionAsk, workbridgev1.ActionDelegate, workbridgev1.ActionProposeHandover,
		workbridgev1.ActionAcceptHandover, workbridgev1.ActionReviewVerdict,
	}
	v2 := append(slices.Clone(v1),
		workbridgev1.ActionContinue, workbridgev1.ActionWait, workbridgev1.ActionAnswer, workbridgev1.ActionAcceptRequest,
		workbridgev1.ActionAcceptPart)
	switch kind {
	case "", work.SchemaKindV1:
		return schemaRules{actions: setOf(v1)}, true
	case work.SchemaKindV2:
		return schemaRules{actions: setOf(v2), messages: true}, true
	case work.SchemaKindCoop1:
		return schemaRules{
			actions:  setOf(append(v2, workbridgev1.ActionAssign, workbridgev1.ActionObstacle, workbridgev1.ActionObserve, workbridgev1.ActionStatus, workbridgev1.ActionRetask)),
			messages: true,
		}, true
	case work.SchemaKindCoop2:
		return schemaRules{
			actions:  setOf(append(v2, workbridgev1.ActionAssign, workbridgev1.ActionObstacle, workbridgev1.ActionObserve, workbridgev1.ActionStatus, workbridgev1.ActionRetask, workbridgev1.ActionReleaseBox)),
			messages: true,
		}, true
	case work.SchemaKindCoop3:
		return schemaRules{
			actions: setOf(append(v2, workbridgev1.ActionAssign, workbridgev1.ActionObstacle, workbridgev1.ActionObserve, workbridgev1.ActionStatus, workbridgev1.ActionRetask,
				workbridgev1.ActionReleaseBox, workbridgev1.ActionNoteDecision, workbridgev1.ActionReviseDecisions)),
			messages: true,
		}, true
	case work.SchemaKindV3:
		return schemaRules{actions: setOf(v2), messages: true, handoff: true}, true
	case work.SchemaKindCoop4:
		return schemaRules{
			actions: setOf(append(v2, workbridgev1.ActionAssign, workbridgev1.ActionObstacle, workbridgev1.ActionObserve, workbridgev1.ActionStatus, workbridgev1.ActionRetask,
				workbridgev1.ActionReleaseBox, workbridgev1.ActionNoteDecision, workbridgev1.ActionReviseDecisions, workbridgev1.ActionMessageWork,
				workbridgev1.ActionAcceptExchange, workbridgev1.ActionAcceptExchangeResult, workbridgev1.ActionRefuseExchange,
				workbridgev1.ActionRenewSession, workbridgev1.ActionSessionPolicy, workbridgev1.ActionStopPart, workbridgev1.ActionReturnPart)),
			messages: true, handoff: true,
		}, true
	case work.SchemaKindAmbient1:
		return schemaRules{actions: setOf([]string{workbridgev1.ActionSubmit})}, true
	}
	return schemaRules{}, false
}

// setOf returns the set of the names.
func setOf(names []string) map[string]bool {
	m := make(map[string]bool, len(names))
	for _, n := range names {
		m[n] = true
	}
	return m
}

// allowedBySchema refuses an action the schema the attempt was sent with does not have (schemaRulesFor). The actions that came
// with cooperation and the messages exist only from schema v2 on: an attempt of a work whose Core did not announce
// cooperation was sent v1, and a Core of that kind cannot read what they leave in the journal, so the output fails as an
// invalid action. The ambient has submit alone. An empty message list is not a message.
func allowedBySchema(kind string, a workbridgev1.Action) error {
	rules, known := schemaRulesFor(kind)
	if !known {
		return fmt.Errorf("%w: schema %q is not known", errActionOutput, kind)
	}
	if !rules.actions[a.Action] {
		return fmt.Errorf("%w: the %s action is not in schema %q", errActionOutput, a.Action, kind)
	}
	if a.Action == workbridgev1.ActionAsk && a.AddressedTo == workbridgev1.OwnerViaCoordinator {
		return fmt.Errorf("%w: forwarding a question requires the native Work tool", errActionOutput)
	}
	if (len(a.Accept) > 0 || a.Decision != nil) && kind != work.SchemaKindCoop4 {
		return fmt.Errorf("%w: accept and decision are not in schema %q", errActionOutput, kind)
	}
	if len(a.Messages) > 0 && !rules.messages {
		return fmt.Errorf("%w: messages are not in schema %q", errActionOutput, kind)
	}
	if a.Handoff != nil && !rules.handoff {
		return fmt.Errorf("%w: a handoff is not in schema %q", errActionOutput, kind)
	}
	if rules.handoff && a.Handoff == nil && (a.Action == workbridgev1.ActionContinue || a.Action == workbridgev1.ActionWait) {
		// The turn ends without what the next one goes on from: refused with the code of the handoff, so the next turn is told why (IMPL-072 A4).
		return work.ErrHandoffMissing(a.Action)
	}
	return nil
}

// allowedByNativeSchema is allowedBySchema with the actions only the native Work tool offers. lead says the attempt is of the representative,
// which may return a part whatever schema its attempt was frozen with (D-246).
func allowedByNativeSchema(kind string, lead bool, a workbridgev1.Action) error {
	_, known := schemaRulesFor(kind)
	canCoordinate := known && kind != work.SchemaKindAmbient1
	if canCoordinate {
		switch a.Action {
		case workbridgev1.ActionReturnPart:
			if lead {
				return nil
			}
		case workbridgev1.ActionRelayQuestion, workbridgev1.ActionRouteOwnerMessage, workbridgev1.ActionDismissQuestion, workbridgev1.ActionLeadProject:
			return nil
		case workbridgev1.ActionAsk:
			if a.AddressedTo == workbridgev1.OwnerViaCoordinator {
				a.AddressedTo = ""
			}
		}
	}
	return allowedBySchema(kind, a)
}

// normalizeAction returns the action with only the fields of its kind: the fields that another kind owns are dropped,
// so they can never reach an operation of the domain or the stored result (see checkAction for why they may be set).
// The text of an ask, a delegate and a verdict is a note that no operation takes, so it is dropped too.
func normalizeAction(a workbridgev1.Action) workbridgev1.Action {
	// The messages of the turn belong to every kind: they are sent beside the action.
	n := workbridgev1.Action{Action: a.Action, Messages: a.Messages, Accept: a.Accept}
	switch a.Action {
	case workbridgev1.ActionSubmit:
		n.Text, n.Evidence, n.Files = a.Text, a.Evidence, a.Files
		n.Audience = a.Audience
	case workbridgev1.ActionAsk:
		n.Question, n.AddressedTo, n.Options, n.Sheet, n.Files = a.Question, a.AddressedTo, a.Options, a.Sheet, a.Files
	case workbridgev1.ActionRelayQuestion:
		n.QuestionID = a.QuestionID
	case workbridgev1.ActionDismissQuestion:
		// The words of the representative to the owner are its own result; without them the line of the action stands.
		n.QuestionID, n.RequestMessageID, n.Text = a.QuestionID, a.RequestMessageID, a.Text
	case workbridgev1.ActionLeadProject:
		n.Text, n.ProjectMode = a.Text, a.ProjectMode
	case workbridgev1.ActionRouteOwnerMessage:
		n.RequestMessageID, n.QuestionID = a.RequestMessageID, a.QuestionID
		n.Question, n.Options, n.Sheet = a.Question, a.Options, a.Sheet
	case workbridgev1.ActionDelegate:
		n.Parts, n.Understanding, n.Decision = a.Parts, a.Understanding, a.Decision
	case workbridgev1.ActionProposeHandover:
		n.Text, n.HandoverTo = a.Text, a.HandoverTo
	case workbridgev1.ActionAcceptHandover:
		n.Text = a.Text
	case workbridgev1.ActionReviewVerdict:
		n.Verdict, n.Remarks, n.Files = a.Verdict, a.Remarks, a.Files
	case workbridgev1.ActionWait:
		n.Condition, n.ReconsiderAfterSeconds = a.Condition, a.ReconsiderAfterSeconds
	case workbridgev1.ActionAnswer:
		n.QuestionID, n.Text = a.QuestionID, a.Text
	case workbridgev1.ActionAcceptRequest:
		n.RequestMessageID = a.RequestMessageID
	case workbridgev1.ActionAcceptPart:
		n.ItemID = a.ItemID
	case workbridgev1.ActionStopPart:
		n.ItemID, n.Text, n.Parts = a.ItemID, a.Text, a.Parts
	case workbridgev1.ActionReturnPart:
		n.ItemID, n.Reason, n.Criterion = a.ItemID, a.Reason, a.Criterion
		if q := a.OwnerQuote; q != nil && (q.MessageID != "" || q.Text != "") {
			n.OwnerQuote = q // an empty object is a model filling the schema
		}
	case workbridgev1.ActionAssign:
		n.Assignments = a.Assignments
	case workbridgev1.ActionObstacle, workbridgev1.ActionRetask:
		n.Text, n.ItemID = a.Text, a.ItemID
	case workbridgev1.ActionObserve:
		n.Text, n.ItemID, n.SinceSeq = a.Text, a.ItemID, a.SinceSeq
	case workbridgev1.ActionStatus:
		n.Text, n.BasisSeq = a.Text, a.BasisSeq
	case workbridgev1.ActionNoteDecision:
		n.Text, n.Source = a.Text, a.Source
	case workbridgev1.ActionReviseDecisions:
		n.Remove, n.Add = a.Remove, a.Add
	case workbridgev1.ActionMessageWork:
		n.Text, n.ItemID, n.WorkID, n.ExchangeKind, n.ReplyToExchange = a.Text, a.ItemID, a.WorkID, a.ExchangeKind, a.ReplyToExchange
	case workbridgev1.ActionAcceptExchange, workbridgev1.ActionAcceptExchangeResult:
		n.ExchangeID = a.ExchangeID
	case workbridgev1.ActionRefuseExchange:
		n.ExchangeID, n.Text = a.ExchangeID, a.Text
	case workbridgev1.ActionRenewSession:
		n.ItemID = a.ItemID
	case workbridgev1.ActionSessionPolicy:
		n.OnLimit = a.OnLimit
	}
	// The handoff belongs to every kind (IMPL-072, D-148): whether the schema of the attempt has it is judged with the schema (allowedBySchema).
	n.Handoff = a.Handoff
	return n
}

// applyAction records the handoff, messages, acceptances and action in one transition while the attempt is current.
// A refusal leaves the Work as it was, and the turn has one receipt (K82). Message IDs follow the command reference
// and their position so a repeated report names the same messages and keeps them once.
func applyAction(s work.State, ref, id string, a workbridgev1.Action, nowMs int64) (work.State, []work.Event, []work.Outgoing, error) {
	return applyActionWithCoverage(s, ref, id, a, nowMs, work.AcceptancePageCoverage{})
}

func applyActionWithCoverage(s work.State, ref, id string, a workbridgev1.Action, nowMs int64, coverage work.AcceptancePageCoverage) (work.State, []work.Event, []work.Outgoing, error) {
	return applyProjectAction(s, ref, id, a, nowMs, coverage, projectFacts{})
}

func applyProjectAction(s work.State, ref, id string, a workbridgev1.Action, nowMs int64, coverage work.AcceptancePageCoverage, facts projectFacts) (work.State, []work.Event, []work.Outgoing, error) {
	if s.Trial.Active() && (a.Action == workbridgev1.ActionMessageWork || a.Action == workbridgev1.ActionReleaseBox || len(a.Files) != 0) {
		return s, nil, nil, fmt.Errorf("%w: %s", work.ErrForbidden, work.TrialRefusal)
	}
	if s.ProjectNoticeAttempt(id) && (a.Action != workbridgev1.ActionSubmit || len(a.Messages) > 0 || len(a.Files) > 0 || a.Handoff != nil || len(a.Accept) > 0) {
		return s, nil, nil, fmt.Errorf("%w: a project recovery notice can only submit a report", work.ErrForbidden)
	}
	if !s.Work.Engineer && (len(a.Accept) > 0 || a.Decision != nil || a.Action == workbridgev1.ActionStopPart || a.Action == workbridgev1.ActionReturnPart && !representativeAttempt(s, id)) {
		return s, nil, nil, fmt.Errorf("%w: engineering actions require the Work engineering contract", work.ErrForbidden)
	}
	done, evs, outs, err := applyActionKinds(s, ref, id, a, nowMs, coverage, facts)
	if err != nil || len(a.Files) == 0 {
		return done, evs, outs, err
	}
	// The files follow the text the action wrote, in the same transition: a refusal of either leaves the work as it was.
	attached, more, moreOuts, err := done.AttachFiles(attachFilesInput(done, ref, id, workids.Derived("q-", ref), a))
	if err != nil {
		return s, nil, nil, err
	}
	return attached, slices.Concat(evs, more), slices.Concat(outs, moreOuts), nil
}

// representativeAttempt reports whether the attempt of the execution request is of the representative of the work.
func representativeAttempt(s work.State, executionRequestID string) bool {
	return s.Work.RepresentativeID != "" && slices.ContainsFunc(s.Attempts, func(a work.Attempt) bool {
		return a.ExecutionRequestID == executionRequestID && a.ParticipantID == s.Work.RepresentativeID
	})
}

func applyActionKinds(s work.State, ref, id string, a workbridgev1.Action, nowMs int64, coverage work.AcceptancePageCoverage, facts projectFacts) (work.State, []work.Event, []work.Outgoing, error) {
	next := s
	var evs []work.Event
	var outs []work.Outgoing
	if a.Handoff != nil {
		noted, more, outgoing, err := next.NoteHandoff(work.NoteHandoffInput{
			CommandRef: ref, Origin: reportOrigin, ExecutionRequestID: id, Handoff: handoffOf(*a.Handoff), NowMs: nowMs,
		})
		if err != nil {
			return s, nil, nil, err
		}
		next, evs, outs = noted, more, outgoing
	}
	if len(a.Messages) > 0 {
		messaged, more, outgoing, err := sendTurnMessages(next, ref, id, a.Messages)
		if err != nil {
			return s, nil, nil, err
		}
		next, evs, outs = messaged, append(evs, more...), append(outs, outgoing...)
	}
	for _, part := range a.Accept {
		accepted, more, outgoing, err := acceptPart(next, ref, id, part, coverage, facts)
		if err != nil {
			return s, nil, nil, err
		}
		next, evs, outs = accepted, append(evs, more...), append(outs, outgoing...)
	}
	done, more, outgoing, err := applyKindWithCoverage(next, ref, id, a, nowMs, coverage, facts)
	if err != nil {
		return s, nil, nil, err
	}
	return done, append(evs, more...), append(outs, outgoing...), nil
}

// handoffOf maps the handoff of the wire to the one of the domain.
func handoffOf(h workbridgev1.ActionHandoff) work.Handoff {
	return work.Handoff{Done: h.Done, Remaining: h.Remaining, Next: h.Next, Rejected: h.Rejected, Effects: h.Effects, Sources: slices.Clone(h.Sources)}
}

// sendTurnMessages sends the messages of a turn from the participant of the attempt. A request to a participant that has
// no open inbox item names the id of the inbox item it opens, derived like the message, so the domain needs nothing else
// to create it.
func sendTurnMessages(s work.State, ref, id string, msgs []workbridgev1.Message) (work.State, []work.Event, []work.Outgoing, error) {
	out := make([]work.OutMessage, 0, len(msgs))
	var conditions []work.RecordConditionInput
	for i, m := range msgs {
		key := fmt.Sprintf("%s#%d", ref, i)
		if m.Kind == workbridgev1.MessageCondition {
			conditions = append(conditions, work.RecordConditionInput{
				CommandRef: ref, Origin: reportOrigin, ExecutionRequestID: id, ConditionID: workids.Derived("cond-", key),
				RootItemID: m.To, MessageID: m.ReplyTo, Interpretation: m.Text,
			})
			continue
		}
		om := work.OutMessage{
			ID: workids.Derived("pm-", key), To: m.To, Kind: work.PeerMessageKind(m.Kind), Text: m.Text,
			ReplyTo: m.ReplyTo, QuestionID: m.QuestionID,
		}
		if m.Kind == workbridgev1.MessageRequest && s.NeedsInbox(m.To) {
			om.InboxItemID = workids.Derived("inbox-", key)
		}
		out = append(out, om)
	}
	next, evs, outs := s, []work.Event(nil), []work.Outgoing(nil)
	if len(out) > 0 {
		var err error
		if next, evs, outs, err = s.SendMessages(work.SendMessagesInput{CommandRef: ref, Origin: reportOrigin, ExecutionRequestID: id, Messages: out}); err != nil {
			return s, nil, nil, err
		}
	}
	// The conditions follow the messages on the state they made. Only the representative records one; the domain refuses
	// any other sender, and its refusal fails the whole output like any other message.
	for _, in := range conditions {
		var more []work.Event
		var err error
		if next, more, _, err = next.RecordCondition(in); err != nil {
			return s, nil, nil, err
		}
		evs = append(evs, more...)
	}
	return next, evs, outs, nil
}

// applyKind maps a checked action to the operation of the domain with the participant of the attempt as its actor.
// The ids of what the action creates (the review item, the fix item, the question, the children) derive from the
// command reference, so one report always names the same entities. The handover actions do not end the attempt in the
// domain, so the attempt ends here with the text of the action as its result; so do answer and accept_request, which
// leave the attempt open in the domain, as the messages of a turn do.
func applyKindWithCoverage(s work.State, ref, id string, a workbridgev1.Action, nowMs int64, coverage work.AcceptancePageCoverage, facts projectFacts) (work.State, []work.Event, []work.Outgoing, error) {
	switch a.Action {
	case workbridgev1.ActionSubmit:
		if a.Text == "" {
			return s, nil, nil, fmt.Errorf("%w: a submit has no text", errActionOutput)
		}
		return recordResult(s, work.RecordResultInput{
			CommandRef: ref, Origin: reportOrigin, ExecutionRequestID: id,
			Text: a.Text, Evidence: a.Evidence, Delivery: coverage.Delivery, ProjectVersion: coverage.ProjectVersion,
			DeliveryReviewBasis: coverage.DeliveryReviewBasis, DeliveryReviewWatermark: coverage.DeliveryReviewWatermark,
			MergeCheck: coverage.MergeCheck, ToPerson: a.Audience == workbridgev1.AudienceOwner,
		})
	case workbridgev1.ActionAsk:
		return askQuestion(s, ref, id, a, nowMs)
	case workbridgev1.ActionRelayQuestion:
		return thenSubmit(s, ref, id, workbridgev1.Action{}, func(state work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return state.RelayOwnerQuestion(work.RelayOwnerQuestionInput{CommandRef: ref, Origin: reportOrigin, ExecutionRequestID: id, QuestionID: a.QuestionID})
		}, workprojection.RelayedQuestion())
	case workbridgev1.ActionDismissQuestion:
		return thenSubmit(s, ref, id, workbridgev1.Action{Text: a.Text}, func(state work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return state.DismissQuestion(work.DismissQuestionInput{
				CommandRef: ref, Origin: reportOrigin, ExecutionRequestID: id, QuestionID: a.QuestionID, KeepQuestionID: a.RequestMessageID,
			})
		}, workprojection.DismissedQuestion())
	case workbridgev1.ActionLeadProject:
		return s.LeadProject(work.LeadProjectInput{
			CommandRef: ref, Origin: reportOrigin, ExecutionRequestID: id, Reason: a.Text, Continuous: a.ProjectMode == workbridgev1.ProjectModeContinuous,
		})
	case workbridgev1.ActionRouteOwnerMessage:
		return thenSubmit(s, ref, id, workbridgev1.Action{}, func(state work.State) (work.State, []work.Event, []work.Outgoing, error) {
			in := work.RouteOwnerMessageInput{
				CommandRef: ref, Origin: reportOrigin, ExecutionRequestID: id, MessageID: a.RequestMessageID,
				QuestionID: a.QuestionID, NewItemID: workids.Derived("item-route-", ref),
			}
			if a.Question != "" {
				in.Followup = &work.AskInput{QuestionID: workids.Derived("q-", ref), Text: a.Question, Sheet: string(a.Sheet)}
				for _, option := range a.Options {
					in.Followup.Options = append(in.Followup.Options, work.QuestionOption{Label: option.Label, Value: option.Value})
				}
			}
			return state.RouteOwnerMessage(in)
		}, workprojection.RoutedMessage())
	case workbridgev1.ActionDelegate:
		parts := make([]work.DelegatePart, 0, len(a.Parts))
		childID := func(i int) string { return workids.Derived("item-", fmt.Sprintf("%s#%d", ref, i)) }
		for i, p := range a.Parts {
			part := work.DelegatePart{ChildItemID: childID(i), TargetID: p.AssigneeID, Goal: p.Goal, Role: p.Role}
			for _, n := range p.After { // the numbers were checked against the position of the part (checkAction)
				part.After = append(part.After, childID(n))
			}
			part.After = append(part.After, p.AfterItems...) // existing tasks; the domain checks them (DelegateParts)
			parts = append(parts, part)
		}
		return s.DelegateParts(work.DelegatePartsInput{
			CommandRef: ref, Origin: reportOrigin, ExecutionRequestID: id, Parts: parts, ProjectMemory: facts.memory, Understanding: (*work.Understanding)(a.Understanding), Decision: cooperatorDecision(a.Decision),
		})
	case workbridgev1.ActionProposeHandover:
		return thenSubmit(s, ref, id, a, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return s.ProposeHandover(work.ProposeHandoverInput{CommandRef: ref, Origin: reportOrigin, ExecutionRequestID: id, RecipientID: a.HandoverTo})
		}, workprojection.ProposedHandover(a.HandoverTo))
	case workbridgev1.ActionAcceptHandover:
		itemID, err := handoverItemOf(s, id)
		if err != nil {
			return s, nil, nil, err
		}
		return thenSubmit(s, ref, id, a, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return s.AcceptHandover(work.AcceptHandoverInput{CommandRef: ref, Origin: reportOrigin, ItemID: itemID, ExecutionRequestID: id})
		}, workprojection.AcceptedLead(itemID))
	case workbridgev1.ActionReviewVerdict:
		return s.ReviewVerdict(work.ReviewVerdictInput{
			ProjectMemory: facts.memory, Runs: facts.runs,
			CommandRef: ref, Origin: reportOrigin, ExecutionRequestID: id, Verdict: a.Verdict, Remarks: a.Remarks,
			FixItemID: workids.Derived("fix-", ref),
		})
	case workbridgev1.ActionContinue:
		return s.Continue(work.ContinueInput{CommandRef: ref, Origin: reportOrigin, ExecutionRequestID: id})
	case workbridgev1.ActionWait:
		in := work.WaitForInput{CommandRef: ref, Origin: reportOrigin, ExecutionRequestID: id, Condition: a.Condition, NowMs: nowMs}
		if a.ReconsiderAfterSeconds > 0 {
			in.ReconsiderAtMs = nowMs + a.ReconsiderAfterSeconds*1000
		}
		return s.WaitFor(in)
	case workbridgev1.ActionAnswer:
		return thenSubmit(s, ref, id, workbridgev1.Action{}, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return s.AnswerQuestion(work.AnswerQuestionInput{
				CommandRef: ref, Origin: reportOrigin, ExecutionRequestID: id, QuestionID: a.QuestionID,
				AnswerMessageID: workids.Derived("pm-", ref), Text: a.Text,
			})
		}, workprojection.AnsweredQuestion(a.QuestionID))
	case workbridgev1.ActionAcceptRequest:
		itemID := workids.Derived("item-", ref)
		return thenSubmit(s, ref, id, workbridgev1.Action{}, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return s.AcceptRequest(work.AcceptRequestInput{
				CommandRef: ref, Origin: reportOrigin, ExecutionRequestID: id, RequestMessageID: a.RequestMessageID, ItemID: itemID,
			})
		}, workprojection.AcceptedRequest(a.RequestMessageID, itemID))
	case workbridgev1.ActionAcceptPart:
		return finishPartAction(s, ref, id, func(state work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return acceptPart(state, ref, id, a.ItemID, coverage, facts)
		}, workprojection.AcceptedPart(a.ItemID))
	case workbridgev1.ActionStopPart:
		in := work.StopPartInput{
			CommandRef: ref, Origin: reportOrigin, ExecutionRequestID: id, ItemID: a.ItemID, Reason: a.Text,
			NoteID: workids.Derived("pm-part-", ref),
		}
		if len(a.Parts) == 1 {
			p := a.Parts[0]
			in.Replacement = &work.DelegatePart{
				ChildItemID: workids.Derived("item-", ref), TargetID: p.AssigneeID, Goal: p.Goal, Role: p.Role, After: p.AfterItems,
			}
		}
		return finishPartAction(s, ref, id, func(state work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return state.StopPart(in)
		}, workprojection.StoppedPart(a.ItemID))
	case workbridgev1.ActionReturnPart:
		return finishPartAction(s, ref, id, func(state work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return state.ReturnPart(work.ReturnPartInput{
				CommandRef: ref, Origin: reportOrigin, ExecutionRequestID: id, ItemID: a.ItemID, Reason: a.Reason,
				Criterion: a.Criterion, OwnerQuote: (*work.OwnerQuote)(a.OwnerQuote),
				FixItemID: workids.Derived("fix-", ref), NoteID: workids.Derived("pm-part-", ref),
			}, coverage)
		}, workprojection.ReturnedPart(a.ItemID))
	case workbridgev1.ActionAssign:
		return thenSubmit(s, ref, id, workbridgev1.Action{}, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return assignAll(s, ref, id, a.Assignments)
		}, workprojection.Assigned(len(a.Assignments)))
	case workbridgev1.ActionRetask:
		return thenSubmit(s, ref, id, workbridgev1.Action{}, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return retaskItem(s, ref, id, a.ItemID, a.Text)
		}, workprojection.RewroteGoal(a.ItemID))
	case workbridgev1.ActionObstacle:
		return obstacle(s, ref, id, a, nowMs)
	case workbridgev1.ActionObserve:
		// The observation item takes its id from the report, so a replay names the same item. The action leaves the attempt
		// open in the domain, so it ends here, as the other actions of the cooperator do.
		obsID := workids.Derived("obs-", ref)
		next, evs, outs, err := thenSubmit(s, ref, id, workbridgev1.Action{}, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return s.Observe(work.ObserveInput{
				CommandRef: ref, Origin: reportOrigin, ExecutionRequestID: id, ObservationItemID: obsID, ItemID: a.ItemID, Goal: a.Text, SinceSeq: a.SinceSeq,
			})
		}, workprojection.AskedObserve(a.ItemID, obsID))
		if work.RefusalCode(err) == work.CodeObserveRepeat && runsCoordination(s, id) {
			return idleObserveTurn(s, ref, id, a.ItemID)
		}
		return next, evs, outs, err
	case workbridgev1.ActionReleaseBox:
		// The same BeginRelease as the owner's command, with its conditions of the state; the disk and the neighbours are judged by the computer
		// after the report (BoxResources.Recover), and a copy that holds more than the clean tracked tree is refused there with needs_owner.
		return thenSubmit(s, ref, id, workbridgev1.Action{}, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			opID := workids.Derived(work.CoopOpPrefix, ref)
			return s.AskRelease(work.ResourceInput{CommandRef: opID, Origin: reportOrigin, OpID: opID})
		}, workprojection.AskedBoxRelease())
	case workbridgev1.ActionMessageWork:
		// The exchange with another work (IMPL-072 A8) ends the turn as a continue, as a note of a decision does; the delivery goes through the outbox.
		return thenContinue(s, ref, id, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return s.SendToWork(work.SendToWorkInput{
				CommandRef: ref, Origin: reportOrigin, ExecutionRequestID: id, TargetWorkID: a.WorkID, Kind: a.ExchangeKind, Text: a.Text,
				SourceItemID: a.ItemID, ReplyTo: a.ReplyToExchange, NowMs: nowMs,
			})
		}, workprojection.MessagedWork(a.ExchangeKind, a.WorkID))
	case workbridgev1.ActionAcceptExchange:
		// A request of another work becomes a task of this one only here (IMPL-072 A8 step 4); the task takes its id from the report, so a replay
		// names the same task. The turn ends as a continue, as message_work does.
		itemID := workids.Derived("item-", ref)
		return thenContinue(s, ref, id, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return s.AcceptExchange(work.ExchangeActionInput{CommandRef: ref, Origin: reportOrigin, ExecutionRequestID: id, ExchangeID: a.ExchangeID, ItemID: itemID})
		}, workprojection.AcceptedExchange(a.ExchangeID, itemID))
	case workbridgev1.ActionAcceptExchangeResult:
		return thenContinue(s, ref, id, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return s.AcceptExchangeResult(work.ExchangeActionInput{CommandRef: ref, Origin: reportOrigin, ExecutionRequestID: id, ExchangeID: a.ExchangeID})
		}, workprojection.AcceptedExchangeResult(a.ExchangeID))
	case workbridgev1.ActionRefuseExchange:
		return thenContinue(s, ref, id, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return s.RefuseExchange(work.ExchangeActionInput{CommandRef: ref, Origin: reportOrigin, ExecutionRequestID: id, ExchangeID: a.ExchangeID, Reason: a.Text})
		}, workprojection.RefusedExchange(a.ExchangeID))
	case workbridgev1.ActionRenewSession:
		// The decision of the cooperator about the memory of a task (IMPL-072 A2, D-148 item 3) ends its turn as a continue, as a note of a decision does.
		return thenContinue(s, ref, id, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return s.RenewSession(work.RenewSessionInput{CommandRef: ref, Origin: reportOrigin, ExecutionRequestID: id, ItemID: a.ItemID})
		}, workprojection.RenewedSession(a.ItemID))
	case workbridgev1.ActionSessionPolicy:
		return thenContinue(s, ref, id, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return s.SetSessionPolicy(work.SetSessionPolicyInput{CommandRef: ref, Origin: reportOrigin, ExecutionRequestID: id, OnLimit: a.OnLimit})
		}, workprojection.SetSessionPolicy(a.OnLimit))
	case workbridgev1.ActionNoteDecision:
		return thenContinue(s, ref, id, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return s.NoteDecision(work.NoteDecisionInput{
				CommandRef: ref, Origin: reportOrigin, ExecutionRequestID: id, Text: a.Text, SourceMessageID: a.Source, NowMs: nowMs,
			})
		}, workprojection.NotedDecision())
	case workbridgev1.ActionReviseDecisions:
		add := make([]work.DecisionDraft, 0, len(a.Add))
		for _, d := range a.Add {
			add = append(add, work.DecisionDraft{Text: d.Text, SourceMessageID: d.Source})
		}
		return thenContinue(s, ref, id, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return s.ReviseDecisions(work.ReviseDecisionsInput{
				CommandRef: ref, Origin: reportOrigin, ExecutionRequestID: id, Remove: a.Remove, Add: add, NowMs: nowMs,
			})
		}, workprojection.RevisedDecisions(len(a.Remove), len(a.Add)))
	case workbridgev1.ActionStatus:
		return thenSubmit(s, ref, id, workbridgev1.Action{}, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return s.PublishStatus(work.PublishStatusInput{
				CommandRef: ref, Origin: reportOrigin, ExecutionRequestID: id, Text: a.Text, BasisSeq: a.BasisSeq, NowMs: nowMs,
			})
		}, workprojection.PublishedStatus())
	}
	return s, nil, nil, fmt.Errorf("%w: unknown action %q", errActionOutput, a.Action)
}

// acceptPart attributes acceptance to the current attempt and requires its coverage of the shown result.
func acceptPart(s work.State, ref, id, partID string, coverage work.AcceptancePageCoverage, facts projectFacts) (work.State, []work.Event, []work.Outgoing, error) {
	return s.AcceptPartWithReadCoverage(work.AcceptPartInput{
		ProjectMemory: facts.memory,
		CommandRef:    ref, Origin: reportOrigin, ItemID: partID, ExecutionRequestID: id,
	}, coverage)
}

// finishPartAction ends a board turn without reporting the board itself as a result.
func finishPartAction(s work.State, ref, id string, op workstate.Transition, line workprojection.ServiceLine) (work.State, []work.Event, []work.Outgoing, error) {
	for _, a := range s.Attempts {
		if a.ExecutionRequestID != id {
			continue
		}
		item, ok := s.Item(a.ItemID)
		if ok && (item.Kind == work.ItemKindTask || item.Kind == "") && item.ReviewOf == "" && item.ReportOf == "" {
			next, evs, outs, err := op(s)
			if err != nil {
				return s, nil, nil, err
			}
			done, more, outgoing, err := next.FinishPartAction(work.ContinueInput{
				CommandRef: ref, Origin: reportOrigin, ExecutionRequestID: id,
			})
			if err != nil {
				return s, nil, nil, err
			}
			return done, append(evs, more...), append(outs, outgoing...), nil
		}
		break
	}
	return thenSubmit(s, ref, id, workbridgev1.Action{}, op, line)
}

// runsCoordination reports whether the attempt of the execution request runs a coordination item, the only item whose turns the
// domain counts as idle or moving (K123).
func runsCoordination(s work.State, executionRequestID string) bool {
	for _, at := range s.Attempts {
		if at.ExecutionRequestID == executionRequestID {
			it, ok := s.Item(at.ItemID)
			return ok && it.Kind == work.ItemKindCoordination
		}
	}
	return false
}

// idleObserveTurn ends a coordination turn whose request for an observation the domain refused as a repeat (observe_repeat,
// IMPL-067 F-010): the item was asked about already and nothing moved the work since. The refusal is not an invalid output of
// the model; the turn ends submitted with the reason as its result and moves nothing, so the domain counts it as idle, the
// run of such turns ends in the pause of the coordination item and one signal to the owner (K123), and the reason stays
// visible in the result of the attempt.
func idleObserveTurn(s work.State, ref, id, itemID string) (work.State, []work.Event, []work.Outgoing, error) {
	return recordText(s, ref, id, "Did not ask the ambient to observe item "+itemID+" again ("+work.CodeObserveRepeat+
		"): it was asked about already and nothing moved the work since. Nothing was changed by this turn.", nil, false)
}

// askQuestion asks the question of an ask action. In schema v2 the question goes to the participant it names, and one to
// a participant other than the representative is an internal question: the person never sees it, and it opens the inbox
// item of the addressee when that has none. A run of schema v1 names no participant, as before cooperation. A question for
// the person goes through the representative when the domain says so ([work.State.AskGoesToLead], D-246).
func askQuestion(s work.State, ref, id string, a workbridgev1.Action, nowMs int64) (work.State, []work.Event, []work.Outgoing, error) {
	in := work.AskInput{CommandRef: ref, Origin: reportOrigin, ExecutionRequestID: id, QuestionID: workids.Derived("q-", ref), Text: a.Question, NowMs: nowMs, Sheet: string(a.Sheet)}
	for _, o := range a.Options {
		in.Options = append(in.Options, work.QuestionOption{Label: o.Label, Value: o.Value})
	}
	switch {
	case a.AddressedTo == workbridgev1.OwnerViaCoordinator:
		in.ViaCoordinator = true
	case internalAskAllowed(s, id):
		in.AddressedTo = a.AddressedTo
	}
	target := in.AddressedTo
	if in.ViaCoordinator || s.AskGoesToLead(id, in.AddressedTo) {
		in.ViaCoordinator, in.AddressedTo = true, ""
		target = s.Work.RepresentativeID
	}
	if target != "" && (target != s.Work.RepresentativeID || in.ViaCoordinator) && s.NeedsInbox(target) {
		in.InboxItemID = workids.Derived("inbox-", ref)
	}
	return s.Ask(in)
}

// internalAskAllowed reports whether the attempt of the execution request may ask a participant: its snapshot was frozen
// with schema v2 or coop1, which only a work whose Core announced cooperation has (the ambient asks nobody). It is the one
// gate of the internal question, for the turn output of a model and for the command alike.
func internalAskAllowed(s work.State, executionRequestID string) bool {
	snap, ok := s.AttemptSnapshot(executionRequestID)
	return ok && (snap.SchemaKind == work.SchemaKindV2 || snap.SchemaKind == work.SchemaKindCoop1 || snap.SchemaKind == work.SchemaKindCoop2 || snap.SchemaKind == work.SchemaKindCoop3 ||
		snap.SchemaKind == work.SchemaKindV3 || snap.SchemaKind == work.SchemaKindCoop4)
}

// assignAll applies the assignments of an assign action from the participant of the attempt, one after the other on the
// state the previous made, so a refusal of any leaves the work as it was. The expected revision of each item is the one it
// has now: the model never sees revisions, and the assignment is made on what the state holds at the moment of the report.
// The role of an assignment is the one the action names, empty when it names none; the domain refuses a role that is not the
// role of the item (K124).
func assignAll(s work.State, ref, id string, assignments []workbridgev1.Assignment) (work.State, []work.Event, []work.Outgoing, error) {
	actor := ""
	for _, at := range s.Attempts {
		if at.ExecutionRequestID == id {
			actor = at.ParticipantID
		}
	}
	if actor == "" {
		return s, nil, nil, fmt.Errorf("%w: attempt %q", work.ErrNotFound, id)
	}
	next, evs := s, []work.Event(nil)
	for _, as := range assignments {
		var revision int64
		if it, ok := next.Item(as.ItemID); ok {
			revision = it.Revision
		}
		var more []work.Event
		var err error
		next, more, _, err = next.Assign(work.AssignInput{
			CommandRef: ref, Origin: reportOrigin, ItemID: as.ItemID, AssigneeID: as.AssigneeID, ExpectedRevision: revision,
			Role: as.Role, ActorID: actor,
		})
		if err != nil {
			return s, nil, nil, err
		}
		evs = append(evs, more...)
	}
	return next, evs, nil, nil
}

// retaskItem rewrites the goal of a task nobody has started, from the participant of the attempt (IMPL-070, D-126). As in
// assignAll the expected revision is the one the item has now: the model never sees revisions, and the rewrite is made on what
// the state holds at the moment of the report. Who may rewrite which task, and that the task has had no attempt, are the
// domain's (work.State.Retask): the cooperator alone, below an item of its own.
func retaskItem(s work.State, ref, id, itemID, goal string) (work.State, []work.Event, []work.Outgoing, error) {
	actor := ""
	for _, at := range s.Attempts {
		if at.ExecutionRequestID == id {
			actor = at.ParticipantID
		}
	}
	if actor == "" {
		return s, nil, nil, fmt.Errorf("%w: attempt %q", work.ErrNotFound, id)
	}
	var revision int64
	if it, ok := s.Item(itemID); ok {
		revision = it.Revision
	}
	return s.Retask(work.RetaskInput{
		CommandRef: ref, Origin: reportOrigin, ItemID: itemID, Goal: goal,
		ExpectedRevision: revision, ActorID: actor, ExecutionRequestID: id,
	})
}

// obstacle reports what blocks the work as a question to the person from the item of the attempt (K123): the cooperator
// has no way around it, so the person is asked, as a participant asks with ask. The domain refuses it from the coordination
// item, which takes no question (it would wait and stop taking signals), so the cooperator reports an obstacle from a part
// of its own. The item the obstacle concerns is checked to be an item of the work; the question goes to the person whether
// it names one or the work as a whole.
func obstacle(s work.State, ref, id string, a workbridgev1.Action, nowMs int64) (work.State, []work.Event, []work.Outgoing, error) {
	if a.ItemID != "" {
		if _, ok := s.Item(a.ItemID); !ok {
			return s, nil, nil, fmt.Errorf("%w: the obstacle names item %q, which the work does not have", errActionOutput, a.ItemID)
		}
	}
	return s.Ask(work.AskInput{
		CommandRef: ref, Origin: reportOrigin, ExecutionRequestID: id, QuestionID: workids.Derived("q-", ref), Text: a.Text, NowMs: nowMs,
	})
}

// thenSubmit applies a handover operation and then ends the attempt with a result, because the domain does not end the
// attempt of a handover. The text of the result is the text of the action, or the line of fallback (marked with its action) when the action has none. Both
// steps run on one state, so a refusal of either leaves the work as it was.
func thenSubmit(s work.State, ref, id string, a workbridgev1.Action, op workstate.Transition, fallback workprojection.ServiceLine) (work.State, []work.Event, []work.Outgoing, error) {
	next, evs, outs, err := op(s)
	if err != nil {
		return s, nil, nil, err
	}
	in := work.RecordResultInput{CommandRef: ref, Origin: reportOrigin, ExecutionRequestID: id, Text: a.Text}
	if in.Text == "" {
		// The line of the action is the result only when the participant wrote no words of its own; then it is marked as the line of
		// the action it is, so no reader takes the words of a participant for it, nor the line for an answer.
		in.Text, in.ServiceAction = fallback.Text, string(fallback.Action)
	}
	done, more, moreOuts, err := recordResult(next, in)
	if err != nil {
		return s, nil, nil, err
	}
	return done, slices.Concat(evs, more), slices.Concat(outs, moreOuts), nil
}

// thenContinue applies an operation of the journal of decisions and then ends the attempt with the continue action, so the item stays ready and the
// cooperator takes its next turn on the journal it has written (IMPL-071, D-147): a decision is recorded before the work that depends on it. When the item
// took all the continues its limit allows, the attempt ends with the line of the action as its result instead, as thenSubmit ends it, so a decision is never
// refused for that limit. Both steps run on one state, so a refusal of the operation leaves the work as it was.
func thenContinue(s work.State, ref, id string, op workstate.Transition, fallback workprojection.ServiceLine) (work.State, []work.Event, []work.Outgoing, error) {
	next, evs, outs, err := op(s)
	if err != nil {
		return s, nil, nil, err
	}
	done, more, moreOuts, err := next.Continue(work.ContinueInput{CommandRef: ref, Origin: reportOrigin, ExecutionRequestID: id})
	if err != nil {
		if work.RefusalCode(err) != work.CodeCoopLimit {
			return s, nil, nil, err
		}
		in := work.RecordResultInput{CommandRef: ref, Origin: reportOrigin, ExecutionRequestID: id, Text: fallback.Text, ServiceAction: string(fallback.Action)}
		if done, more, moreOuts, err = recordResult(next, in); err != nil {
			return s, nil, nil, err
		}
	}
	return done, slices.Concat(evs, more), slices.Concat(outs, moreOuts), nil
}

// handoverItemOf returns the item whose lead the participant of the attempt was proposed to take. The action names no
// item, so exactly one item must wait for this participant's acceptance; none or several is an invalid action.
func handoverItemOf(s work.State, executionRequestID string) (string, error) {
	var participant string
	for _, a := range s.Attempts {
		if a.ExecutionRequestID == executionRequestID {
			participant = a.ParticipantID
		}
	}
	var found []string
	for _, it := range s.Items {
		if it.HandoverTo == participant && participant != "" {
			found = append(found, it.ID)
		}
	}
	if len(found) != 1 {
		return "", fmt.Errorf("%w: %d items wait for this participant to accept their lead, not one", errActionOutput, len(found))
	}
	return found[0], nil
}
