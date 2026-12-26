package work

import (
	"errors"
	"fmt"
)

// ErrConflict reports a command that contradicts the state of the work, such as
// a second registration with another configuration or an identifier already in use.
var ErrConflict = errors.New("work: conflict")

// ErrStaleRevision reports an assignment made against a revision the item no
// longer has. The refusal is returned as StaleRevisionError, which carries the
// current item.
var ErrStaleRevision = errors.New("work: stale revision")

// ErrAmbiguous names a reply link that cannot be resolved to one open question. No
// operation returns it now: AcceptMessage keeps such a message with NeedsClarification
// and creates no item. The sentinel stays for the transport mapping.
var ErrAmbiguous = errors.New("work: ambiguous link")

// ErrNotFound reports a reference to a work, item, attempt, question or
// participant that does not exist.
var ErrNotFound = errors.New("work: not found")

// ErrInvalidTransition reports a command that the current state of the item
// does not allow.
var ErrInvalidTransition = errors.New("work: invalid transition")

// ErrForbidden reports a command whose actor may not perform it.
var ErrForbidden = errors.New("work: forbidden")

// ErrInvalid reports a command with missing or malformed fields.
var ErrInvalid = errors.New("work: invalid command")

// Codes of refusals that a caller shows as a reason of their own (RefusalCode). A refusal with a code still matches
// its sentinel: errors.Is(err, ErrForbidden) holds for the refusal of an ambient addressee.
const (
	// CodeNativeCompletionMissing identifies a native turn that ended without preparing a Work action.
	CodeNativeCompletionMissing = "native_completion_missing"
	// CodeNativeIntentStale identifies a prepared action whose target changed before completion.
	CodeNativeIntentStale = "native_intent_stale"
	// CodeAmbientNotAddressable is the code of ErrForbidden for a command that names the ambient as its recipient
	// (K99): nothing is assigned, delegated, handed over, asked or sent to it, and it accepts no request.
	CodeAmbientNotAddressable = "ambient_not_addressable"

	// CodeDelegateViaCooperator is the code of ErrForbidden for a delegation of the representative to anyone but the
	// cooperator in a work that has one (K109).
	CodeDelegateViaCooperator = "delegate_via_cooperator"

	// CodePostViaCooperator is the code of ErrForbidden for a task posted to a role by anyone but the cooperator of the work
	// (IMPL-070, D-126): the board of tasks is the cooperator's.
	CodePostViaCooperator = "post_via_cooperator"

	// CodePartNotYours refuses control of a part outside the current actor's authority.
	CodePartNotYours = "part_not_yours"
	// CodeReturnProjectBoard directs project changes to replan.
	CodeReturnProjectBoard = "return_project_board"
	// CodeReturnSpent means the representative already returned a part of this request since the owner's last word.
	CodeReturnSpent = "return_spent"
	// CodeReturnWithoutGround means the return lacked a verified condition or owner quote.
	CodeReturnWithoutGround = "return_without_ground"
	// CodeQuestionOpen means the representative has an unanswered question shown in this turn.
	CodeQuestionOpen = "question_open"
	// CodeReturnRoundsUsed refuses a return after the part's fix and take-over budget has run out.
	CodeReturnRoundsUsed = "return_rounds_used"
	// CodeDecisionRequired refuses the first delegation to a writing role without an engineering decision.
	CodeDecisionRequired = "decision_required"

	// CodeCoopUnavailable is the code of ErrForbidden for a record of the cooperation in a work whose Core did not announce
	// the protocol (Work.Coop is false, K117): its journal would hold what that Core cannot read.
	CodeCoopUnavailable = "coop_unavailable"

	// CodeCoopLimit is the code of ErrInvalidTransition for a command that a limit of the work refuses, such as the
	// continue actions of an item (K89).
	CodeCoopLimit = "coop_limit"

	// CodeFilesUnsupported is the code of ErrForbidden for an action that attaches files in a work whose Core did not announce that it takes
	// the files of the texts of agents (Work.FilesOut is false): the text would reach it without the files.
	CodeFilesUnsupported = "files_unsupported"

	// CodeNotFromCoordination is the code of ErrForbidden for a delegation, a question or a wait from the coordination
	// item of the cooperator (K123): the coordination item never waits, so it always takes the next signal. The cooperator
	// delegates from its own part and asks the person on it.
	CodeNotFromCoordination = "not_from_coordination"
	// CodeAmbientOnlyObserves is the code of ErrForbidden for any action of the ambient other than the submit of an
	// observation (K91, INV-10): it sends nothing to a person or a participant, asks, delegates, assigns, waits or
	// publishes nothing.
	CodeAmbientOnlyObserves = "ambient_only_observes"

	// CodeObserveRepeat is the code of ErrForbidden for a request of the cooperator to observe an item it already asked
	// about while its turns move nothing (K123, IMPL-067 F-005): an observation and the request for the next one are no
	// progress, so the cycle of them ends here, and the idle turns lead to the pause and the notice of the owner.
	CodeObserveRepeat = "observe_repeat"

	// CodeReviewOnlySubmits is the code of ErrForbidden for any action of a turn on the review of the cooperator other than
	// the submit of the review (IMPL-067 F-024): the reviewer judges in a context of its own and changes nothing itself.
	CodeReviewOnlySubmits = "review_only_submits"

	// CodeNotHeld is the code of ErrInvalidTransition for the owner's command to resume a work that is not held (OQ-34,
	// ResumeWork): there is nothing to lift, so the command is refused and not shown as applied. It is a refusal of an
	// owner's command, never of the action of a model, so no attempt keeps it (KnownRefusalCode is false).
	CodeNotHeld = "not_held"

	// CodeAlreadyPaused is the code of ErrInvalidTransition for the owner's command to pause a cooperator the owner paused
	// already (PauseCooperator). Like CodeNotHeld it is a refusal of an owner's command, never of a model's action.
	CodeAlreadyPaused = "already_paused"

	// CodeCopyNotReleased is the code of ErrInvalidTransition for the action release_box of the cooperator when the state of the work does not let
	// the copy go (IMPL-071, D-143): a task or a move is open, or the copy is not active or the folder is blocked. The neighbour works, the terminal
	// and the disk are judged by the computer afterwards and end in the last operation of the resource (needs_owner among them).
	CodeCopyNotReleased = "copy_not_released"

	// CodeDecisionsUnavailable is the code of ErrForbidden for an action on the journal of decisions in a work whose Core did not announce
	// work_decisions_v1 (Work.Decisions is false, IMPL-071, D-147): its journal would hold what that Core cannot read.
	CodeDecisionsUnavailable = "decisions_unavailable"
	// CodeDecisionInvalid is the code of ErrInvalid for an entry of the journal that is empty, too long or on more than one line, for a source that
	// is no message of the owner of the work, and for a revision that removes and adds nothing.
	CodeDecisionInvalid = "decision_invalid"
	// CodeDecisionDuplicate is the code of ErrConflict for an entry whose text an active entry has already.
	CodeDecisionDuplicate = "decision_duplicate"
	// CodeDecisionUnknown is the code of ErrNotFound for an id of a revision that no active entry has.
	CodeDecisionUnknown = "decision_unknown"
	// CodeDecisionsFull is the code of ErrInvalidTransition for an entry or a revision that would pass MaxDecisions entries or MaxDecisionsBytes bytes.
	CodeDecisionsFull = "decisions_full"

	// CodeHandoffUnavailable is the code of ErrForbidden for a handoff in a work whose Core did not announce work_handoff_v1 (Work.Handoff is false,
	// IMPL-072, D-148).
	CodeHandoffUnavailable = "handoff_unavailable"
	// CodeHandoffInvalid is the code of ErrInvalid for a handoff that does not say what is done and what comes next, that passes its bounds, or that
	// is missing from a continue or a wait of a turn whose schema asks for one.
	CodeHandoffInvalid = "handoff_invalid"

	// CodeExchangeInvalid is the code of a refused exchange between works (IMPL-072 A8): a target that is this work, another owner's or not here,
	// a kind, a text, a source or a reply that is not one.
	CodeExchangeInvalid = "exchange_invalid"

	// CodeSessionUnavailable is the code of ErrForbidden for renew_session or session_policy in a work without sessions of tasks (Work.TaskSession is
	// false) or the cooperation protocol (IMPL-072, D-148).
	CodeSessionUnavailable = "session_unavailable"
	// CodeSessionInvalid is the code of a refused renew_session or session_policy: an item that is not a task of this work with a session and still
	// open, or a policy that is neither renew nor pause.
	CodeSessionInvalid = "session_invalid"

	// CodeItemNotFailed is the code of ErrInvalidTransition for starting again an item that is not a failed task (RetryItem, Assign, IMPL-119).
	CodeItemNotFailed = "item_not_failed"
	// CodeOutcomeUnconfirmed is the code of ErrInvalidTransition for starting again a task with an attempt whose outcome is not confirmed: only
	// the reconciliation of the owner settles it (Reconcile).
	CodeOutcomeUnconfirmed = "outcome_unconfirmed"
	// CodeItemReplaced is the code of ErrInvalidTransition for starting again a task whose result nothing waits for any more.
	CodeItemReplaced = "item_replaced"
	// CodeRetryUsed is the code of ErrForbidden for the cooperator that starts one task again a second time.
	CodeRetryUsed = "retry_used"

	// CodeNotPaused is the code of ErrInvalidTransition for the owner's command to resume a cooperator that is not paused
	// (ResumeCooperator): there is nothing to lift. It is a refusal of an owner's command, never of a model's action.
	CodeNotPaused = "not_paused"

	// CodeWorkStopped refuses a command that would give a stopped work something to do: the owner stopped the whole work (StopWork), so
	// it takes no message, no clarification and no exchange any more; its history stays.
	CodeWorkStopped = "work_stopped"
	// CodeProjectConditionsUnsorted refuses a delegation that did not classify every offered project condition.
	CodeProjectConditionsUnsorted = "project_conditions_unsorted"
	// CodeConditionNeedsOwnerWords refuses a preference without a qualifying message from the owner.
	CodeConditionNeedsOwnerWords = "condition_needs_owner_words"
)

// refusalHint returns the fixed sentence the next turn of a model shows after the code of a refusal of its previous action
// (Attempt.RefusalCode), and "" for a string that is no code of a refusal of this package. The sentence is a word of the
// platform, never a text of the refusal: the text names what the model wrote.
func refusalHint(code string) string {
	switch code {
	case CodeProjectConditionsUnsorted:
		return "Put every offered project condition in fromProject or notHere."
	case CodeConditionNeedsOwnerWords:
		return "Remember conditions only from the owner's own words about revising a previous result."
	case CodeDevelopmentPacket:
		return "Check the Development stage in the Work data. Use its hand-in format and existing results. Do not repeat a change, publish or bypass an unfinished check."
	case CodeNativeCompletionMissing:
		return "The native turn ended without a prepared Work action. Use the Work skill to prepare the intended completion."
	case CodeNativeIntentStale:
		return "The prepared action was not applied because its target changed. Read the current task and receipt before correcting it."
	case CodeAmbientNotAddressable:
		return "The ambient is no recipient: nothing is assigned, delegated, handed over, asked or sent to it."
	case CodeDelegateViaCooperator:
		return "The representative hands a part only to the cooperator of the work."
	case CodePostViaCooperator:
		return "Only the cooperator posts a task to a role; name a participant of the work instead."
	case CodePartNotYours:
		return "You can stop or return only a part you posted yourself."
	case CodeReturnProjectBoard:
		return "Use replan to change the course of a project board."
	case CodeReturnSpent:
		return "You already returned a part of this request. Ask the owner whether to fix it again, accept as is, or stop."
	case CodeReturnWithoutGround:
		return "Name a numbered Done when condition or quote the owner's exact words and provide their message id."
	case CodeQuestionOpen:
		return "Answer the participant, relay the question to the owner, or dismiss it before submitting."
	case CodeReturnRoundsUsed:
		return "This part used all its rounds of changes. Accept it with the gap named, stop it with a replacement, or send the representative one question for the owner."
	case CodeDecisionRequired:
		return "Before you hand out the first change on this board, fill decision: breaks, verify, simpler, undo — one line each, in the owner's language."
	case CodeCoopUnavailable:
		return "This work records no status, condition or observation."
	case CodeCoopLimit:
		return "A limit of the work refused the action; do not repeat it."
	case CodeFilesUnsupported:
		return "The server does not support files yet: submit the text without files, or tell the person the file could not be attached."
	case CodeNotFromCoordination:
		return "The coordination item does not delegate, ask or wait; do that from your own part."
	case CodeAmbientOnlyObserves:
		return "The ambient only submits the observation of its item."
	case CodeObserveRepeat:
		return "You already asked to observe that item and nothing moved the work since; do not ask again until something moves."
	case CodeReviewOnlySubmits:
		return "The review of the cooperator ends with one submit of the review; it sends, asks, delegates and waits for nothing."
	case CodeCopyNotReleased:
		return "The copy of the project is not taken away: a task or a move is open, or the copy is not active. Ask again when every task is done, " +
			"or tell the person that the copy can be taken away."
	case CodeDecisionsUnavailable:
		return "This work keeps no journal of decisions; record none."
	case CodeDecisionInvalid:
		return "A decision is one sentence on one line of at most 400 bytes; a source is the id of a message of the owner that the work data shows; a revision removes or adds something."
	case CodeDecisionDuplicate:
		return "An entry of the journal says this already; do not record it again."
	case CodeDecisionUnknown:
		return "No active entry has that id; take the ids from the section Decisions and constraints of the work data."
	case CodeDecisionsFull:
		return "The journal is full: merge the entries that say one thing and remove the ones that no longer apply with one revise_decisions, then record again."
	case CodeExchangeInvalid:
		return "An exchange goes to another work of this owner on this computer, as a note, a request or a result of 1 to 8 KiB, from an item of this work; a reply names an exchange received from that work."
	case CodeHandoffUnavailable:
		return "This work keeps no handoff; end the turn without one."
	case CodeSessionUnavailable:
		return "This work keeps no sessions of tasks; renew_session and session_policy do nothing here."
	case CodeItemNotFailed:
		return "Only a failed task is started again."
	case CodeOutcomeUnconfirmed:
		return "The outcome of an attempt of this task is not confirmed, so it is not started again: the owner reconciles it in the Work."
	case CodeItemReplaced:
		return "Nothing waits for the result of this task any more; post a new task if the work still needs it."
	case CodeRetryUsed:
		return "You already started this task again once. Hand the work to another participant as a new part, change the task, or split it."
	case CodeSessionInvalid:
		return "renew_session names an open task of this work that has a session (the item ids of the work data); session_policy takes onLimit renew or pause."
	case CodeHandoffInvalid:
		return "A continue or a wait leaves a handoff: what is done and how it was checked, and the next step, each at most 2 KiB; what remains, what was rejected and unconfirmed effects when there are any."
	case CodeBatchUnverified:
		return "accept_part waits until the computer has checked the whole batch of this part on its current version and the checks passed; " +
			"the checks run by themselves once every part is handed in. When they failed, return the part to its executor or open a diagnostic task instead of accepting it."
	case CodeResultNotShown:
		return "accept_part waits until the whole result of the part was shown to you: read it under the parts you may accept " +
			"(take continue for the next part of a long result), then accept the part."
	case CodeOwnerMessageRouted:
		return "Answer the owner on the assignment created for their message. Submit this inbox turn with audience=team."
	case CodeAlreadyTold:
		return "The owner already received these words. Submit with audience=team."
	}
	return ""
}

// KnownRefusalCode reports whether code is a code of a refusal of this package, the only codes an attempt keeps.
func KnownRefusalCode(code string) bool {
	return refusalHint(code) != ""
}

// codedError is a refusal that carries a code besides its sentinel.
type codedError struct {
	sentinel error
	code     string
	msg      string
}

// Error describes the refusal with its code.
func (e codedError) Error() string {
	return fmt.Sprintf("%s: %s (%s)", e.sentinel.Error(), e.msg, e.code)
}

// Unwrap lets errors.Is match the sentinel of the refusal.
func (e codedError) Unwrap() error {
	return e.sentinel
}

// coded returns a refusal of the sentinel with a code and a message.
func coded(sentinel error, code, format string, args ...any) error {
	return codedError{sentinel: sentinel, code: code, msg: fmt.Sprintf(format, args...)}
}

// RefusalCode returns the code of a refusal that has one, and an empty string for any other error.
func RefusalCode(err error) string {
	if ce, ok := errors.AsType[codedError](err); ok {
		return ce.code
	}
	return ""
}

// ownerRefusalMessage returns the sentence the owner reads for a refusal of an owner's command that keeps a code of its own in
// a receipt (CodeNotHeld, CodeAlreadyPaused, CodeNotPaused and the codes of RetryItem), and false for any other string.
func ownerRefusalMessage(code string) (string, bool) {
	switch code {
	case CodeNotHeld:
		return "the work is not held, so there is nothing to resume", true
	case CodeAlreadyPaused:
		return "the cooperator is already paused by the owner", true
	case CodeNotPaused:
		return "the cooperator is not paused, so there is nothing to resume", true
	case CodeItemNotFailed:
		return "the item is not a failed task, so it is not started again", true
	case CodeOutcomeUnconfirmed:
		return "the outcome of an attempt of the task is not confirmed; reconcile it first", true
	case CodeItemReplaced:
		return "nothing waits for the result of the task any more", true
	}
	return "", false
}

// OwnerRefusalCode returns the code of err when it is a refusal of an owner's command that keeps a code of its own in a
// receipt (ownerRefusalMessage), and an empty string for any other error. A store keeps such a
// refusal under this code, so a repeated command answers the same code (OwnerRefusal).
func OwnerRefusalCode(err error) string {
	code := RefusalCode(err)
	if _, ok := ownerRefusalMessage(code); ok {
		return code
	}
	return ""
}

// OwnerRefusal returns the refusal of an owner's command a receipt keeps under code (OwnerRefusalCode), and nil for any
// other string. The refusal matches its sentinel and carries the code, as the refusal of the transition did.
func OwnerRefusal(code string) error {
	if msg, ok := ownerRefusalMessage(code); ok {
		return coded(ErrInvalidTransition, code, "%s", msg)
	}
	return nil
}

// StaleRevisionError is the typed refusal of an assignment whose expected
// revision no longer matches the item. Current holds a copy of the item as it is
// now, so the caller can answer without another read.
type StaleRevisionError struct {
	Current Item
}

// Error describes the stale revision and the revision the item has now.
func (e StaleRevisionError) Error() string {
	return fmt.Sprintf("%s: item %q is at revision %d", ErrStaleRevision.Error(), e.Current.ID, e.Current.Revision)
}

// Unwrap lets errors.Is match ErrStaleRevision.
func (e StaleRevisionError) Unwrap() error {
	return ErrStaleRevision
}

// IsRefusal reports whether err is a deterministic refusal of the domain, the
// kind a receipt may store. Infrastructure errors are not refusals, and nil is
// not a refusal either.
func IsRefusal(err error) bool {
	for _, sentinel := range []error{
		ErrConflict, ErrStaleRevision, ErrAmbiguous, ErrNotFound,
		ErrInvalidTransition, ErrForbidden, ErrInvalid,
	} {
		if errors.Is(err, sentinel) {
			return true
		}
	}
	return false
}
