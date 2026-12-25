package workapi

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// boundElsewhereHint is the owner's next step shown for a work that Core holds bound to another computer.
const boundElsewhereHint = "the work is bound to another computer; run `workcore rebind`"

// lastN returns the last n entries of s, or all of s when it holds fewer. It keeps the store order.
func lastN[T any](s []T, n int) []T {
	if len(s) > n {
		return s[len(s)-n:]
	}
	return s
}

// itemView converts an item of package work to its protocol view without its goal text. The view lists the
// newest workv1.MaxListedPerItem dependency ids, and attemptsTotal and questionsTotal are the full counts of
// the item, which the caller takes from the state.
func itemView(it work.Item, attemptsTotal, questionsTotal int) workv1.Item {
	return workv1.Item{
		ID:              it.ID,
		AuthorID:        it.AuthorID,
		LeadID:          it.LeadID,
		AssigneeID:      it.AssigneeID,
		AddressedTo:     it.AddressedTo,
		ParentID:        it.ParentID,
		DependsOn:       lastN(it.DependsOn, workv1.MaxListedPerItem),
		DependsOnTotal:  len(it.DependsOn),
		GoalBytes:       len(it.Goal),
		SourceMessageID: it.SourceMessageID,
		HandoverTo:      it.HandoverTo,
		State:           string(it.State),
		WaitReason:      string(it.WaitReason),
		FailureReason:   it.FailureReason,
		Revision:        it.Revision,
		AcceptedSeq:     it.AcceptedSeq,
		Generation:      it.Generation,
		Attempts:        it.Attempts,
		AttemptsTotal:   attemptsTotal,
		QuestionsTotal:  questionsTotal,
		Role:            it.Role,
		ReviewOf:        it.ReviewOf,
		FixOf:           it.FixOf,
		WaitDetail:      it.WaitDetail,
	}
}

// withExecutorNotes sets the wait detail of a running item whose current attempt the executor holds because the computer
// lacks a capability (B4 item 14). The item itself is running in the domain, so the detail is the reason the executor
// gave; it never replaces a detail of the domain.
func withExecutorNotes(view []workv1.Item, st work.State, notes *workruntime.Notes) {
	if notes == nil {
		return
	}
	for i := range view {
		v := &view[i]
		if v.State != string(work.ItemRunning) || v.WaitDetail != "" {
			continue
		}
		for _, at := range st.Attempts {
			if at.ItemID == v.ID && at.Generation == v.Generation {
				v.WaitDetail = notes.Reason(at.ExecutionRequestID)
			}
		}
	}
}

// standingResult returns the result that stands for the attempt at: its own result, except for the newest result of an
// item whose fix the review approved. The approved result of that fix stands for the result of the original item
// (work.State.AcceptResult closes the original with it), so the owner who reads the original sees what the review
// approved and not the rejected first draft. It returns nil for an attempt without a result.
func standingResult(st work.State, at work.Attempt) *work.Result {
	if at.Result == nil {
		return nil
	}
	if lastResultOf(st, at.ItemID) != at.Result {
		return at.Result
	}
	holder := ""
	for _, it := range st.Items {
		if it.ParentID == at.ItemID && it.FixOf != "" && it.State == work.ItemDone {
			holder = it.ID
		}
	}
	if holder == "" {
		return at.Result
	}
	if r := lastResultOf(st, holder); r != nil {
		return r
	}
	return at.Result
}

// lastResultOf returns the result of the newest attempt of the item that has one, or nil.
func lastResultOf(st work.State, itemID string) *work.Result {
	for _, a := range slices.Backward(st.Attempts) {
		if a.ItemID == itemID && a.Result != nil {
			return a.Result
		}
	}
	return nil
}

// attemptView converts an attempt of package work to its protocol view without its result text. The sizes of the result
// are those of the standing result (see standingResult).
func attemptView(st work.State, at work.Attempt) workv1.Attempt {
	view := workv1.Attempt{
		ID:                 at.ID,
		ItemID:             at.ItemID,
		Generation:         at.Generation,
		ExecutionRequestID: at.ExecutionRequestID,
		ParticipantID:      at.ParticipantID,
		Outcome:            string(at.Outcome),
		StartedAtMs:        at.StartedAtMs,
		ContextTokens:      at.ContextTokens,
		OutputTokens:       at.OutputTokens,
	}
	if work.ValidContinuation(at.Continuation) {
		view.Continuation = at.Continuation
	}
	if at.Snapshot.SessionKey != "" {
		digest := sha256.Sum256([]byte(st.Work.ID + "\x00" + at.Snapshot.SessionKey))
		view.TaskSession = hex.EncodeToString(digest[:])
	}
	if res := standingResult(st, at); res != nil {
		view.Result = &workv1.Result{
			SubmittedBy:   res.SubmittedBy,
			TextBytes:     len(res.Text),
			EvidenceBytes: evidenceBytes(res.Evidence),
		}
	}
	return view
}

// questionView converts a question of package work to its protocol view without its text.
func questionView(q work.Question) workv1.Question {
	return workv1.Question{
		ID:              q.ID,
		ItemID:          q.ItemID,
		AskedBy:         q.AskedBy,
		TextBytes:       len(q.Text),
		AnswerMessageID: q.AnswerMessageID,
	}
}

// messageView converts a kept message of package work to its protocol view without its text.
func messageView(m work.Message) workv1.Message {
	return workv1.Message{
		ID:                 m.ID,
		AuthorID:           m.AuthorID,
		AddressedTo:        m.AddressedTo,
		ReplyToQuestionID:  m.ReplyToQuestionID,
		ItemID:             m.ItemID,
		Seq:                m.Seq,
		NeedsClarification: m.NeedsClarification,
		TextBytes:          len(m.Text),
	}
}

// projectionView converts the push position and the projection state of a work to its protocol view. A stored empty
// state is the active one; a stored state this version does not name is shown as unknown, and a work bound to another
// computer carries the hint that names the rebind.
func projectionView(st workstate.ProjectionStatus) workv1.Projection {
	view := workv1.Projection{PushedSeq: st.PushedSeq}
	switch st.State {
	case workstate.ProjectionNone:
		view.State = workv1.ProjectionActive
	case workstate.ProjectionBaseline:
		view.State = workv1.ProjectionBaseline
	case workstate.ProjectionBoundElsewhere:
		view.State = workv1.ProjectionBoundElsewhere
		view.Hint = boundElsewhereHint
	default:
		view.State = workv1.ProjectionUnknown
	}
	return view
}

// countsOf returns the number of items, attempts, questions and kept messages of a state.
func countsOf(s work.State) workv1.Counts {
	return workv1.Counts{Items: len(s.Items), Attempts: len(s.Attempts), Questions: len(s.Questions), Messages: len(s.Messages)}
}

// touchedItems returns the views of the items that a command named, in the order of the state. The items are
// the ones the payload names directly (item_id and child_item_id), and the items that the message, question,
// answer message and execution request of the payload belong to. The state is the one after the command, so a
// new item of an accepted message is found too. A command names at most seven items, so the answer stays small.
// Items that the same command makes ready through their dependencies are not listed: the state pages show them.
func touchedItems(st work.State, p commandPayload) []workv1.Item {
	named := map[string]bool{}
	name := func(id string) {
		if id != "" {
			named[id] = true
		}
	}
	same := func(a, b string) bool { return a != "" && a == b }
	name(p.ItemID)
	name(p.ChildItemID)
	for _, m := range st.Messages {
		if same(m.ID, p.MessageID) || same(m.ID, p.AnswerMessageID) {
			name(m.ItemID)
		}
	}
	for _, q := range st.Questions {
		if same(q.ID, p.QuestionID) || same(q.ID, p.ReplyToQuestionID) {
			name(q.ItemID)
		}
	}
	for _, at := range st.Attempts {
		if same(at.ExecutionRequestID, p.ExecutionRequestID) {
			name(at.ItemID)
		}
	}
	attempts := map[string]int{}
	for _, at := range st.Attempts {
		attempts[at.ItemID]++
	}
	questions := map[string]int{}
	for _, q := range st.Questions {
		questions[q.ItemID]++
	}
	var out []workv1.Item
	for _, it := range st.Items {
		if named[it.ID] {
			out = append(out, itemView(it, attempts[it.ID], questions[it.ID]))
		}
	}
	return out
}

// evidenceBytes returns the total length in bytes of the evidence strings of a result.
func evidenceBytes(evidence []string) int {
	n := 0
	for _, e := range evidence {
		n += len(e)
	}
	return n
}
