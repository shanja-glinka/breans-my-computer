package work

import (
	"slices"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
)

// ServiceInterruptedAction is the service code of the question about an external action the representative began before its turn was cut
// off (D-246). Its value "action" is the kind of the action ([ExternalAction]).
const ServiceInterruptedAction = "interrupted_action"

const interruptedQuestionPrefix = "interrupted-"

// askInterruptedAction makes the unconfirmed action of the representative one question to the owner, in the same step that records the
// end of its attempt. A write to Telegram is asked about by the owner of its receipts, who knows the recipient.
func askInterruptedAction(next *State, ii int, facts *Evidence, ref string, origin threadcore.Origin) []Event {
	ai := next.unconfirmedAttempt(next.Items[ii])
	if ai < 0 || next.Stopped() {
		return nil
	}
	_, action := externalReason(next.Attempts[ai].FailureReason)
	id := interruptedQuestionPrefix + next.Attempts[ai].ID
	if action == ExternalTelegram || next.questionIndex(id) >= 0 {
		return nil
	}
	it := &next.Items[ii]
	closeAskedAttempt(*next, it, &next.Attempts[ai], facts)
	it.State, it.WaitReason, it.WaitDetail = ItemWaiting, WaitQuestion, ""
	ev := newEvent(next, EventQuestionAsked, it.ID, ref, origin)
	next.Questions = append(next.Questions, Question{
		ID: id, ItemID: it.ID, AskedBy: next.Work.RepresentativeID,
		Text: "Меня прервали на середине действия: " + interruptedActionWords(action) + ". Чем оно кончилось, я не знаю. Проверьте, пожалуйста: сработало?",
		Options: []QuestionOption{
			{Label: "Да, сработало", Value: string(FindingHappened)},
			{Label: "Нет, повтори", Value: string(FindingNotHappened)},
		},
		ServiceAction: ServiceInterruptedAction, ServiceParams: []ServiceParam{{Key: "action", Value: string(action)}},
	})
	return []Event{ev}
}

// interruptedActionWords names an external action for the owner without the name its author gave the tool.
func interruptedActionWords(action ExternalAction) string {
	switch action {
	case ExternalGitHubPush:
		return "отправка на GitHub"
	case ExternalGitHubRepo:
		return "создание репозитория на GitHub"
	default:
		return "команда на вашем компьютере"
	}
}

// unconfirmedAttempt returns the attempt whose external action the owner has not judged, for the root task of an owner's request that the
// representative does itself; -1 for any other item, which waits for the reconciliation of the owner.
func (s State) unconfirmedAttempt(it Item) int {
	if _, err := s.ownerAssignment(it.ID); err != nil || it.AssigneeID != s.Work.RepresentativeID || !isHumanRoot(it) ||
		s.Project.review(it.ID) >= 0 || it.State != ItemWaiting || it.WaitReason != WaitExecutor {
		return -1
	}
	ai := s.currentAttempt(it.ID, it.Generation)
	if ai < 0 || s.Attempts[ai].Outcome != OutcomeUnknownEffect {
		return -1
	}
	if prefix, _ := externalReason(s.Attempts[ai].FailureReason); prefix != externalUnconfirmed {
		return -1
	}
	return ai
}

// closeAskedAttempt ends the attempt a question to the owner is about. It counts no attempt: the owner decides whether the action is
// repeated. An attempt whose run is not proved to have ended keeps that debt, and the answer then waits for the proof (D-245).
func closeAskedAttempt(s State, it *Item, att *Attempt, facts *Evidence) {
	att.Outcome = OutcomeFailed
	awaitInterruptedRun(s, it, att, facts)
}

// settleAskedAction writes the owner's answer about an unconfirmed action into the attempt the question was about, so the next turn reads
// it as a fact. A question taken down without an answer leaves the action unconfirmed. The item is ready when it returns, or waits until
// the previous run is proved to have ended.
func settleAskedAction(next *State, q Question, answer string) {
	it := &next.Items[next.itemIndex(q.ItemID)]
	ai := next.currentAttempt(it.ID, it.Generation)
	if q.ServiceAction == ServiceInterruptedAction {
		ai = next.pendingAction(it.ID, "")
	} else if !q.Choice || q.ServiceAction == "" {
		return
	}
	if ai < 0 || q.AskedBy != next.Work.RepresentativeID {
		return
	}
	att := &next.Attempts[ai]
	prefix, action := externalReason(att.FailureReason)
	if prefix != externalUnconfirmed || att.Outcome != OutcomeFailed && att.ReconciledOutcome == "" {
		return
	}
	if q.ServiceAction == ServiceInterruptedAction {
		switch ReconcileFinding(answer) {
		case FindingHappened:
			att.FailureReason = externalDone + ":" + string(action)
		case FindingNotHappened:
			att.FailureReason = externalNotDone + ":" + string(action)
		}
	} else {
		switch slices.IndexFunc(q.Options, func(o QuestionOption) bool { return o.Value == answer }) {
		case -1:
		case 0:
			att.FailureReason = externalDone + ":" + string(action)
		default:
			att.FailureReason = externalNotDone + ":" + string(action)
		}
	}
	it.FailureReason = att.FailureReason
	if att.ReconciledOutcome != "" && it.State == ItemReady {
		it.State, it.WaitReason, it.WaitDetail = ItemWaiting, WaitRunEnd, WaitDetailRunEnd
	}
}

// ExternalFinding returns what the owner said about the external action an attempt began; false while nobody has judged it.
func (s State) ExternalFinding(executionRequestID string) (ExternalAction, ReconcileFinding, bool) {
	ai := s.attemptIndex(executionRequestID)
	if ai < 0 {
		return "", "", false
	}
	switch prefix, action := externalReason(s.Attempts[ai].FailureReason); {
	case prefix == externalDone && s.Attempts[ai].Outcome != OutcomeUnknownEffect:
		return action, FindingHappened, true
	case prefix == externalNotDone:
		return action, FindingNotHappened, true
	}
	return "", "", false
}

// pendingAction finds an unresolved action from the representative's question, even across subsequent attempts.
func (s State) pendingAction(itemID string, kind ExternalAction) int {
	for i, a := range slices.Backward(s.Attempts) {
		if a.ItemID != itemID {
			continue
		}
		prefix, action := externalReason(a.FailureReason)
		if prefix != externalUnconfirmed || action == ExternalTelegram || kind != "" && action != kind {
			continue
		}
		qi := s.questionIndex(interruptedQuestionPrefix + a.ID)
		if qi >= 0 && s.Questions[qi].ItemID == itemID && s.Questions[qi].ServiceAction == ServiceInterruptedAction {
			return i
		}
	}
	return -1
}

// ActionPending prevents a retry of the same kind of external action on this assignment or a delegated part of it.
func (s State) ActionPending(itemID string, kind ExternalAction) bool {
	ii := s.itemIndex(itemID)
	return ii >= 0 && s.pendingAction(s.Items[s.assignmentRoot(ii)].ID, kind) >= 0
}

// bindActionClarification lets the representative offer the same explicit decision after a free answer.
// An unrelated question or a different label cannot grant permission to retry.
func (s State) bindActionClarification(q *Question) {
	if q.internal() || q.AskedBy != s.Work.RepresentativeID || len(q.Options) != 2 {
		return
	}
	ai := s.pendingAction(q.ItemID, "")
	if ai < 0 {
		return
	}
	original := s.Questions[s.questionIndex(interruptedQuestionPrefix+s.Attempts[ai].ID)]
	if slices.Equal(q.Options, original.Options) {
		q.ServiceAction = original.ServiceAction
		q.ServiceParams = slices.Clone(original.ServiceParams)
	}
}
