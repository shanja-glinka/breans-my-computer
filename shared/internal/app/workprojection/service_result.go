package workprojection

import (
	"strconv"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// The service results of the representative. Some actions of a participant (accepting a part or a request, answering a
// question, assigning, handing the lead over, rewriting a goal, asking for an observation, publishing the status) change the
// work and then end the attempt with a one-line result, because the domain needs a text to end it (K124). The line is the
// journal's record of the action for the participants and the models that read the journal: it is no answer to the person.
//
// The line is told from an answer by the typed origin it is written with, a [ServiceAction], and never by its words: the
// runtime builds the line and its action here in one value, the computer carries the action with the result, Core stores it
// with the text, and every reader (the replies of the work, the thread, the client) asks that mark. A result in the words of a
// participant has no action, however alike its words are to one of the lines. These builders are the only place the wording
// lives, for the models that read the journal; a journal written before the mark existed has none and reads as plain text.

// ServiceAction is the word of the action of the representative whose one-line result a text is. The words are part of the
// wire (PayloadResult.ServiceAction) and of the GraphQL type WorkThreadText (serviceAction); a word is never renamed.
type ServiceAction string

// The service actions of the representative, one for each of the lines below.
const (
	// ServiceStoppedPart is the action that stopped a part.
	ServiceStoppedPart ServiceAction = "stopped_part"
	// ServiceReturnedPart is the action that returned a result for correction.
	ServiceReturnedPart ServiceAction = "returned_part"
	// ServiceAcceptedPart is the action that accepted a part.
	ServiceAcceptedPart ServiceAction = "accepted_part"
	// ServiceAnsweredQuestion is the action that answered a question.
	ServiceAnsweredQuestion ServiceAction = "answered_question"
	// ServiceAcceptedRequest is the action that accepted a request of the person as an item.
	ServiceAcceptedRequest ServiceAction = "accepted_request"
	// ServiceAssigned is the action that assigned items.
	ServiceAssigned ServiceAction = "assigned"
	// ServiceAcceptedLead is the action that accepted the lead of an item.
	ServiceAcceptedLead ServiceAction = "accepted_lead"
	// ServiceProposedHandover is the action that proposed handing the lead over.
	ServiceProposedHandover ServiceAction = "proposed_handover"
	// ServiceRewroteGoal is the action that rewrote the goal of an item.
	ServiceRewroteGoal ServiceAction = "rewrote_goal"
	// ServiceAskedObserve is the action that asked the ambient to observe an item.
	ServiceAskedObserve ServiceAction = "asked_observe"
	// ServicePublishedStatus is the action that published the status of the work.
	ServicePublishedStatus ServiceAction = "published_status"
	// ServiceAskedBoxRelease is the action that asked to take the copy of the project away (IMPL-071, D-143).
	ServiceAskedBoxRelease ServiceAction = "asked_box_release"
	// ServiceNotedDecision is the action that wrote one decision into the journal of the work (IMPL-071, D-147).
	ServiceNotedDecision ServiceAction = "noted_decision"
	// ServiceRevisedDecisions is the action that revised the journal of the work (IMPL-071, D-147).
	ServiceRevisedDecisions ServiceAction = "revised_decisions"
	// ServiceMessagedWork is the line of an attempt of the cooperator that sent an exchange to another work (IMPL-072 A8).
	ServiceMessagedWork ServiceAction = "messaged_work"
	// ServiceAcceptedExchange, ServiceAcceptedExchangeResult and ServiceRefusedExchange are the lines of an attempt of the cooperator that took a
	// request of another work as a task, accepted a result of another work, or refused either (IMPL-072 A8 step 4).
	ServiceAcceptedExchange       ServiceAction = "accepted_exchange"
	ServiceAcceptedExchangeResult ServiceAction = "accepted_exchange_result"
	ServiceRefusedExchange        ServiceAction = "refused_exchange"
	// ServiceRenewedSession is the line of an attempt of the cooperator that renewed the session of a task (IMPL-072 A2, renew_session).
	ServiceRenewedSession ServiceAction = "renewed_session"
	// ServiceSetSessionPolicy is the line of an attempt of the cooperator that chose the policy of sessions at their budget (IMPL-072, session_policy).
	ServiceSetSessionPolicy ServiceAction = "set_session_policy"
	// ServiceRelayedQuestion, ServiceDismissedQuestion and ServiceRoutedMessage are the lines of a turn of the representative that passed a
	// colleague's question to the owner, took a question down, or made a message of the owner an answer or a task (IMPL-119).
	ServiceRelayedQuestion   ServiceAction = "relayed_question"
	ServiceDismissedQuestion ServiceAction = "dismissed_question"
	ServiceRoutedMessage     ServiceAction = "routed_message"
	// ServiceTelegramSent and ServiceTelegramFailed are the lines of the receipt of a Telegram write the assignment of the person made; the
	// values are peer, message_id (the ids Telegram gave) and code (the safe word of a failure) (IMPL-084).
	ServiceTelegramSent   ServiceAction = "telegram_sent"
	ServiceTelegramFailed ServiceAction = "telegram_failed"
	// ServiceTelegramAsk is the question of the representative whether a Telegram write whose receipt is unknown went out; the value is peer.
	ServiceTelegramAsk ServiceAction = "telegram_ask"
	// ServiceInterruptedAction is the question of the representative about an external action it began before its turn was cut off (D-246); the
	// value is action: github_push, github_repo or command. A client that does not know the word shows the text of the question.
	ServiceInterruptedAction ServiceAction = work.ServiceInterruptedAction
	// ServiceTelegramClosed is the line that a Telegram write whose receipt stayed unknown was settled as closed with its assignment, so nobody
	// is asked.
	ServiceTelegramClosed ServiceAction = "telegram_closed"
)

// The keys of the values of a service line (work.ServiceParam), part of the wire with the words.
const (
	// ServiceParamPeer is the name of the chat of a Telegram write.
	ServiceParamPeer = "peer"
	// ServiceParamMessageID is the message id or ids Telegram gave a write.
	ServiceParamMessageID = "message_id"
	// ServiceParamCode is the safe code of a failed write.
	ServiceParamCode = "code"
)

// MaxServiceActionBytes bounds a service action word on the wire and in the projection. Core keeps a word it does not know
// (a newer computer), within this bound, and reads it as a service result like any other.
const MaxServiceActionBytes = 32

// Bounds of the values of a service line on the wire and in the projection, equal to those of the local core (work.MaxServiceParams and the
// bounds next to it). A value out of them is dropped on the way in, so a computer that wrote it badly costs the value and not the event.
const (
	// MaxServiceParams bounds the values one text carries.
	MaxServiceParams = 4
	// MaxServiceParamKeyBytes bounds the key of a value.
	MaxServiceParamKeyBytes = 16
	// MaxServiceParamValueBytes bounds a value.
	MaxServiceParamValueBytes = 256
)

// ServiceLine is the result a service action ends its attempt with: the action and its one-line text for the journal.
type ServiceLine struct {
	Action ServiceAction
	Text   string
}

// RelayedQuestion is the line of an attempt that passed a colleague's question to the owner.
func RelayedQuestion() ServiceLine {
	return ServiceLine{ServiceRelayedQuestion, "Forwarded the question to the owner."}
}

// DismissedQuestion is the line of an attempt that took a question down and wrote no words about it.
func DismissedQuestion() ServiceLine {
	return ServiceLine{ServiceDismissedQuestion, "Took down the question."}
}

// RoutedMessage is the line of an attempt that made a message of the owner an answer to a question or a task.
func RoutedMessage() ServiceLine {
	return ServiceLine{ServiceRoutedMessage, "Routed the owner's message."}
}

// StoppedPart is the line of an attempt that stopped the part itemID.
func StoppedPart(itemID string) ServiceLine {
	return ServiceLine{ServiceStoppedPart, "Stopped part " + itemID + "."}
}

// ReturnedPart is the line of an attempt that returned the part itemID for correction.
func ReturnedPart(itemID string) ServiceLine {
	return ServiceLine{ServiceReturnedPart, "Returned part " + itemID + " for correction."}
}

// AcceptedPart is the line of an attempt that accepted the part itemID.
func AcceptedPart(itemID string) ServiceLine {
	return ServiceLine{ServiceAcceptedPart, "Accepted part " + itemID + "."}
}

// AnsweredQuestion is the line of an attempt that answered the question questionID.
func AnsweredQuestion(questionID string) ServiceLine {
	return ServiceLine{ServiceAnsweredQuestion, "Answered question " + questionID + "."}
}

// AcceptedRequest is the line of an attempt that accepted the request message as the item itemID.
func AcceptedRequest(messageID, itemID string) ServiceLine {
	return ServiceLine{ServiceAcceptedRequest, "Accepted request " + messageID + " as item " + itemID + "."}
}

// Assigned is the line of an attempt that assigned n items.
func Assigned(n int) ServiceLine {
	return ServiceLine{ServiceAssigned, "Assigned " + strconv.Itoa(n) + " item(s)."}
}

// AcceptedLead is the line of an attempt that accepted the lead of the item itemID.
func AcceptedLead(itemID string) ServiceLine {
	return ServiceLine{ServiceAcceptedLead, "Accepted the lead of item " + itemID + "."}
}

// ProposedHandover is the line of an attempt that proposed handing the lead over to the participant to.
func ProposedHandover(to string) ServiceLine {
	return ServiceLine{ServiceProposedHandover, "Proposed handing the lead over to " + to + "."}
}

// RewroteGoal is the line of an attempt that rewrote the goal of the item itemID.
func RewroteGoal(itemID string) ServiceLine {
	return ServiceLine{ServiceRewroteGoal, "Rewrote the goal of item " + itemID + "."}
}

// AskedObserve is the line of an attempt that asked the ambient to observe the item itemID as the item observationID.
func AskedObserve(itemID, observationID string) ServiceLine {
	return ServiceLine{ServiceAskedObserve, "Asked the ambient to observe item " + itemID + " as " + observationID + "."}
}

// AskedBoxRelease is the line of an attempt that asked to take the copy of the project away.
func AskedBoxRelease() ServiceLine {
	return ServiceLine{ServiceAskedBoxRelease, "Asked to take the copy of the project away."}
}

// NotedDecision is the line of an attempt that wrote one decision into the journal of the work.
func NotedDecision() ServiceLine {
	return ServiceLine{ServiceNotedDecision, "Noted a decision of the owner in the journal of the work."}
}

// MessagedWork is the line of an attempt that sent an exchange of the kind to the work workID.
func MessagedWork(kind, workID string) ServiceLine {
	return ServiceLine{ServiceMessagedWork, "Sent a " + kind + " to work " + workID + "."}
}

// AcceptedExchange is the line of an attempt that took the request exchangeID of another work as the task itemID.
func AcceptedExchange(exchangeID, itemID string) ServiceLine {
	return ServiceLine{ServiceAcceptedExchange, "Took request " + exchangeID + " of another work as task " + itemID + "."}
}

// AcceptedExchangeResult is the line of an attempt that accepted the result exchangeID of another work.
func AcceptedExchangeResult(exchangeID string) ServiceLine {
	return ServiceLine{ServiceAcceptedExchangeResult, "Accepted result " + exchangeID + " of another work."}
}

// RefusedExchange is the line of an attempt that refused the exchange exchangeID of another work.
func RefusedExchange(exchangeID string) ServiceLine {
	return ServiceLine{ServiceRefusedExchange, "Refused exchange " + exchangeID + " of another work."}
}

// RenewedSession is the line of an attempt that made the next turn of the task itemID start a new session.
func RenewedSession(itemID string) ServiceLine {
	return ServiceLine{ServiceRenewedSession, "The next turn of task " + itemID + " starts a new session from the Work data and its handoff."}
}

// SetSessionPolicy is the line of an attempt that chose what happens to a session of a task at its budget.
func SetSessionPolicy(onLimit string) ServiceLine {
	return ServiceLine{ServiceSetSessionPolicy, "A session of a task that reaches its budget: " + onLimit + "."}
}

// RevisedDecisions is the line of an attempt that removed removed entries from the journal of the work and wrote added entries into it.
func RevisedDecisions(removed, added int) ServiceLine {
	return ServiceLine{ServiceRevisedDecisions, "Revised the journal of the work: removed " + strconv.Itoa(removed) + ", added " + strconv.Itoa(added) + " entr(ies)."}
}

// PublishedStatus is the line of an attempt that published the status of the work.
func PublishedStatus() ServiceLine {
	return ServiceLine{ServicePublishedStatus, "Published the status of the work."}
}
