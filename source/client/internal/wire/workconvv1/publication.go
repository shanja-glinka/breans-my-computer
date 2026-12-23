package workconvv1

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

var representativeID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

const (
	// PublicationRoute is the signed route class for Work publication and reads.
	PublicationRoute = "work_publication_v1"
	// ApplyPath receives Core's frozen journal and candidate tail.
	ApplyPath = wire.MachinePathPrefix + "work:messages:apply"
	// RoutePath receives the current route of a published Work from Core, apart from any candidate (IMPL-083 W8C-01).
	RoutePath = wire.MachinePathPrefix + "work:messages:route"
	// ReadPath serves authorized pages, file checks and review data.
	ReadPath = wire.MachinePathPrefix + "work:messages:read"
	// JournalLane identifies publication intents from the captured Work journal.
	JournalLane = "journal"
	// CandidateLane identifies original phase 4 candidate sequence positions.
	CandidateLane = "candidate"
	// JournalEpoch is the only journal epoch a Work publication has: the capture issues positions of epoch 1 and nothing rotates the
	// epoch (IMPL-083 cleanup 7.12). A batch of another epoch is refused by the wire before any write, so it can never move Messenger's
	// cursor past the epoch the sender uses.
	JournalEpoch = 1
	// MaxProgressBytes is the bound of a progress line of the representative to the owner. It is the bound of work.MaxOwnerProgressBytes,
	// which the wire (stdlib only) cannot import; a test of workprojection keeps the two equal.
	MaxProgressBytes = 480
	// ProgressIDPrefix is the prefix of the text id of a progress line (work.OwnerProgressIDPrefix, kept equal by the same test).
	ProgressIDPrefix = "progress-"
)

// WorkScope is the permanent identity of a Work publication: the owner, the Work, its container and its conversation (IMPL-083 cleanup
// 7.12). It carries no route: rotating or rebinding the Work route never changes it, so a batch, an acknowledgement and a read stay
// valid across a route change. The route belongs to the original phase 4 candidate alone (its own PublicationScope) and to the batch header
// of the candidate lane (ApplyBody.RouteEpoch and Binding).
type WorkScope struct {
	OwnerID        string `json:"ownerId"`
	WorkID         string `json:"workId"`
	ContainerID    string `json:"containerId"`
	ConversationID string `json:"conversationId"`
}

// Valid checks the four identities of the Work.
func (s WorkScope) Valid() bool {
	return workleasev1.ValidIDs(s.OwnerID, s.WorkID, s.ContainerID, s.ConversationID)
}

// covers reports whether a candidate's publication scope names this Work, container and conversation; its epoch and snapshot are the
// route of the moment the candidate was staged and are not compared.
func (s WorkScope) covers(p PublicationScope) bool {
	return p.WorkID == s.WorkID && p.ContainerID == s.ContainerID && p.ConversationID == s.ConversationID
}

// ApplyEntry preserves the stable identity of one Work text or one original phase 4 candidate.
type ApplyEntry struct {
	Seq       int64                   `json:"seq"`
	Source    workbridgev1.JournalRef `json:"source"`
	Text      *WorkText               `json:"text,omitempty"`
	Candidate *Candidate              `json:"candidate,omitempty"`
	Notice    *Notice                 `json:"notice,omitempty"`
	// Reply is the conversation reply of a journal text, computed by Core at capture with the one reply predicate and mapping
	// (IMPL-083 cleanup 7.12): Messenger writes it into the Work conversation once, by its key. It is absent for a
	// candidate, a tombstone and every text that is not a reply.
	Reply *Reply `json:"reply,omitempty"`
}

// Notice supplements the original phase 4 candidate with the exact notice CAS basis.
type Notice struct {
	NoticeID            string `json:"noticeId"`
	AssignmentID        string `json:"assignmentId"`
	RunSeq              int64  `json:"runSeq"`
	PlanRevision        int64  `json:"planRevision"`
	PauseEpoch          int64  `json:"pauseEpoch"`
	PublicationRevision int64  `json:"publicationRevision"`
}

func (n Notice) valid() bool {
	return workleasev1.ValidIDs(n.NoticeID, n.AssignmentID) && n.RunSeq > 0 && n.PlanRevision > 0 &&
		n.PauseEpoch >= 0 && n.PublicationRevision > 0
}

// ApplyBody is the canonical signed and hashed Work publication batch.
type ApplyBody struct {
	wire.Header
	Issuer       string       `json:"issuer"`
	Scope        WorkScope    `json:"scope"`
	Lane         string       `json:"lane"`
	JournalEpoch int64        `json:"journalEpoch,omitempty"`
	From         int64        `json:"from"`
	To           int64        `json:"to"`
	Entries      []ApplyEntry `json:"entries"`
	// RouteEpoch is the epoch of the Work's current route in Core when the candidate batch was sealed (any mode, Bridge included). It is
	// set for the candidate lane only; the journal lane carries zero.
	RouteEpoch int64 `json:"routeEpoch,omitempty"`
	// Binding is the grant of the current local route, absent on a Bridge route or without a local one. It is set for the candidate lane
	// only and, when present, is of the batch's Work and of RouteEpoch.
	Binding *PublicationGrant `json:"binding,omitempty"`
	// LeaseUntil is the end of the Core lease the batch is sent under, on Core's clock (IMPL-083 phase 5 R2-CORE-01). Messenger refuses a batch
	// whose end is not after its own clock, and a batch that names none. A send stamps it on a copy of the sealed batch: the digest does not
	// cover it, so a batch sealed under an earlier lease is sent again as it was sealed, and its receipt still answers an exact repeat.
	LeaseUntil *time.Time `json:"leaseUntil,omitempty"`
}

// routeValid checks the route header of the lane: a candidate batch names its route epoch and, when it has one, a grant of this Work and
// of that epoch; a journal batch names no route at all.
func (b ApplyBody) routeValid() bool {
	if b.Lane == JournalLane {
		return b.RouteEpoch == 0 && b.Binding == nil
	}
	if b.RouteEpoch <= 0 {
		return false
	}
	g := b.Binding
	return g == nil || (g.Valid() && g.Scope.OwnerID == b.Scope.OwnerID && g.Scope.WorkID == b.Scope.WorkID &&
		g.Scope.ContainerID == b.Scope.ContainerID && g.Scope.ConversationID == b.Scope.ConversationID &&
		g.Scope.RouteEpoch == b.RouteEpoch && g.Publication.PublicationEpoch == b.RouteEpoch)
}

// RouteBody is the route of a published Work that Core sends Messenger when the route moves (IMPL-083 W8C-01): rotation, rebinding or
// local→Bridge raise the epoch whether or not the candidate lane has anything to send, and a staged candidate of a route Core has closed
// must not wait for the next candidate to learn it. RouteEpoch and Binding follow the rules of the candidate batch header.
type RouteBody struct {
	wire.Header
	Issuer     string            `json:"issuer"`
	Scope      WorkScope         `json:"scope"`
	RouteEpoch int64             `json:"routeEpoch"`
	Binding    *PublicationGrant `json:"binding,omitempty"`
}

// Route is the signed route notice: the body and its digest.
type Route struct {
	RouteBody
	Digest string `json:"digest"`
}

// Seal returns the route notice with its digest.
func (b RouteBody) Seal() (Route, error) {
	body, err := workleasev1.Canonical(b)
	if err != nil {
		return Route{}, err
	}
	return Route{RouteBody: b, Digest: workleasev1.Digest(body)}, nil
}

// Validate checks the notice as the header of a candidate batch is checked: version, issuer, scope, a positive route epoch and a grant,
// when present, of this Work and of that epoch, and the digest.
func (r Route) Validate() error {
	h := ApplyBody{Header: r.Header, Issuer: r.Issuer, Scope: r.Scope, Lane: CandidateLane, RouteEpoch: r.RouteEpoch, Binding: r.Binding}
	if r.V != wire.Version || r.Issuer != wire.ServiceCore || !r.Scope.Valid() || !h.routeValid() {
		return workleasev1.ErrInvalid
	}
	body, err := workleasev1.Canonical(r.RouteBody)
	if err != nil || workleasev1.Digest(body) != r.Digest {
		return workleasev1.ErrInvalid
	}
	return nil
}

// RouteAck answers a route notice: the scope and the route epoch of the notice, and Floor, the route floor of the Work in Messenger after
// it (never below RouteEpoch once accepted).
type RouteAck struct {
	Scope      WorkScope `json:"scope"`
	RouteEpoch int64     `json:"routeEpoch"`
	Floor      int64     `json:"floor"`
}

// Matches reports whether the acknowledgement answers the notice r.
func (a RouteAck) Matches(r Route) bool {
	return a.Scope == r.Scope && a.RouteEpoch == r.RouteEpoch && a.Floor >= r.RouteEpoch
}

// Apply is an immutable delivery envelope under the current writer epoch.
type Apply struct {
	ApplyBody
	Digest string `json:"digest"`
}

// Validate checks a bounded, contiguous batch and the immutable identities it covers.
func (r Apply) Validate() error {
	if r.V != wire.Version || r.Issuer != wire.ServiceCore || !r.Scope.Valid() ||
		!applyLaneValid(r.Lane, r.JournalEpoch) || !r.routeValid() || !rangeValid(r.From, r.To, len(r.Entries)) {
		return workleasev1.ErrInvalid
	}
	for i, entry := range r.Entries {
		if entry.Seq != r.From+int64(i) || !entry.validFor(r.Scope, r.Lane, r.JournalEpoch) {
			return workleasev1.ErrInvalid
		}
	}
	body, err := r.canonical()
	if err != nil || len(body)+len(`,"digest":""`)+len(r.Digest) > workleasev1.MaxWireBytes || workleasev1.Digest(body) != r.Digest {
		return workleasev1.ErrInvalid
	}
	return nil
}

// canonical is the canonical form of the batch with the form data of each candidate normalized as its RenderDigest normalizes it
// (F5K-09): two serializations of one form are one batch. The lease end is the delivery of the batch, not its content, so it is left out.
func (b ApplyBody) canonical() ([]byte, error) {
	b.LeaseUntil = nil
	b.Entries = slices.Clone(b.Entries)
	for i := range b.Entries {
		if c := b.Entries[i].Candidate; c != nil {
			normalized, err := normalizedCandidates([]Candidate{*c})
			if err != nil {
				return nil, err
			}
			b.Entries[i].Candidate = &normalized[0]
		}
	}
	return workleasev1.Canonical(b)
}

// Seal returns the batch with its digest.
func (b ApplyBody) Seal() (Apply, error) {
	body, err := b.canonical()
	if err != nil {
		return Apply{}, err
	}
	return Apply{ApplyBody: b, Digest: workleasev1.Digest(body)}, nil
}

// PublicationCandidateDigest is the identity of one candidate in transfer, over the form data normalized as its RenderDigest (F5K-09).
func PublicationCandidateDigest(c Candidate) (string, error) {
	normalized, err := normalizedCandidates([]Candidate{c})
	if err != nil {
		return "", err
	}
	return workleasev1.DigestOf(normalized[0])
}

func applyLaneValid(lane string, journalEpoch int64) bool {
	return (lane == JournalLane && journalEpoch == JournalEpoch) || (lane == CandidateLane && journalEpoch == 0)
}

func rangeValid(from, to int64, count int) bool {
	return from > 0 && to >= from && count > 0 && count <= workleasev1.MaxBatch && to-from == int64(count-1)
}

// replyFits reports whether the reply of a journal entry, when it has one, is the reply of its own live text (IMPL-083 W8-09): the same
// text id and thread position, a text that is no tombstone and keeps its words, the words of the text as the reply text, and the reply
// kind that the kind of the text maps to (a question is a question, a result a result, a peer message progress). A question names its own
// text as its question and no other kind names a question; a progress line has the reserved id, a body of 1 to MaxProgressBytes bytes,
// the owner of the Work as its addressee and the owner-only audience. The label is bounded UTF-8. What only Core knows (the representative
// of the Work, the labels of the team, the item facts, whether the text is staged) is not checked here: it stays Core's decision in
// ReplyOfText.
func (e ApplyEntry) replyFits(s WorkScope) bool {
	r, t := e.Reply, e.Text
	if r == nil {
		return true
	}
	if t.Deleted || t.WordsHidden != "" || r.TextID != t.TextID || r.Ord != t.Ord || r.Ord < 1 || r.Text != t.Body ||
		len(r.Text) > MaxTextBytes || !utf8.ValidString(r.Text) ||
		r.AuthorParticipantLabel == "" || len(r.AuthorParticipantLabel) > MaxLabelBytes || !utf8.ValidString(r.AuthorParticipantLabel) {
		return false
	}
	if r.RepresentativeAgentID != "" {
		if !representativeID.MatchString(r.RepresentativeAgentID) || r.RepresentativeAgentID == "00000000-0000-0000-0000-000000000000" || r.Kind == ReplyQuestion {
			return false
		}
	}
	switch r.Kind {
	case ReplyQuestion:
		return t.Kind == "question" && r.QuestionID == r.TextID && (t.AddressedTo == "" || t.ToPerson)
	case ReplyResult:
		return t.Kind == "result" && r.QuestionID == ""
	case ReplyProgress:
		return t.Kind == "peer_message" && r.QuestionID == "" && strings.HasPrefix(r.TextID, ProgressIDPrefix) &&
			len(r.TextID) > len(ProgressIDPrefix) && len(r.Text) >= 1 && len(r.Text) <= MaxProgressBytes &&
			t.AddressedTo == s.OwnerID && t.OwnerOnly
	}
	return false
}

func (e ApplyEntry) validFor(s WorkScope, lane string, journalEpoch int64) bool {
	if !e.Source.Valid() || e.Source.WorkID != s.WorkID {
		return false
	}
	if lane == JournalLane {
		// A journal text mirrors a text of the Work thread, which always has its time.
		return e.Text != nil && e.Candidate == nil && e.Notice == nil && e.Text.validFor(s) && !e.Text.At.IsZero() &&
			e.Source.JournalEpoch == journalEpoch && e.Text.SourceEventID == e.Source.SourceEventID && e.replyFits(s) &&
			// The capture issues the position of the lane as the Seq of the journal reference of an entry, and the lane position is
			// the Seq of the entry (mirrorCaptureText): the two are one number in this lane.
			e.Source.Seq == e.Seq
	}
	if e.Text != nil || e.Reply != nil || e.Candidate == nil || !e.Candidate.Valid() || !s.covers(e.Candidate.PublicationScope) ||
		e.Candidate.CandidateSeq != e.Seq || e.Candidate.Payload.InputSet.Inputs[0].OwnerID != s.OwnerID ||
		e.Source.TurnRef == nil || e.Source.TurnRef.ExecutionRequestID != e.Candidate.ExecutionRequestID {
		return false
	}
	if e.Candidate.Payload.Kind == WorkNotice {
		return e.Notice != nil && e.Notice.valid() && !e.Candidate.Payload.NotifyOnReaction
	}
	if e.Candidate.Payload.NotifyOnReaction && slices.ContainsFunc(e.Candidate.Payload.InputSet.Inputs, scheduledInput) {
		return false
	}
	return e.Notice == nil
}

func scheduledInput(input workleasev1.InputOrigin) bool {
	return input.SourceKind == workleasev1.AssignmentWake
}

// ApplyOutcome is the receipt for one transport position, with a visible result only when already committed.
type ApplyOutcome struct {
	Seq           int64      `json:"seq"`
	TextID        string     `json:"textId"`
	Disposition   string     `json:"disposition"`
	StageRevision int64      `json:"stageRevision,omitempty"`
	NoticeID      string     `json:"noticeId,omitempty"`
	RetryAt       *time.Time `json:"retryAt,omitempty"`
	// Stage is the original range receipt of a staged candidate (F5K-08): a repeated Apply after a lost StageAck returns it again, and
	// the transfer inherits exactly this receipt.
	Stage    *StageAck        `json:"stageAck,omitempty"`
	Visible  *VisibleReceipt  `json:"visibleReceipt,omitempty"`
	Rejected *RejectedReceipt `json:"rejectedReceipt,omitempty"`
}

const (
	// Staged means bytes are durable without a visible position.
	Staged = "staged"
	// Applied means the journal text revision was applied.
	Applied = "applied"
	// Published refers to an exact existing visibility commit.
	Published = "published"
	// Rejected refers to an exact existing terminal rejection.
	Rejected = "rejected"
	// WantFrom reports the missing position without acknowledging the batch.
	WantFrom = "want_from"
	// Recorded acknowledges the full transport batch.
	Recorded = "recorded"
)

// ApplyAck binds the full request scope, range and digest; its nested receipts carry the scope of their own candidate.
// A staged notice stays staged in this receipt even after its separate visibility event.
type ApplyAck struct {
	wire.Header
	Issuer       string         `json:"issuer"`
	Scope        WorkScope      `json:"scope"`
	Lane         string         `json:"lane"`
	JournalEpoch int64          `json:"journalEpoch,omitempty"`
	From         int64          `json:"from"`
	To           int64          `json:"to"`
	Digest       string         `json:"digest"`
	Status       string         `json:"status"`
	WantFrom     int64          `json:"wantFrom,omitempty"`
	Outcomes     []ApplyOutcome `json:"outcomes,omitempty"`
	// Proof is Messenger's receipt proof over [ApplyAck.SigningBytes] with the Core↔Messenger pair key (IMPL-083 phase 5 §4, W06):
	// Core accepts no acknowledgement whose proof does not verify.
	Proof string `json:"proof,omitempty"`
}

// applyAckDomain separates the receipt claims of a Work publication acknowledgement from every other signed payload.
const applyAckDomain = "breans-f5-apply-ack-v1\n"

// maxApplyAckProof bounds the proof of an acknowledgement.
const maxApplyAckProof = 128

// SigningBytes returns the claims Messenger's receipt proof covers: the domain and the acknowledgement without its proof, so the proof
// binds the exact Work, container and conversation scope, the lane, the range, the digest and every outcome.
func (a ApplyAck) SigningBytes() ([]byte, error) {
	a.Proof = ""
	raw, err := json.Marshal(a)
	if err != nil {
		return nil, err
	}
	return append([]byte(applyAckDomain), raw...), nil
}

// Validate checks the acknowledgement union and receipt scope.
func (a ApplyAck) Validate() error {
	if a.V != wire.Version || len(a.Proof) > maxApplyAckProof || a.Issuer != wire.ServiceMessenger || !a.Scope.Valid() ||
		!applyLaneValid(a.Lane, a.JournalEpoch) || !workleasev1.ValidDigest(a.Digest) ||
		a.From < 1 || a.To < a.From || a.To-a.From >= workleasev1.MaxBatch {
		return workleasev1.ErrInvalid
	}
	if a.Status == WantFrom && a.WantFrom > 0 && a.WantFrom < a.From && len(a.Outcomes) == 0 {
		return nil
	}
	if a.Status != Recorded || a.WantFrom != 0 || !rangeValid(a.From, a.To, len(a.Outcomes)) {
		return workleasev1.ErrInvalid
	}
	for i, o := range a.Outcomes {
		if o.Seq != a.From+int64(i) || !o.validFor(a.Scope, a.Lane) {
			return workleasev1.ErrInvalid
		}
	}
	return nil
}

func (o ApplyOutcome) validFor(s WorkScope, lane string) bool {
	if !workleasev1.ValidIDs(o.TextID) {
		return false
	}
	if o.Disposition == Staged {
		stage := o.Stage
		if lane == CandidateLane && (stage == nil || stage.V != wire.Version || stage.Validate() != nil ||
			!s.covers(stage.PublicationScope) || o.Seq < stage.From || o.Seq > stage.To) || lane == JournalLane && stage != nil {
			return false
		}
		return o.Visible == nil && o.Rejected == nil && o.StageRevision > 0 &&
			(o.NoticeID == "" || (lane == CandidateLane && workleasev1.ValidIDs(o.NoticeID))) &&
			(o.RetryAt == nil || (o.NoticeID != "" && workleasev1.ValidTime(*o.RetryAt)))
	}
	if o.StageRevision != 0 || o.NoticeID != "" || o.RetryAt != nil || o.Stage != nil {
		return false
	}
	switch o.Disposition {
	case Applied:
		return lane == JournalLane && o.Visible == nil && o.Rejected == nil
	case Published:
		r := o.Visible
		return lane == CandidateLane && o.Rejected == nil && r != nil && r.V == wire.Version && r.Validate() == nil &&
			s.covers(r.PublicationScope) && r.CandidateSeq == o.Seq && r.TextID == o.TextID
	case Rejected:
		r := o.Rejected
		return lane == CandidateLane && o.Visible == nil && r != nil && r.V == wire.Version && r.Validate() == nil &&
			s.covers(r.PublicationScope) && r.CandidateSeq == o.Seq && r.TextID == o.TextID
	}
	return false
}

// Matches reports whether a recorded ACK covers the exact batch and immutable outcomes. A staged candidate of a candidate batch must name
// this batch's range and the digest of its candidates (IMPL-083 phase 5 M19): a StageAck of another range or digest is not this batch's receipt.
func (a ApplyAck) Matches(r Apply) bool {
	if a.Validate() != nil || r.Validate() != nil || a.Status != Recorded ||
		a.Scope != r.Scope || a.Lane != r.Lane || a.JournalEpoch != r.JournalEpoch ||
		a.From != r.From || a.To != r.To || a.Digest != r.Digest {
		return false
	}
	rangeDigest, ok := r.candidateRangeDigest()
	if !ok {
		return false
	}
	for i, o := range a.Outcomes {
		e := r.Entries[i]
		if e.Text != nil && o.TextID != e.Text.TextID {
			return false
		}
		if e.Candidate != nil && !o.matchesCandidate(*e.Candidate, e.Notice) {
			return false
		}
		if o.Disposition == Staged && a.Lane == CandidateLane &&
			(o.Stage == nil || o.Stage.From != r.From || o.Stage.To != r.To || o.Stage.Digest != rangeDigest) {
			return false
		}
	}
	return true
}

// candidateRangeDigest is the digest that names the candidates of a candidate batch in order (workconvv1.CandidateRangeDigest). It reports
// false for a batch with no candidate lane.
func (r Apply) candidateRangeDigest() (string, bool) {
	if r.Lane != CandidateLane {
		return "", true
	}
	cands := make([]Candidate, 0, len(r.Entries))
	for _, e := range r.Entries {
		if e.Candidate == nil {
			return "", false
		}
		cands = append(cands, *e.Candidate)
	}
	digest, err := CandidateRangeDigest(cands)
	if err != nil {
		return "", false
	}
	return digest, true
}

func (o ApplyOutcome) matchesCandidate(c Candidate, notice *Notice) bool {
	return o.TextID == c.Payload.TextID &&
		(o.Stage == nil || o.Stage.PublicationScope == c.PublicationScope) &&
		(o.Visible == nil || (o.Visible.PublicationScope == c.PublicationScope && o.Visible.CandidateSeq == c.CandidateSeq && o.Visible.RenderDigest == c.RenderDigest && o.Visible.Kind == c.Payload.Kind &&
			(o.Visible.ExecutionRequestID == "" || o.Visible.ExecutionRequestID == c.ExecutionRequestID) &&
			(notice == nil || o.Visible.PublicationRevision == notice.PublicationRevision))) &&
		(o.Rejected == nil || (o.Rejected.PublicationScope == c.PublicationScope && o.Rejected.CandidateSeq == c.CandidateSeq &&
			o.Rejected.RenderDigest == c.RenderDigest &&
			o.Rejected.ExecutionRequestID == c.ExecutionRequestID && o.Rejected.FinalActionKey == c.Payload.InputSet.ActionKey)) &&
		(o.Disposition != Staged || ((notice == nil && o.NoticeID == "") || (notice != nil && o.NoticeID == notice.NoticeID)))
}
