package worksqlite

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// kindBaselineSnapshot is the kind of the snapshot events between baseline_start and baseline_end. The journal kinds
// of transitions are the kinds of package work, and the two framing kinds come from workbridgev1.
const kindBaselineSnapshot = "baseline_snapshot"

// snapshotBudget bounds the encoded payload of one snapshot event. It leaves room below workbridgev1.MaxEventPayloadBytes
// for the keys of the chunk object, so a chunk whose entities fit the budget always fits the bound.
const snapshotBudget = workbridgev1.MaxEventPayloadBytes - 4<<10

// textPayload is one text of a payload: its prefix of at most workbridgev1.MaxTextBytes bytes, the full size in bytes
// and the sha256 of the full text. The prefix is the only part of a long text that the journal keeps.
type textPayload = workbridgev1.PayloadText

// cutText returns the payload form of s. A text longer than workbridgev1.MaxTextBytes keeps the longest prefix of that
// size which ends at a UTF-8 boundary, and is marked truncated; its size and digest always describe the full text.
func cutText(s string) textPayload {
	sum := sha256.Sum256([]byte(s))
	out := textPayload{Text: s, Size: len(s), SHA256: hex.EncodeToString(sum[:])}
	if len(s) > workbridgev1.MaxTextBytes {
		cut := workbridgev1.MaxTextBytes
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		out.Text, out.Truncated = s[:cut], true
	}
	return out
}

// participantPayload is one participant of a registered work.
type participantPayload = workbridgev1.PayloadParticipant

// workPayload is the configuration of a work as an event carries it.
type workPayload = workbridgev1.PayloadWork

// itemPayload is an item with its mutable columns. Goal is set only for an item the event creates and for one whose goal the
// event rewrites (item_retasked, IMPL-070, D-126), because the goal is written once.
type itemPayload = workbridgev1.PayloadItem

// resultPayload is the result of an attempt, written once with the attempt.
type resultPayload = workbridgev1.PayloadResult

// attemptPayload is an attempt with its outcome. Result is set when the event delivers the result.
type attemptPayload = workbridgev1.PayloadAttempt

// messagePayload is a message. Text is set only for a message the event accepts, because a message text is written once.
type messagePayload = workbridgev1.PayloadMessage

// questionPayload is a question. Text is set only for a question the event asks.
type questionPayload = workbridgev1.PayloadQuestion

// peerMessagePayload is a message between participants. Text is set only for a message the event sends.
type peerMessagePayload = workbridgev1.PayloadPeerMessage

// conditionPayload is a standing condition. Text, the interpretation, is set only for a condition the event records.
type conditionPayload = workbridgev1.PayloadCondition

// signalPayload is a signal of the work, written once.
type signalPayload = workbridgev1.PayloadSignal

// holdPayload is the hold of the whole work.
type holdPayload = workbridgev1.PayloadHold

// progressPayload is the progress of the cooperator.
type progressPayload = workbridgev1.PayloadProgress

// statusPayload is the last status of the work the cooperator published.
type statusPayload = workbridgev1.PayloadStatus

// statePayload is the payload of a transition event: every entity the transition changed, and the work when its
// configuration was registered or changed. Every list is present, so the encoding is the same for the same change.
type statePayload = workbridgev1.Payload

// baselineStart is the payload of the baseline_start event: the configuration of the work and the journal position
// the snapshot reflects.
type baselineStart = workbridgev1.BaselineStartPayload

// baselineEnd is the payload of the baseline_end event: how many snapshot events the baseline holds.
type baselineEnd = workbridgev1.BaselineEndPayload

// snapshotChunk holds the snapshot entities of one snapshot event. Each entity is already encoded, so a chunk is
// sized before it is encoded as a whole.
type snapshotChunk struct {
	ProjectPortfolio json.RawMessage   `json:"projectPortfolio,omitempty"`
	Items            []json.RawMessage `json:"items"`
	Attempts         []json.RawMessage `json:"attempts"`
	Messages         []json.RawMessage `json:"messages"`
	Questions        []json.RawMessage `json:"questions"`
	// PeerMessages is omitted when empty, so the chunk of a work without cooperation encodes as it did.
	PeerMessages []json.RawMessage `json:"peerMessages,omitempty"`
	// Conditions is omitted when empty for the same reason.
	Conditions []json.RawMessage `json:"conditions,omitempty"`
	// Signals, Hold and Progress are omitted when the work has none, so the chunk of a work without cooperation encodes as it did.
	Signals  []json.RawMessage `json:"signals,omitempty"`
	Hold     json.RawMessage   `json:"hold,omitempty"`
	Progress json.RawMessage   `json:"progress,omitempty"`
	// Status is the last status of the work, omitted when it has none (IMPL-067 10F).
	Status json.RawMessage `json:"status,omitempty"`
	// Resource is the copy of the work, omitted when it has none (IMPL-071, D-143).
	Resource json.RawMessage `json:"resource,omitempty"`
	// Decisions is the active journal of the work, omitted when it has no entry (IMPL-071, D-147).
	Decisions json.RawMessage `json:"decisions,omitempty"`
	// Exchanges are the exchanges with other works, omitted when the work has none (IMPL-072 A8).
	Exchanges []json.RawMessage `json:"exchanges,omitempty"`
}

// exchangeOf returns the payload form of x (IMPL-072 A8, D-148 item 9). Its state always travels, so the owner sees how far it went (a refusal that
// turned the exchange of the work off included). Its words — with text, the text it carries, cut as every text of a payload; the title of its
// source task; a reason that is no code of the delivery — travel only while words is true: Core allowed the exchange of the work in its latest
// answer (Work.Exchange). Core checks the conversation of the work again when it takes the batch, and drops the words of a work that is no more
// personal, so an event recorded while the work was allowed carries nothing past a later change.
func exchangeOf(x work.Exchange, text, words bool) workbridgev1.PayloadExchange {
	p := workbridgev1.PayloadExchange{
		ID: x.ID, Out: x.Out, PeerWorkID: x.PeerWorkID, Kind: x.Kind, SourceItemID: x.SourceItemID, AuthorID: x.AuthorID, ReplyTo: x.ReplyTo,
		ItemID: x.ItemID, State: x.State, Seq: x.Seq,
	}
	if words || workbridgev1.ExchangeReasonCode(x.Reason) {
		p.Reason = x.Reason
	}
	if words {
		p.SourceTitle = x.SourceTitle
	}
	if text && words && x.Text != "" {
		t := cutText(x.Text)
		p.Text = &t
	}
	return p
}

// withholdExchangeWords returns the stored payload of an event without the words of its exchanges — their texts, the titles of their source tasks
// and the reasons that are no code of the delivery — for an export while Core does not allow the exchange of the work (IMPL-072 A8, D-148 item
// 9). A payload with no exchange, or none with words, is returned as it is; the rest of the payload keeps its fields.
func withholdExchangeWords(payload []byte) ([]byte, error) {
	if len(payload) == 0 {
		return payload, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(payload, &obj); err != nil {
		return nil, fmt.Errorf("read the payload: %w", err)
	}
	itemsChanged, err := withholdGoalsFromExchanges(obj)
	if err != nil {
		return nil, err
	}
	raw, ok := obj["exchanges"]
	if !ok {
		if !itemsChanged {
			return payload, nil
		}
		return json.Marshal(obj)
	}
	var list []workbridgev1.PayloadExchange
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("read the exchanges of the payload: %w", err)
	}
	changed := false
	for i := range list {
		x := &list[i]
		if x.Text == nil && x.SourceTitle == "" && workbridgev1.ExchangeReasonCode(x.Reason) {
			continue
		}
		changed = true
		x.Text, x.SourceTitle = nil, ""
		if !workbridgev1.ExchangeReasonCode(x.Reason) {
			x.Reason = ""
		}
	}
	if !changed && !itemsChanged {
		return payload, nil
	}
	if obj["exchanges"], err = json.Marshal(list); err != nil {
		return nil, fmt.Errorf("write the exchanges of the payload: %w", err)
	}
	return json.Marshal(obj)
}

// decisionsOf returns the payload form of the active entries of the journal; the list is never nil, so an emptied journal still replaces the rows of Core.
func decisionsOf(list []work.Decision) workbridgev1.PayloadDecisions {
	out := workbridgev1.PayloadDecisions{Entries: []workbridgev1.PayloadDecision{}}
	var active, removed []workbridgev1.PayloadDecision
	for _, d := range list {
		entry := workbridgev1.PayloadDecision{ID: d.ID, Text: d.Text, AtMs: d.AtMs, Inherited: d.Inherited}
		if d.Kind == "" {
			if !d.Removed {
				out.Entries = append(out.Entries, entry)
			}
			continue
		}
		if d.Kind != work.KindDoneWhen || d.Removed && d.RemovedBy != work.RemovedByOwner {
			continue
		}
		entry.Kind, entry.Key, entry.Basis, entry.Quote, entry.SourceTitle, entry.Removed = d.Kind, d.Key, d.Basis, d.Quote, d.SourceTitle, d.Removed
		if d.Removed {
			entry.AtMs = max(d.AtMs, d.RemovedAtMs)
			removed = append(removed, entry)
		} else {
			active = append(active, entry)
		}
	}
	for _, group := range [][]workbridgev1.PayloadDecision{active, removed} {
		slices.SortStableFunc(group, func(a, b workbridgev1.PayloadDecision) int { return cmp.Compare(b.AtMs, a.AtMs) })
	}
	conditions := slices.Concat(active, removed)
	out.Entries = append(out.Entries, conditions[:min(len(conditions), work.MaxProjectConditions)]...)
	return out
}

// resourcePayload is the copy of the work without its paths.
type resourcePayload = workbridgev1.PayloadResource

// resourceOf returns the payload form of the resource r.
func resourceOf(r work.Resource) resourcePayload {
	out := resourcePayload{
		Kind: r.Kind, Generation: r.Generation, State: string(r.State), Branch: r.Facts.Branch, BaseCommit: r.Facts.BaseCommit,
		Blocked: r.Blocked, OpID: r.Last.ID, OpKind: r.Last.Kind, OpOutcome: r.Last.Outcome, OpReason: r.Last.Reason, AutoRelease: r.AutoRelease,
	}
	if res := r.Result; res.State != work.ResultNone {
		out.Result = &workbridgev1.PayloadWorkResult{
			State: res.State, Reason: res.Reason, Version: res.Version, Folder: res.Folder, Files: res.Files, Added: res.Added, Removed: res.Removed,
			CanApply: res.CanApply, CanReturn: res.CanReturn, Page: res.Page, Shot: res.Shot,
		}
		if res.Paths != "" {
			out.Result.Paths = strings.Split(res.Paths, "\n")
		}
	}
	return out
}

// workOf returns the payload form of the configuration of w.
func workOf(w work.Work) workPayload {
	ps := make([]participantPayload, 0, len(w.Participants))
	for _, p := range w.Participants {
		ps = append(ps, participantPayload{ID: p.ID, AgentID: p.AgentID, Kind: string(p.Kind)})
	}
	return workPayload{
		ID: w.ID, OwnerID: w.OwnerID, RepresentativeID: w.RepresentativeID, ConfigRevision: w.ConfigRevision,
		MaxParallelPerParticipant: w.Limits.MaxParallelPerParticipant, MaxAttempts: w.Limits.MaxAttempts,
		Participants: ps,
	}
}

// itemOf returns the payload form of the item at position pos. The goal is included when withGoal is true.
func itemOf(pos int, it work.Item, withGoal bool) itemPayload {
	deps := slices.Clone(it.DependsOn)
	if deps == nil {
		deps = []string{}
	}
	p := itemPayload{
		ID: it.ID, Position: pos, AuthorID: it.AuthorID, LeadID: it.LeadID, AssigneeID: it.AssigneeID,
		AddressedTo: it.AddressedTo, ParentID: it.ParentID, DependsOn: deps, SourceMessageID: it.SourceMessageID,
		HandoverTo: it.HandoverTo, State: string(it.State), WaitReason: string(it.WaitReason),
		FailureReason: it.FailureReason, Revision: it.Revision, AcceptedSeq: it.AcceptedSeq,
		Generation: it.Generation, Attempts: it.Attempts,
		// Both are omitted when empty, so an item without a role encodes as it did before roles existed.
		Role: it.Role, WaitDetail: it.WaitDetail,
		// The cooperation fields are omitted when empty as well, so an item of a work without cooperation encodes as before.
		Kind: string(it.Kind), RequestMessageID: it.RequestMessageID, Continues: it.Continues,
		Condition: it.Condition, ReconsiderAtMs: it.ReconsiderAtMs,
		// The review loop of the item is omitted when empty as well (IMPL-069 item 5); the round and the limit need the state
		// of the work, so itemIn sets them.
		ReviewOf: it.ReviewOf, FixOf: it.FixOf,
		// The queue mark of a task posted to a role is omitted when empty (IMPL-070): an item outside a queue encodes as before.
		QueueRole: it.QueueRole, QueuedAtMs: it.QueuedAtMs,
	}
	if withGoal {
		g := cutText(it.Goal)
		p.Goal = &g
	}
	return p
}

// withholdGoalsFromExchanges removes from the items of a decoded payload the goals of the tasks made of a request of another work (an item
// with fromWorkId), for an export while Core does not allow the exchange of the work (IMPL-072 A8, D-148 item 9). Every other field of an item
// keeps its stored bytes. It reports whether it changed the payload.
func withholdGoalsFromExchanges(obj map[string]json.RawMessage) (bool, error) {
	raw, ok := obj["items"]
	if !ok {
		return false, nil
	}
	var items []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return false, fmt.Errorf("read the items of the payload: %w", err)
	}
	changed := false
	for _, it := range items {
		var from string
		if f, ok := it["fromWorkId"]; ok {
			if err := json.Unmarshal(f, &from); err != nil {
				return false, fmt.Errorf("read the origin of an item of the payload: %w", err)
			}
		}
		if _, ok := it["goal"]; ok && from != "" {
			delete(it, "goal")
			changed = true
		}
	}
	if !changed {
		return false, nil
	}
	var err error
	if obj["items"], err = json.Marshal(items); err != nil {
		return false, fmt.Errorf("write the items of the payload: %w", err)
	}
	return true, nil
}

// itemIn returns the payload form of the item at position pos of the state s: itemOf with the round of its review loop and the
// limit of the rounds the work allows. Both are set only on an item that is part of a loop, so every other item encodes as it did.
// A task made of a request of another work carries that exchange and that work (IMPL-072 A8, D-148 item 9), so Core knows the origin
// of its goal from the item itself; its goal holds the words of the other work and travels only while Core allows the exchange of the work.
func itemIn(s work.State, pos int, withGoal bool) itemPayload {
	it := s.Items[pos]
	p := itemOf(pos, it, withGoal)
	if i := slices.IndexFunc(s.Exchanges, func(x work.Exchange) bool { return !x.Out && x.ItemID != "" && x.ItemID == it.ID }); i >= 0 {
		p.FromExchange, p.FromWorkID = s.Exchanges[i].ID, s.Exchanges[i].PeerWorkID
		if !s.Work.Exchange {
			p.Goal = nil
		}
	}
	if round := s.ReviewRound(it.ID); round > 0 {
		limit := s.Work.Limits.MaxReviewRounds
		p.ReviewRound, p.MaxReviewRounds = round, &limit
	}
	if retryable, failed := s.Retryable(it.ID); failed {
		p.Retryable = &retryable
	}
	return p
}

// retryAnswerChanged reports whether the transition changed only what the owner may do with the failed task: it may start again no more, or may
// again, because something else of the work changed (work.State.Retryable). The stop of the whole work is an event of its own that says it for
// every task, so a stopped work does not repeat it task by task.
func retryAnswerChanged(prev, next work.State, it work.Item) bool {
	if it.State != work.ItemFailed || next.Stopped() {
		return false
	}
	before, _ := prev.Retryable(it.ID)
	after, _ := next.Retryable(it.ID)
	return before != after
}

// resultOf returns the payload form of r with its texts cut.
func resultOf(r work.Result, files []work.OutFile) resultPayload {
	ev := make([]textPayload, 0, len(r.Evidence))
	for _, v := range r.Evidence {
		ev = append(ev, cutText(v))
	}
	return resultPayload{
		ItemID: r.ItemID, AttemptID: r.AttemptID, SubmittedBy: r.SubmittedBy, Text: cutText(r.Text),
		Evidence: ev, ServiceAction: r.ServiceAction, ToPerson: r.ToPerson, Files: filesOf(files),
	}
}

// journalResult keeps the classification of an accepted strategy turn during
// replay and baseline capture, even if the current project settings changed.
func journalResult(s work.State, attempt work.Attempt) resultPayload {
	r := resultOf(*attempt.Result, s.OutFilesOf(work.OutTextResult, attempt.ID))
	if s.Project == nil || r.SubmittedBy != s.Work.RepresentativeID || r.ServiceAction != "" || len(r.Files) != 0 ||
		!slices.Equal(attempt.Result.Evidence, []string{"routine"}) {
		return r
	}
	r.RoutineProjectUpdate = slices.ContainsFunc(s.Project.Reviews, func(review work.ProjectReview) bool {
		return review.ItemID == r.ItemID && (review.Cause == "progress" || review.Cause == "periodic")
	})
	return r
}

// filesOf returns the payload form of the files a text attaches: their facts only, which are written once with the text. The state of
// a transfer is the computer's own and never travels.
func filesOf(files []work.OutFile) []workbridgev1.PayloadFile {
	var out []workbridgev1.PayloadFile
	for _, f := range files {
		out = append(out, workbridgev1.PayloadFile{ID: f.ID, Ordinal: f.Ordinal, Name: f.Name, ContentType: f.ContentType, Bytes: f.Bytes, SHA256: f.SHA256, SourceID: f.SourceID})
	}
	return out
}

// attemptOf returns the payload form of a without its result.
func attemptOf(a work.Attempt) attemptPayload {
	return attemptPayload{
		ID: a.ID, ItemID: a.ItemID, Generation: a.Generation, ExecutionRequestID: a.ExecutionRequestID,
		ParticipantID: a.ParticipantID, Outcome: string(a.Outcome), StartedAtMs: a.StartedAtMs, StaleConditions: a.StaleConditions,
		FailureReason: a.FailureReason, RefusalCode: a.RefusalCode, Handoff: handoffOf(a.Handoff), Continuation: a.Continuation,
	}
}

// handoffOf returns the payload form of the handoff of an attempt, nil when it left none.
func handoffOf(h *work.Handoff) *workbridgev1.PayloadHandoff {
	if h == nil {
		return nil
	}
	return &workbridgev1.PayloadHandoff{
		Done: h.Done, Remaining: h.Remaining, Next: h.Next, Rejected: h.Rejected, Effects: h.Effects,
		Sources: append([]string(nil), h.Sources...), AtMs: h.AtMs,
	}
}

// messageOf returns the payload form of m without its text.
func messageOf(m work.Message) messagePayload {
	return messagePayload{
		ID: m.ID, AuthorID: m.AuthorID, AddressedTo: m.AddressedTo, ReplyToQuestionID: m.ReplyToQuestionID,
		ItemID: m.ItemID, Seq: m.Seq, NeedsClarification: m.NeedsClarification,
	}
}

// questionOf returns the payload form of q without its text, with the answers it offers: they travel with the text, once (a
// question that is only answered again is sent without them, as without its text).
func questionOf(q work.Question) questionPayload {
	p := questionPayload{ID: q.ID, ItemID: q.ItemID, AskedBy: q.AskedBy, AnswerMessageID: q.AnswerMessageID, AddressedTo: q.AddressedTo, ToPerson: q.ToPerson, Seq: q.Seq, AskedAtMs: q.AskedAtMs}
	if q.AddressedTo != "" && !q.ToPerson {
		return p
	}
	for _, o := range q.Options {
		p.Options = append(p.Options, workbridgev1.PayloadOption{Label: o.Label, Value: o.Value})
	}
	if q.Sheet != "" {
		p.Sheet = json.RawMessage(q.Sheet)
	}
	p.ServiceAction, p.ServiceParams = q.ServiceAction, serviceParamsOf(q.ServiceParams)
	return p
}

// signalOf returns the payload form of g.
func signalOf(g work.Signal) signalPayload {
	return signalPayload{ID: g.ID, Kind: string(g.Kind), ItemID: g.ItemID, BasisSeq: g.BasisSeq, To: g.To, Detail: g.Detail, Seq: g.Seq}
}

// holdOf returns the payload form of the hold h.
func holdOf(h work.WorkHold) holdPayload {
	return holdPayload{Reason: h.Reason, UntilMs: h.UntilMs, Seq: h.Seq}
}

// statusOf returns the payload form of the status st.
func statusOf(st work.WorkStatus) statusPayload {
	return statusPayload{Text: st.Text, BasisSeq: st.BasisSeq, AuthorID: st.AuthorID, AtMs: st.AtMs, Version: st.Version}
}

// progressOf returns the payload form of the progress p.
func progressOf(p work.CoopProgress) progressPayload {
	var kinds []string
	for _, k := range p.Kinds {
		kinds = append(kinds, string(k))
	}
	return progressPayload{Idle: p.Idle, Paused: p.Paused, OwnerPaused: p.OwnerPaused, Escalated: p.Escalated, PauseReason: pauseReasonOf(p), Kinds: kinds, LastAttempt: p.LastAttempt}
}

// pauseReasonOf returns the reason the cooperator is paused, computed from the state now, and "" while it runs: the owner's
// pause outranks the others, an episode that went to the person is the review, and any other pause is the idle turns. It is
// written on every progress so Core never infers it for a payload of this build (a reconfiguration ends the episode, and with
// it the review, while the pause stands).
func pauseReasonOf(p work.CoopProgress) string {
	switch {
	case p.OwnerPaused:
		return workbridgev1.PauseReasonOwner
	case !p.Paused:
		return ""
	case p.Escalated:
		return workbridgev1.PauseReasonReview
	}
	return workbridgev1.PauseReasonNoProgress
}

// withoutMovedSeq returns p without MovedSeq, which the host keeps for the rule about repeated observations and does not
// send, and without the items of the review of the episode (ReviewItem, ReviewPrep, IMPL-067 F-024), which Core reads from the
// items and the signals: a transition that changes only them names no progress to Core, and the payload of the progress is
// what it was. Escalated is sent, as OwnerPaused: Core shows who paused the cooperator (IMPL-069 item 2).
func withoutMovedSeq(p *work.CoopProgress) *work.CoopProgress {
	if p == nil {
		return nil
	}
	c := *p
	c.MovedSeq = 0
	c.ReviewItem, c.ReviewPrep = "", ""
	return &c
}

// peerMessageOf returns the payload form of m without its text.
func peerMessageOf(m work.PeerMessage) peerMessagePayload {
	return peerMessagePayload{
		ID: m.ID, From: m.From, To: m.To, Kind: string(m.Kind), ItemID: m.ItemID, ReplyTo: m.ReplyTo,
		QuestionID: m.QuestionID, Seq: m.Seq, ServiceAction: m.ServiceAction, ServiceParams: serviceParamsOf(m.ServiceParams),
	}
}

// serviceParamsOf returns the payload form of the values of a service line, nil for none.
func serviceParamsOf(params []work.ServiceParam) []workbridgev1.PayloadServiceParam {
	var out []workbridgev1.PayloadServiceParam
	for _, p := range params {
		out = append(out, workbridgev1.PayloadServiceParam{Key: p.Key, Value: p.Value})
	}
	return out
}

// conditionOf returns the payload form of c with its interpretation as text. The text is present even when the
// interpretation is empty, so Core projects the condition as a record of its own.
func conditionOf(c work.Condition) conditionPayload {
	cp := conditionPayload{ID: c.ID, RootItemID: c.RootItemID, MessageID: c.MessageID, AuthorID: c.AuthorID, Seq: c.Seq}
	t := cutText(c.Interpretation)
	cp.Text = &t
	return cp
}

// emptyStatePayload returns a payload with no entities, whose lists encode as empty arrays.
func emptyStatePayload() statePayload {
	return statePayload{Items: []itemPayload{}, Attempts: []attemptPayload{}, Messages: []messagePayload{}, Questions: []questionPayload{}}
}

// changedPayload returns the entities that the transition from prev to next changed, in the form the journal keeps.
// registered tells whether prev is a registered work; when it is not, every entity of next is new.
func changedPayload(prev work.State, registered bool, next work.State) statePayload {
	sp := emptyStatePayload()
	if !registered || !workPayloadEqual(prev.Work, next.Work) {
		w := workOf(next.Work)
		sp.Work = &w
	}
	projectWaitChanged := false
	prevItems := make(map[string]int, len(prev.Items))
	for i, it := range prev.Items {
		prevItems[it.ID] = i
	}
	for pos, it := range next.Items {
		i, known := prevItems[it.ID]
		if next.Project != nil {
			var before work.Item
			if known {
				before = prev.Items[i]
			}
			projectWaitChanged = projectWaitChanged || portfolioWaitChanged(before, it)
		}
		switch {
		case !known:
			sp.Items = append(sp.Items, itemIn(next, pos, true))
		case prev.Items[i].Goal != it.Goal:
			// A rewritten goal travels with the item, so Core can replace the text it holds.
			sp.Items = append(sp.Items, itemIn(next, pos, true))
		case i != pos || !itemEqual(prev.Items[i], it) || retryAnswerChanged(prev, next, it):
			sp.Items = append(sp.Items, itemIn(next, pos, false))
		}
	}
	prevAttempts := make(map[string]int, len(prev.Attempts))
	for i, at := range prev.Attempts {
		prevAttempts[at.ID] = i
	}
	for _, at := range next.Attempts {
		var before *work.Result
		i, known := prevAttempts[at.ID]
		if known {
			before = prev.Attempts[i].Result
		}
		resultNew := at.Result != nil && !resultEqual(before, at.Result)
		if known && !resultNew && attemptScalarsEqual(prev.Attempts[i], at) {
			continue
		}
		ap := attemptOf(at)
		if resultNew {
			r := journalResult(next, at)
			ap.Result = &r
		}
		sp.Attempts = append(sp.Attempts, ap)
	}
	prevMessages := make(map[string]int, len(prev.Messages))
	for i, m := range prev.Messages {
		prevMessages[m.ID] = i
	}
	for _, m := range next.Messages {
		i, known := prevMessages[m.ID]
		if known && prev.Messages[i].ItemID == m.ItemID && prev.Messages[i].NeedsClarification == m.NeedsClarification {
			continue
		}
		mp := messageOf(m)
		if !known {
			t := cutText(m.Text)
			mp.Text = &t
		}
		sp.Messages = append(sp.Messages, mp)
	}
	prevQuestions := make(map[string]int, len(prev.Questions))
	for i, q := range prev.Questions {
		prevQuestions[q.ID] = i
	}
	for _, q := range next.Questions {
		i, known := prevQuestions[q.ID]
		if known && prev.Questions[i].AnswerMessageID == q.AnswerMessageID {
			continue
		}
		qp := questionOf(q)
		if !known {
			t := cutText(q.Text)
			qp.Text = &t
			qp.Files = filesOf(next.OutFilesOf(work.OutTextQuestion, q.ID))
		} else {
			qp.Options = nil
			qp.Sheet = nil
			qp.ServiceAction, qp.ServiceParams = "", nil
		}
		sp.Questions = append(sp.Questions, qp)
	}
	if next.ProjectPortfolioChangedFrom(prev) || next.Project != nil && (projectWaitChanged || len(sp.Questions) > 0) {
		before, known := prev.ProjectPortfolio()
		after, _ := next.ProjectPortfolio()
		if !known || before != after {
			summary := portfolioPayloadOf(after)
			sp.ProjectPortfolio = &summary
		}
	}
	// A message between participants is written once, so the new ones are the ones after the messages the previous
	// state held.
	for i := len(prev.PeerMessages); i < len(next.PeerMessages); i++ {
		m := next.PeerMessages[i]
		pp := peerMessageOf(m)
		t := cutText(m.Text)
		pp.Text = &t
		sp.PeerMessages = append(sp.PeerMessages, pp)
	}
	// A condition is written once as well.
	for i := len(prev.Conditions); i < len(next.Conditions); i++ {
		sp.Conditions = append(sp.Conditions, conditionOf(next.Conditions[i]))
	}
	// A signal is written once too. The hold and the progress of the cooperator are one each: they are named when the
	// transition changed them, and the end of a hold is marked.
	for i := len(prev.Signals); i < len(next.Signals); i++ {
		sp.Signals = append(sp.Signals, signalOf(next.Signals[i]))
	}
	if !holdEqual(prev.Hold, next.Hold) {
		if next.Hold != nil {
			h := holdOf(*next.Hold)
			sp.Hold = &h
		} else {
			sp.HoldEnded = true
		}
	}
	if !progressEqual(withoutMovedSeq(prev.Progress), withoutMovedSeq(next.Progress)) && next.Progress != nil {
		p := progressOf(*next.Progress)
		sp.Progress = &p
	}
	// The status is named when the transition published a new version; the stored status of a state that did not change it
	// is not repeated.
	if !statusEqual(prev.Status, next.Status) && next.Status != nil {
		st := statusOf(*next.Status)
		sp.Status = &st
	}
	if !resourceEqual(prev.Resource, next.Resource) && next.Resource != nil {
		rp := resourceOf(*next.Resource)
		sp.Resource = &rp
	}
	if !decisionsEqual(prev.Decisions, next.Decisions) {
		dp := decisionsOf(next.Decisions)
		sp.Decisions = &dp
	}
	// An exchange is written once with its text; afterwards only its state, its reason and the task it became move, and travel without the text.
	// The words of an exchange travel only while Core allows the exchange of the work (exchangeOf, IMPL-072 A8, D-148 item 9).
	// A pending exchange is not delivered yet (Core has not confirmed its audience again): nothing of it leaves the computer, and it travels as a
	// new exchange once the confirmation delivers it, or closes it without its words.
	for pos, x := range next.Exchanges {
		switch {
		case x.State == work.ExchangePending:
		case pos >= len(prev.Exchanges) || prev.Exchanges[pos].State == work.ExchangePending:
			sp.Exchanges = append(sp.Exchanges, exchangeOf(x, true, next.Work.Exchange))
		case prev.Exchanges[pos] != x:
			sp.Exchanges = append(sp.Exchanges, exchangeOf(x, false, next.Work.Exchange))
		}
	}
	return sp
}

// encodeChanges encodes the changed payload of a transition. A payload above workbridgev1.MaxEventPayloadBytes, or one
// whose lists or dependencies exceed the bounds of Core, is refused: the command then writes nothing, and the owner
// splits the change.
func encodeChanges(sp statePayload) ([]byte, error) {
	if err := checkPayloadBounds(sp); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(sp)
	if err != nil {
		return nil, fmt.Errorf("encode event payload: %w", err)
	}
	if len(raw) > workbridgev1.MaxEventPayloadBytes {
		return nil, fmt.Errorf("worksqlite: event payload of %d bytes exceeds %d", len(raw), workbridgev1.MaxEventPayloadBytes)
	}
	return raw, nil
}

// checkPayloadBounds refuses a transition payload that Core would refuse on ingest: an entity list with more than
// workbridgev1.MaxPayloadListEntries entries, or a changed item with more than workbridgev1.MaxDependsOn dependencies
// (design Assignment). The domain does not bound dependencies, so the producer bounds them here.
func checkPayloadBounds(sp statePayload) error {
	lists := []int{len(sp.Items), len(sp.Attempts), len(sp.Messages), len(sp.Questions), len(sp.PeerMessages), len(sp.Conditions), len(sp.Signals), len(sp.Exchanges)}
	for _, n := range lists {
		if n > workbridgev1.MaxPayloadListEntries {
			return fmt.Errorf("%w: a transition changes %d entities of one kind, more than %d",
				errPayloadBound, n, workbridgev1.MaxPayloadListEntries)
		}
	}
	for _, it := range sp.Items {
		if len(it.DependsOn) > workbridgev1.MaxDependsOn {
			return fmt.Errorf("%w: item %q has %d dependencies, more than %d",
				errPayloadBound, it.ID, len(it.DependsOn), workbridgev1.MaxDependsOn)
		}
	}
	return nil
}

func portfolioPayloadOf(p work.ProjectPortfolio) workbridgev1.PayloadProjectPortfolio {
	out := workbridgev1.PayloadProjectPortfolio{
		Version: p.Version, LastProgressMs: p.LastProgressMs, LastReviewMs: p.LastReviewMs, NoticeRetryMs: p.NoticeRetryMs,
		Mode: p.Mode, State: p.State, Delivery: p.Delivery, Requested: p.Requested, OwnerRequests: p.OwnerRequests,
		Planned: p.Planned, Verified: p.Verified, Blocked: p.Blocked, NeedsOwner: p.NeedsOwner,
		DeliveryConfirmed: p.DeliveryConfirmed, FactsTruncated: p.FactsTruncated, CoordinatorUnavailable: p.CoordinatorUnavailable,
	}
	for _, fact := range p.Facts {
		if fact.Source != "" {
			out.Facts = append(out.Facts, workbridgev1.ProjectPortfolioFact(fact))
		}
	}
	return out
}

// portfolioWaitChanged recognizes entries and exits from waits and their possible move between ledger roots.
func portfolioWaitChanged(a, b work.Item) bool {
	return (a.State == work.ItemWaiting || b.State == work.ItemWaiting) &&
		(a.State != b.State || a.WaitReason != b.WaitReason || a.ParentID != b.ParentID || a.ReviewOf != b.ReviewOf)
}

// errPayloadBound marks a payload refused for a bound of Core; the store maps it to the refusal invalid.
var errPayloadBound = errors.New("worksqlite: event payload exceeds a bound of Core")

// snapshotChunks returns the snapshot of s as encoded chunks, in the order items, attempts, messages, questions,
// messages between participants, conditions, signals, the hold, the progress and the status.
// Each chunk holds at most snapshotBudget bytes of entities and at most workbridgev1.MaxPayloadListEntries entities of
// each kind, so Core accepts every chunk; an entity larger than the byte budget is an error.
func snapshotChunks(s work.State) ([][]byte, error) {
	type entity struct {
		kind int
		raw  json.RawMessage
	}
	const (
		kindItem = iota
		kindAttempt
		kindMessage
		kindQuestion
		kindPeer
		kindCondition
		kindSignal
		kindHold
		kindProgress
		kindStatus
		kindResource
		kindDecisions
		kindExchange
		kindProjectPortfolio
	)
	var all []entity
	add := func(kind int, v any) error {
		raw, err := json.Marshal(v)
		if err != nil {
			return fmt.Errorf("encode snapshot entity: %w", err)
		}
		if len(raw) > snapshotBudget {
			return fmt.Errorf("worksqlite: snapshot entity of %d bytes exceeds %d", len(raw), snapshotBudget)
		}
		all = append(all, entity{kind: kind, raw: raw})
		return nil
	}
	for pos := range s.Items {
		if err := add(kindItem, itemIn(s, pos, true)); err != nil {
			return nil, err
		}
	}
	for _, at := range s.Attempts {
		ap := attemptOf(at)
		if at.Result != nil {
			r := journalResult(s, at)
			ap.Result = &r
		}
		if err := add(kindAttempt, ap); err != nil {
			return nil, err
		}
	}
	for _, m := range s.Messages {
		mp := messageOf(m)
		t := cutText(m.Text)
		mp.Text = &t
		if err := add(kindMessage, mp); err != nil {
			return nil, err
		}
	}
	for _, q := range s.Questions {
		qp := questionOf(q)
		t := cutText(q.Text)
		qp.Text = &t
		qp.Files = filesOf(s.OutFilesOf(work.OutTextQuestion, q.ID))
		if err := add(kindQuestion, qp); err != nil {
			return nil, err
		}
	}
	for _, m := range s.PeerMessages {
		pp := peerMessageOf(m)
		t := cutText(m.Text)
		pp.Text = &t
		if err := add(kindPeer, pp); err != nil {
			return nil, err
		}
	}
	for _, c := range s.Conditions {
		if err := add(kindCondition, conditionOf(c)); err != nil {
			return nil, err
		}
	}
	for _, g := range s.Signals {
		if err := add(kindSignal, signalOf(g)); err != nil {
			return nil, err
		}
	}
	if s.Hold != nil {
		if err := add(kindHold, holdOf(*s.Hold)); err != nil {
			return nil, err
		}
	}
	if s.Progress != nil {
		if err := add(kindProgress, progressOf(*s.Progress)); err != nil {
			return nil, err
		}
	}
	if s.Status != nil {
		if err := add(kindStatus, statusOf(*s.Status)); err != nil {
			return nil, err
		}
	}
	if s.Resource != nil {
		if err := add(kindResource, resourceOf(*s.Resource)); err != nil {
			return nil, err
		}
	}
	if decisions := decisionsOf(s.Decisions); len(decisions.Entries) > 0 {
		if err := add(kindDecisions, decisions); err != nil {
			return nil, err
		}
	}
	for _, x := range s.Exchanges {
		if x.State == work.ExchangePending {
			// Not delivered yet: nothing of it leaves the computer (diffPayload).
			continue
		}
		if err := add(kindExchange, exchangeOf(x, true, s.Work.Exchange)); err != nil {
			return nil, err
		}
	}
	if project, ok := s.ProjectPortfolio(); ok {
		if err := add(kindProjectPortfolio, portfolioPayloadOf(project)); err != nil {
			return nil, err
		}
	}
	var chunks [][]byte
	cur := snapshotChunk{Items: []json.RawMessage{}, Attempts: []json.RawMessage{}, Messages: []json.RawMessage{}, Questions: []json.RawMessage{}}
	size, filled := 0, false
	var counts [kindProjectPortfolio + 1]int
	flush := func() error {
		raw, err := json.Marshal(cur)
		if err != nil {
			return fmt.Errorf("encode snapshot chunk: %w", err)
		}
		chunks = append(chunks, raw)
		cur = snapshotChunk{Items: []json.RawMessage{}, Attempts: []json.RawMessage{}, Messages: []json.RawMessage{}, Questions: []json.RawMessage{}}
		size, filled = 0, false
		counts = [kindProjectPortfolio + 1]int{}
		return nil
	}
	for _, e := range all {
		if filled && (size+len(e.raw) > snapshotBudget || counts[e.kind] >= workbridgev1.MaxPayloadListEntries) {
			if err := flush(); err != nil {
				return nil, err
			}
		}
		switch e.kind {
		case kindItem:
			cur.Items = append(cur.Items, e.raw)
		case kindAttempt:
			cur.Attempts = append(cur.Attempts, e.raw)
		case kindMessage:
			cur.Messages = append(cur.Messages, e.raw)
		case kindPeer:
			cur.PeerMessages = append(cur.PeerMessages, e.raw)
		case kindCondition:
			cur.Conditions = append(cur.Conditions, e.raw)
		case kindSignal:
			cur.Signals = append(cur.Signals, e.raw)
		case kindHold:
			cur.Hold = e.raw
		case kindProgress:
			cur.Progress = e.raw
		case kindStatus:
			cur.Status = e.raw
		case kindResource:
			cur.Resource = e.raw
		case kindDecisions:
			cur.Decisions = e.raw
		case kindExchange:
			cur.Exchanges = append(cur.Exchanges, e.raw)
		case kindProjectPortfolio:
			cur.ProjectPortfolio = e.raw
		default:
			cur.Questions = append(cur.Questions, e.raw)
		}
		counts[e.kind]++
		size += len(e.raw)
		filled = true
	}
	if filled {
		if err := flush(); err != nil {
			return nil, err
		}
	}
	return chunks, nil
}

// eventBody is the stored form of one journal event as the push sends it, without the digest. Its field order and
// omitempty marks are those of workbridgev1.Event, so the digest of a stored event is the sha256 of the bytes its
// push carries. A stored event is never rebuilt, so the digest never changes.
type eventBody struct {
	Seq        int64           `json:"seq"`
	Kind       string          `json:"kind"`
	ItemID     string          `json:"itemId,omitempty"`
	CommandRef string          `json:"commandRef,omitempty"`
	Origin     string          `json:"origin"`
	At         string          `json:"at"`
	Payload    json.RawMessage `json:"payload"`
}

// eventDigest returns the hex sha256 of the encoded eventBody b.
func eventDigest(b eventBody) (string, error) {
	raw, err := json.Marshal(b)
	if err != nil {
		return "", fmt.Errorf("encode event body: %w", err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}
