package work

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
)

const (
	maxStopPartReason             = 400
	maxReturnReason               = 800
	maxOwnerQuoteBytes            = 1200
	signalLeadAccepted SignalKind = "lead_accepted_version"
	cascadeStopReason             = "Остановлено: задача шла следом за остановленной."
)

// OwnerQuote attributes a passage of the owner's words to its original message.
type OwnerQuote struct {
	MessageID string `json:"messageId"`
	Text      string `json:"text"`
}

// PartReturn records the latest return of a part and any verified grounds for it.
type PartReturn struct {
	By         string      `json:"by"`
	Reason     string      `json:"reason"`
	Criterion  int         `json:"criterion,omitempty"`
	OwnerQuote *OwnerQuote `json:"ownerQuote,omitempty"`
	Seq        int64       `json:"seq"`
	Attempt    string      `json:"attempt"`
	// ResultAttempt is the result that was returned, so accepting it unchanged never teaches the condition.
	ResultAttempt string `json:"resultAttempt,omitempty"`
}

// StopPartInput names the authored part to stop and optionally the task taking its place.
type StopPartInput struct {
	CommandRef, ExecutionRequestID, ItemID, Reason, NoteID string
	Origin                                                 threadcore.Origin
	Replacement                                            *DelegatePart
}

// ReturnPartInput identifies a shown result and the correction the author requests.
type ReturnPartInput struct {
	CommandRef, ExecutionRequestID, ItemID, Reason, FixItemID, NoteID string
	Origin                                                            threadcore.Origin
	Criterion                                                         int
	OwnerQuote                                                        *OwnerQuote
}

// StopPart lets the current cooperator stop its own part and optionally post its replacement.
func (s State) StopPart(in StopPartInput) (State, []Event, []Outgoing, error) {
	actor, ii, err := s.partControlTarget(in.CommandRef, in.Origin, in.ExecutionRequestID, in.ItemID)
	if err != nil {
		return s, nil, nil, err
	}
	if actor != s.cooperator() {
		return s, nil, nil, coded(ErrForbidden, CodePartNotYours, "only the cooperator stops parts")
	}
	part := s.Items[ii]
	if part.State == ItemDone || part.State == ItemStopping || part.State == ItemStopped {
		return s, nil, nil, fmt.Errorf("%w: part %q is %s and cannot be stopped", ErrInvalidTransition, part.ID, part.State)
	}
	reason := strings.TrimSpace(in.Reason)
	if !utf8.ValidString(in.Reason) || strings.ContainsRune(reason, 0) || reason == "" || utf8.RuneCountInString(in.Reason) > maxStopPartReason {
		return s, nil, nil, fmt.Errorf("%w: stopping a part needs a reason of at most %d characters", ErrInvalid, maxStopPartReason)
	}
	if err := s.checkPartNote(in.NoteID); err != nil {
		return s, nil, nil, err
	}
	var replacement Item
	if in.Replacement != nil {
		replacement, err = s.replacementPart(part, *in.Replacement, reason)
		if err != nil {
			return s, nil, nil, err
		}
	}

	next := s.clone()
	var evs []Event
	var outs []Outgoing
	stopped := s.stopCascade(ii, in.Replacement == nil)
	if in.Replacement != nil {
		evs = append(evs, replacePartLinks(&next, part, replacement.ID, in.CommandRef, in.Origin)...)
	}
	for _, i := range stopped {
		item := &next.Items[i]
		if item.State == ItemDone || item.State == ItemStopping || item.State == ItemStopped {
			continue
		}
		if i != ii && item.ParentID == part.ParentID {
			item.FailureReason = cascadeStopReason
		}
		ev, out := stopOne(&next, i, in.CommandRef, in.Origin)
		evs = append(evs, ev)
		if out != nil {
			outs = append(outs, *out)
		}
	}
	evs = append(evs, releaseParents(&next, stopped, in.CommandRef, in.Origin)...)
	text := "Остановлено. " + reason
	if in.Replacement != nil {
		evs = append(evs, postReplacement(&next, replacement, in.CommandRef, in.Origin)...)
		text += " Вместо неё поставлена новая задача."
	}
	evs = append(evs, notePartControl(&next, part.ID, actor, in.NoteID, text, in.CommandRef, in.Origin))
	return next, evs, outs, nil
}

// ReturnPart sends a shown result back for correction using its existing board or review chain.
func (s State) ReturnPart(in ReturnPartInput, coverage AcceptancePageCoverage) (State, []Event, []Outgoing, error) {
	actor, ii, err := s.partControlTarget(in.CommandRef, in.Origin, in.ExecutionRequestID, in.ItemID)
	if err != nil {
		return s, nil, nil, err
	}
	part := s.Items[ii]
	lead := actor == s.Work.RepresentativeID
	if !lead && actor != s.cooperator() {
		return s, nil, nil, coded(ErrForbidden, CodePartNotYours, "only the representative or cooperator returns parts")
	}
	if s.Project.group(part.ID) >= 0 || s.Project.page(part.ID) >= 0 || s.Project.organizer(part.ID) {
		return s, nil, nil, coded(ErrInvalidTransition, CodeReturnProjectBoard, "use replan to change the course of the project")
	}
	reason := strings.TrimSpace(in.Reason)
	if !utf8.ValidString(in.Reason) || strings.ContainsRune(reason, 0) || reason == "" || utf8.RuneCountInString(in.Reason) > maxReturnReason {
		return s, nil, nil, fmt.Errorf("%w: a return needs a reason of 1 to %d characters", ErrInvalid, maxReturnReason)
	}
	ai := s.attemptIndex(in.ExecutionRequestID)
	ri := -1
	returned := PartReturn{By: actor, Reason: reason, Attempt: s.Attempts[ai].ID}
	var ownerAnswered bool
	if lead {
		ri, err = s.leadReturnRoot(ii, ai)
		if err != nil {
			return s, nil, nil, err
		}
		root := s.Items[ri]
		ownerAnswered, err = s.leadReturnBudget(ri)
		if err != nil {
			return s, nil, nil, err
		}
		returned.Criterion, returned.OwnerQuote, err = s.returnGround(root, in)
		if err != nil {
			return s, nil, nil, err
		}
	}
	if err := s.checkReturnResult(ii, ai, lead, coverage); err != nil {
		return s, nil, nil, err
	}

	if result := s.standingResult(ii); result != nil {
		returned.ResultAttempt = result.AttemptID
	}
	next := s.clone()
	evs, err := next.returnResult(ii, returned, ownerAnswered, in)
	if err != nil {
		return s, nil, nil, err
	}
	returned.Seq = evs[0].Seq
	next.Items[ii].Return = &returned
	if lead {
		root := &next.Items[ri]
		if !slices.Contains(root.DependsOn, part.ID) {
			if len(root.DependsOn) >= MaxDependsOn {
				return s, nil, nil, fmt.Errorf("%w: item %q already depends on %d items", ErrInvalid, root.ID, MaxDependsOn)
			}
			if err := appendDependency(root, part); err != nil {
				return s, nil, nil, err
			}
		}
		if root.ID != s.Attempts[ai].ItemID && (root.State != ItemWaiting || root.WaitReason != WaitDependency) {
			evs = append(evs, waitForDelegatedParts(&next, ri, in.CommandRef, in.Origin))
		}
		text := "## Отправлено на доработку\n\n" + reason + "\n\nПосле новой проверки результат придёт сюда."
		evs = append(evs, noteLeadProgress(&next, root.ID, "return:"+part.ID, text, in.CommandRef, in.Origin))
	}
	return next, evs, nil, nil
}

func (s State) checkReturnResult(ii, ai int, lead bool, coverage AcceptancePageCoverage) error {
	part := s.Items[ii]
	actor := s.Attempts[ai].ParticipantID
	if lead && part.State == ItemDone && s.reviewClear(ii) {
		if version := s.leadAcceptedVersion(ii); version != "" && slices.ContainsFunc(s.Signals, func(signal Signal) bool {
			return signal.Kind == signalLeadAccepted && signal.ItemID == part.ID && signal.Detail == version
		}) {
			return nil
		}
		return coded(ErrInvalidTransition, CodeResultNotShown, "only the unchanged result you accepted yourself can be returned")
	}
	if !s.partAwaitsAcceptance(ii, actor) {
		return fmt.Errorf("%w: part %q is not awaiting your acceptance", ErrInvalidTransition, part.ID)
	}
	return s.refuseUnseenResult(ii, ai, coverage)
}

func (s *State) returnResult(ii int, returned PartReturn, ownerAnswered bool, in ReturnPartInput) ([]Event, error) {
	part := s.Items[ii]
	if coop := s.cooperator(); coop != "" && part.AssigneeID == coop {
		if !s.depsDone(part) {
			return nil, fmt.Errorf("%w: the board has unfinished parts", ErrInvalidTransition)
		}
		if flow, ok := s.development(); ok && s.developmentBoard(part) {
			if _, sources := s.developmentReturnSources(part, flow); len(sources) != 2 {
				return nil, coded(ErrInvalidTransition, CodeDevelopmentPacket, "return a board with an accepted plan and independent acceptance")
			}
			if !ownerAnswered && s.developmentReturns(flow, part.ID) >= maxDevelopmentReturns {
				return nil, coded(ErrInvalidTransition, CodeReturnRoundsUsed, "the board used all its correction waves")
			}
		}
		return retryTo(s, ii, part.AssigneeID, part.Role, in.CommandRef, in.Origin), nil
	}
	if in.FixItemID == "" {
		return nil, fmt.Errorf("%w: a return needs a fix item id", ErrInvalid)
	}
	standing := s.Attempts[s.standingAttempt(ii)]
	xi := s.itemIndex(standing.ItemID)
	plan, err := s.planPartFix(xi, returned.By, standing.Result.SubmittedBy, in.FixItemID, ownerAnswered)
	if err != nil {
		return nil, err
	}
	if !plan.available {
		return nil, coded(ErrInvalidTransition, CodeReturnRoundsUsed, "part %q used all its rounds of changes", part.ID)
	}
	request := fixRequest{ref: in.CommandRef, origin: in.Origin, id: in.FixItemID, reason: returned.Reason, author: returned.By}
	return requestFix(s, xi, plan, request), nil
}

func (s State) leadReturnRoot(ii, ai int) (int, error) {
	part := s.Items[ii]
	ri := s.assignmentRoot(ii)
	if answer := s.itemIndex(part.AnswerOf); answer >= 0 {
		ri = answer
	}
	root := s.Items[ri]
	current := s.Attempts[ai].ItemID == root.ID
	if !isHumanRoot(root) || root.AssigneeID != s.Work.RepresentativeID ||
		(!slices.Contains(root.DependsOn, part.ID) && part.ParentID != root.ID && part.AnswerOf != root.ID) ||
		(!current && root.State != ItemReady && (root.State != ItemWaiting || root.WaitReason != WaitDependency)) {
		return -1, fmt.Errorf("%w: the part must belong to an unsubmitted request of the representative", ErrInvalidTransition)
	}
	return ri, nil
}

// leadAcceptedVersion binds the representative's acceptance to the result and the revision it actually closed.
func (s State) leadAcceptedVersion(ii int) string {
	it := s.Items[ii]
	result := s.standingResult(ii)
	if result == nil || result.SubmittedBy == s.Work.RepresentativeID || it.AuthorID != s.Work.RepresentativeID {
		return ""
	}
	accepted := *result
	if len(accepted.Evidence) == 0 {
		accepted.Evidence = nil // The store does not distinguish an empty list from an absent one.
	}
	data, _ := json.Marshal(accepted)
	return fmt.Sprintf("%d:%x", it.Revision, sha256.Sum256(data))
}

func (s State) leadReturnBudget(ri int) (ownerAnswered bool, err error) {
	root := s.Items[ri]
	lastReturn := int64(0)
	for i, part := range s.Items {
		if part.Return != nil && part.Return.By == s.Work.RepresentativeID &&
			(part.AnswerOf == root.ID || s.assignmentRoot(i) == ri) {
			lastReturn = max(lastReturn, part.Return.Seq)
		}
	}
	latestWord, latestAnswer := int64(0), int64(0)
	conditions := make(map[string]bool)
	for _, condition := range s.Conditions {
		if condition.RootItemID == root.ID {
			conditions[condition.MessageID] = true
		}
	}
	for _, message := range s.Messages {
		if message.AuthorID != s.Work.OwnerID || message.NeedsClarification {
			continue
		}
		if message.ID == root.SourceMessageID || message.ItemID == root.ID || conditions[message.ID] {
			latestWord = max(latestWord, message.Seq)
		}
	}
	for _, q := range s.Questions {
		mi := s.messageIndex(q.AnswerMessageID)
		qi := s.itemIndex(q.ItemID)
		if !q.ownerFacing() || mi < 0 || qi < 0 || s.Messages[mi].AuthorID != s.Work.OwnerID ||
			(s.assignmentRoot(qi) != ri && s.Items[qi].ReportOf != root.ID && s.Items[qi].AnswerOf != root.ID) {
			continue
		}
		latestWord = max(latestWord, s.Messages[mi].Seq)
		if q.AskedBy == s.Work.RepresentativeID {
			latestAnswer = max(latestAnswer, s.Messages[mi].Seq)
		}
	}
	if lastReturn > max(latestWord, latestAnswer) {
		return false, coded(ErrInvalidTransition, CodeReturnSpent, "this request already used its return; ask the owner to fix it again, accept as is, or stop")
	}
	return latestAnswer > lastReturn, nil
}

func (s State) returnGround(root Item, in ReturnPartInput) (int, *OwnerQuote, error) {
	criterion := s.returnCriterion(root, in.Criterion)
	if in.Criterion != 0 && criterion == "" {
		return 0, nil, coded(ErrInvalid, CodeReturnWithoutGround, "name an existing Done when condition")
	}
	if quote := in.OwnerQuote; quote != nil {
		i := s.messageIndex(quote.MessageID)
		words := strings.Join(strings.Fields(quote.Text), " ")
		if i >= 0 && s.Messages[i].AuthorID == s.Work.OwnerID && !s.Messages[i].NeedsClarification &&
			words != "" && utf8.ValidString(quote.Text) && len(quote.Text) <= maxOwnerQuoteBytes &&
			!strings.ContainsRune(quote.Text, 0) && strings.Contains(strings.Join(strings.Fields(s.Messages[i].Text), " "), words) {
			return in.Criterion, &OwnerQuote{MessageID: quote.MessageID, Text: words}, nil
		}
		return 0, nil, coded(ErrInvalid, CodeReturnWithoutGround, "quote the owner's actual words and supply their message id")
	}
	if criterion == "" {
		return 0, nil, coded(ErrInvalid, CodeReturnWithoutGround, "name a numbered Done when condition or quote the owner's exact words and message id")
	}
	return in.Criterion, s.criterionOwnerQuote(root, criterion), nil
}

func (s State) returnCriterion(root Item, number int) string {
	i := s.peerIndex(understandingID(root.ID))
	if i < 0 || number < 1 || number > maxPublishedUnderstandingConditions {
		return ""
	}
	note := s.PeerMessages[i]
	if note.From != s.Work.RepresentativeID || note.To != s.Work.OwnerID || note.ItemID != root.ID {
		return ""
	}
	_, list, ok := strings.Cut(note.Text, "\n\n## Готово, когда\n")
	if !ok {
		return ""
	}
	list, _, _ = strings.Cut(list, "\n\n## ")
	for line := range strings.SplitSeq(list, "\n") {
		if words, ok := strings.CutPrefix(line, fmt.Sprintf("%d. ", number)); ok {
			return words
		}
	}
	return ""
}

func (s State) criterionOwnerQuote(root Item, criterion string) *OwnerQuote {
	words := strings.Join(strings.Fields(criterion), " ")
	for _, message := range s.Messages {
		if message.AuthorID != s.Work.OwnerID || message.NeedsClarification {
			continue
		}
		text := strings.Join(strings.Fields(message.Text), " ")
		if (message.ID == root.SourceMessageID || message.ItemID == root.ID) && strings.Contains(text, words) {
			return &OwnerQuote{MessageID: message.ID, Text: words}
		}
		for _, condition := range s.Conditions {
			if condition.RootItemID == root.ID && condition.MessageID == message.ID &&
				strings.Join(strings.Fields(condition.Interpretation), " ") == words && len(text) <= maxOwnerQuoteBytes {
				return &OwnerQuote{MessageID: message.ID, Text: text}
			}
		}
	}
	return nil
}

// noteLeadProgress publishes a deterministic progress message in the same transition as the decision.
func noteLeadProgress(next *State, itemID, basis, text, ref string, origin threadcore.Origin) Event {
	sum := sha256.Sum256(fmt.Appendf(nil, "%s:%d", basis, next.NextSeq))
	return notePartControl(next, itemID, next.Work.RepresentativeID, fmt.Sprintf("%s%x", OwnerDecisionProgressIDPrefix, sum[:16]), text, ref, origin)
}

// FinishPartAction ends a part-control turn on the actor's task without submitting the task's own result.
func (s State) FinishPartAction(in ContinueInput) (State, []Event, []Outgoing, error) {
	if err := s.begin(in.CommandRef, in.Origin); err != nil {
		return s, nil, nil, err
	}
	_, itemID, err := s.attemptActor(in.ExecutionRequestID, "")
	if err != nil {
		return s, nil, nil, err
	}
	ii := s.itemIndex(itemID)
	if s.Items[ii].kind() != ItemKindTask || s.Items[ii].ReviewOf != "" || s.Items[ii].ReportOf != "" {
		return s, nil, nil, fmt.Errorf("%w: this turn must finish through its own action", ErrInvalidTransition)
	}
	if s.depsDone(s.Items[ii]) {
		return s.Continue(in)
	}
	next := s.clone()
	ai := next.attemptIndex(in.ExecutionRequestID)
	next.Attempts[ai].Outcome = OutcomeSuspended
	advanceCursor(&next, ai)
	ev := waitForDelegatedParts(&next, ii, in.CommandRef, in.Origin)
	ev.Kind = EventItemWaiting
	evs := []Event{ev}
	evs = append(evs, takeLeftFollowups(&next, ai, in.CommandRef, in.Origin)...)
	evs = append(evs, openForOwner(&next, in.CommandRef, in.Origin)...)
	return next, evs, nil, nil
}

func (s State) partControlTarget(ref string, origin threadcore.Origin, executionID, itemID string) (actor string, ii int, err error) {
	if err := s.begin(ref, origin); err != nil {
		return "", -1, err
	}
	if err := s.refuseStopped("control a part"); err != nil {
		return "", -1, err
	}
	actor, _, err = s.attemptActor(executionID, "")
	if err != nil {
		return "", -1, err
	}
	ii = s.itemIndex(itemID)
	if ii < 0 {
		return "", -1, fmt.Errorf("%w: item %q", ErrNotFound, itemID)
	}
	if it := s.Items[ii]; !it.internalPart() || it.AuthorID != actor {
		return "", -1, coded(ErrForbidden, CodePartNotYours, "you can stop or return only a part you posted yourself")
	}
	return actor, ii, nil
}

func (s State) checkPartNote(id string) error {
	if id == "" || strings.HasPrefix(id, UnderstandingIDPrefix) || strings.HasPrefix(id, OwnerProgressIDPrefix) {
		return fmt.Errorf("%w: controlling a part needs an internal note id", ErrInvalid)
	}
	if s.peerIndex(id) >= 0 || s.humanMessageUsed(id) {
		return fmt.Errorf("%w: note id %q is already used", ErrConflict, id)
	}
	return nil
}

func notePartControl(next *State, itemID, actor, noteID, text, ref string, origin threadcore.Origin) Event {
	ev := newEvent(next, EventPeerMessageSent, itemID, ref, origin)
	next.PeerMessages = append(next.PeerMessages, PeerMessage{
		ID: noteID, From: actor, To: next.Work.OwnerID, Kind: PeerNote, ItemID: itemID, Text: text, Seq: ev.Seq,
	})
	return ev
}

func (s State) replacementPart(old Item, in DelegatePart, reason string) (Item, error) {
	if in.ChildItemID == "" || strings.TrimSpace(in.Goal) == "" || (in.Role != "" && in.Role != old.Role) ||
		(len(in.After) > 0 && !slices.Equal(in.After, old.After)) {
		return Item{}, fmt.Errorf("%w: a replacement needs a new id and goal and keeps the original role and prerequisites", ErrInvalid)
	}
	goal := "Вместо остановленной части. Причина: " + reason +
		" Сделанное ею осталось в копии: сначала посмотрите git status и git diff.\n\n" + in.Goal
	if len(goal) > MaxTextBytes {
		return Item{}, fmt.Errorf("%w: replacement goal is longer than %d bytes", ErrInvalid, MaxTextBytes)
	}
	if s.itemIndex(in.ChildItemID) >= 0 {
		return Item{}, fmt.Errorf("%w: item %q exists", ErrConflict, in.ChildItemID)
	}
	parent, ok := s.Item(old.ParentID)
	if !ok || !openItem(parent) || !slices.Contains(parent.DependsOn, old.ID) {
		return Item{}, fmt.Errorf("%w: the board no longer waits for part %q", ErrInvalidTransition, old.ID)
	}
	target := in.TargetID
	if target == "" && old.Role == "" {
		target = old.AssigneeID
	}
	if target == "" {
		if err := s.checkPost(old.AuthorID, DelegatePart{Role: old.Role}); err != nil {
			return Item{}, err
		}
	} else {
		p, ok := s.participant(target)
		if !ok || p.kind() != ParticipantMember || p.ID == old.AuthorID ||
			(old.Role != "" && !slices.Contains(p.Roles, old.Role)) || len(old.After) > 0 {
			return Item{}, fmt.Errorf("%w: a named replacement must be an eligible team member and cannot bypass prerequisites", ErrForbidden)
		}
	}
	return Item{
		ID: in.ChildItemID, WorkID: s.Work.ID, AuthorID: old.AuthorID, LeadID: parent.LeadID,
		AddressedTo: target, ParentID: parent.ID, Goal: goal, SourceMessageID: old.SourceMessageID,
		State: ItemAccepted, Revision: 1, AnswerOf: old.AnswerOf, Role: old.Role,
		After: slices.Clone(old.After), Replaces: old.ID,
	}, nil
}

func replacePartLinks(next *State, old Item, replacementID, ref string, origin threadcore.Origin) []Event {
	var evs []Event
	for i := range next.Items {
		it := &next.Items[i]
		var links []string
		switch {
		case it.ID == old.ParentID:
			links = it.DependsOn
		case it.ParentID == old.ParentID:
			links = it.After
		}
		if at := slices.Index(links, old.ID); at >= 0 {
			links[at] = replacementID
			it.Revision++
			evs = append(evs, newEvent(next, EventItemDelegated, it.ID, ref, origin))
		}
	}
	return evs
}

func postReplacement(next *State, replacement Item, ref string, origin threadcore.Origin) []Event {
	accepted := newEvent(next, EventItemAccepted, replacement.ID, ref, origin)
	replacement.AcceptedSeq = accepted.Seq
	if replacement.AddressedTo == "" {
		replacement.QueueRole = replacement.Role
		next.Items = append(next.Items, replacement)
		return []Event{accepted, newEvent(next, EventItemQueued, replacement.ID, ref, origin)}
	}
	next.Items = append(next.Items, replacement)
	return []Event{accepted, assignTo(next, len(next.Items)-1, replacement.AddressedTo, replacement.Role, ref, origin)}
}
