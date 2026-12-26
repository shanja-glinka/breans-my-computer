package worksqlite

import (
	"reflect"
	"slices"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// workScalarsEqual reports whether two works have the same configuration fields.
// The participants are compared separately.
func workScalarsEqual(a, b work.Work) bool {
	return a.ID == b.ID && a.OwnerID == b.OwnerID && a.RepresentativeID == b.RepresentativeID &&
		a.ConfigRevision == b.ConfigRevision && a.Limits.Equal(b.Limits) && a.SessionPolicy == b.SessionPolicy &&
		a.SessionRevision == b.SessionRevision && a.LocalOnly == b.LocalOnly && a.LocalCooperatorID == b.LocalCooperatorID
}

// workPayloadEqual reports whether two works have the same configuration as a journal payload shows it: the
// fields of workbridgev1.PayloadWork. Roles, effective role grants and the review policy are local configuration, not
// payload fields, so a change of only those writes no work entity into an event.
func workPayloadEqual(a, b work.Work) bool {
	return a.ID == b.ID && a.OwnerID == b.OwnerID && a.RepresentativeID == b.RepresentativeID &&
		a.ConfigRevision == b.ConfigRevision &&
		a.Limits.MaxParallelPerParticipant == b.Limits.MaxParallelPerParticipant &&
		a.Limits.MaxAttempts == b.Limits.MaxAttempts &&
		slices.EqualFunc(a.Participants, b.Participants, func(x, y work.Participant) bool {
			return x.ID == y.ID && x.AgentID == y.AgentID && x.Kind == y.Kind
		})
}

// itemEqual reports whether two items hold the same mutable values, dependencies
// included. The goal is written once and is compared by the caller, and the position
// of an item in the state is compared by the caller too. The queue mark of a task posted to a role (QueueRole, QueuedAtMs;
// IMPL-070, D-126) is compared, or a hand-out that only clears it would never be written, and so is the pipeline (After).
func itemEqual(a, b work.Item) bool {
	return a.ID == b.ID && a.WorkID == b.WorkID && a.AuthorID == b.AuthorID && a.LeadID == b.LeadID &&
		a.AssigneeID == b.AssigneeID && a.AddressedTo == b.AddressedTo && a.ParentID == b.ParentID &&
		slices.Equal(a.DependsOn, b.DependsOn) && a.SourceMessageID == b.SourceMessageID &&
		a.HandoverTo == b.HandoverTo && a.State == b.State && a.WaitReason == b.WaitReason &&
		a.FailureReason == b.FailureReason && a.Revision == b.Revision && a.AcceptedSeq == b.AcceptedSeq &&
		a.Generation == b.Generation && a.Attempts == b.Attempts && a.Role == b.Role &&
		a.ReviewOf == b.ReviewOf && a.FixOf == b.FixOf && a.WaitDetail == b.WaitDetail &&
		a.Kind == b.Kind && a.RequestMessageID == b.RequestMessageID && a.Continues == b.Continues &&
		a.Condition == b.Condition && a.ReconsiderAtMs == b.ReconsiderAtMs &&
		a.ObservesItemID == b.ObservesItemID && a.ObserveSinceSeq == b.ObserveSinceSeq && a.ObserveUpToSeq == b.ObserveUpToSeq &&
		a.QueueRole == b.QueueRole && a.QueuedAtMs == b.QueuedAtMs && slices.Equal(a.After, b.After) &&
		a.Takeover == b.Takeover && a.ReviewHeld == b.ReviewHeld && a.RenewSession == b.RenewSession &&
		a.ReportOf == b.ReportOf && a.AnswerOf == b.AnswerOf &&
		a.RetriedGeneration == b.RetriedGeneration && a.RetriedSeq == b.RetriedSeq && a.CooperatorRetried == b.CooperatorRetried && a.Replaces == b.Replaces &&
		a.MergeOf == b.MergeOf && reflect.DeepEqual(a.Merge, b.Merge) && reflect.DeepEqual(a.Return, b.Return)
}

// attemptScalarsEqual reports whether two attempts hold the same values, without
// their results, which are compared by resultEqual.
func attemptScalarsEqual(a, b work.Attempt) bool {
	return a.ID == b.ID && a.ItemID == b.ItemID && a.Generation == b.Generation &&
		a.ExecutionRequestID == b.ExecutionRequestID && a.ParticipantID == b.ParticipantID &&
		a.Outcome == b.Outcome && a.RawOutput == b.RawOutput && a.StartedAtMs == b.StartedAtMs &&
		a.StaleConditions == b.StaleConditions && a.FailureReason == b.FailureReason && a.RefusalCode == b.RefusalCode &&
		handoffEqual(a.Handoff, b.Handoff) && a.Continuation == b.Continuation && a.ContextTokens == b.ContextTokens &&
		a.OutputTokens == b.OutputTokens && a.IdleLimit == b.IdleLimit && a.ReconciledOutcome == b.ReconciledOutcome
}

// handoffEqual reports whether two handoffs of an attempt are the same, and two nil handoffs are equal.
func handoffEqual(a, b *work.Handoff) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Done == b.Done && a.Remaining == b.Remaining && a.Next == b.Next && a.Rejected == b.Rejected && a.Effects == b.Effects &&
		a.AtMs == b.AtMs && slices.Equal(a.Sources, b.Sources)
}

// holdEqual reports whether two holds of the whole work are the same, and two nil holds are equal.
func holdEqual(a, b *work.WorkHold) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// statusEqual reports whether two statuses of the work are the same, and two nil statuses are equal.
func statusEqual(a, b *work.WorkStatus) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// progressEqual reports whether two progresses of the cooperator are the same, and two nil ones are equal.
func progressEqual(a, b *work.CoopProgress) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Idle == b.Idle && a.Paused == b.Paused && a.LastAttempt == b.LastAttempt && a.MovedSeq == b.MovedSeq &&
		a.ReviewItem == b.ReviewItem && a.ReviewPrep == b.ReviewPrep && a.Escalated == b.Escalated && a.OwnerPaused == b.OwnerPaused && slices.Equal(a.Kinds, b.Kinds)
}

// resultEqual reports whether two results hold the same values, and two nil results
// are equal.
func resultEqual(a, b *work.Result) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.ItemID == b.ItemID && a.AttemptID == b.AttemptID && a.SubmittedBy == b.SubmittedBy &&
		a.Text == b.Text && a.ServiceAction == b.ServiceAction && a.ToPerson == b.ToPerson &&
		slices.Equal(a.Evidence, b.Evidence) && reflect.DeepEqual(a.Delivery, b.Delivery)
}

// peerMessageEqual reports whether two messages between participants hold the same values: a message is written once.
func peerMessageEqual(a, b work.PeerMessage) bool {
	return a.ID == b.ID && a.From == b.From && a.To == b.To && a.Kind == b.Kind && a.Text == b.Text && a.ItemID == b.ItemID &&
		a.ReplyTo == b.ReplyTo && a.QuestionID == b.QuestionID && a.Seq == b.Seq && a.ForAnswer == b.ForAnswer &&
		a.ServiceAction == b.ServiceAction && slices.Equal(a.ServiceParams, b.ServiceParams)
}

// messageWrittenOnce reports whether two messages agree on every field that is
// written once. The item link and the clarification flag may change and are ignored.
func messageWrittenOnce(a, b work.Message) bool {
	a.ItemID, b.ItemID = "", ""
	a.NeedsClarification, b.NeedsClarification = false, false
	return reflect.DeepEqual(a, b)
}

// decisionsEqual reports whether the active entries of two journals are the same: what the payload shows, so a removed entry that stays in the history
// changes nothing by itself.
func decisionsEqual(a, b []work.Decision) bool {
	return reflect.DeepEqual(decisionsOf(a), decisionsOf(b))
}

// resourceEqual reports whether two resources of the work are the same, and two nil resources are equal.
func resourceEqual(a, b *work.Resource) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}
