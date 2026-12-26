package work

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
)

// registered reports whether the state belongs to a registered work.
func (s State) registered() bool {
	return s.Work.ID != ""
}

// begin checks the command envelope and that the work is registered; every
// operation except RegisterWork starts with it.
func (s State) begin(ref string, origin threadcore.Origin) error {
	if err := checkCommand(ref, origin); err != nil {
		return err
	}
	if !s.registered() {
		return fmt.Errorf("%w: work is not registered", ErrNotFound)
	}
	return nil
}

// checkCommand rejects a command without a reference or with an unknown origin.
func checkCommand(ref string, origin threadcore.Origin) error {
	if ref == "" {
		return fmt.Errorf("%w: command reference is empty", ErrInvalid)
	}
	switch origin {
	case threadcore.OriginHuman, threadcore.OriginAgent, threadcore.OriginSystem:
		return nil
	default:
		return fmt.Errorf("%w: unknown origin %q", ErrInvalid, origin)
	}
}

// newEvent appends the next journal entry to next and advances its sequence.
func newEvent(next *State, kind EventKind, itemID, ref string, origin threadcore.Origin) Event {
	ev := Event{Seq: next.NextSeq, Kind: kind, ItemID: itemID, CommandRef: ref, Origin: origin}
	next.NextSeq++
	return ev
}

// clone returns a copy of s that shares no slice or pointer with it, so changes to
// the copy never reach s.
func (s State) clone() State {
	next := s
	next.Work = cloneWork(s.Work)
	next.Project = s.Project.clone()
	next.Items = make([]Item, len(s.Items))
	for i := range s.Items {
		next.Items[i] = cloneItem(s.Items[i])
	}
	next.Attempts = make([]Attempt, len(s.Attempts))
	for i := range s.Attempts {
		next.Attempts[i] = cloneAttempt(s.Attempts[i])
	}
	next.Questions = slices.Clone(s.Questions)
	next.Messages = slices.Clone(s.Messages)
	next.Files = slices.Clone(s.Files)
	next.OutFiles = slices.Clone(s.OutFiles)
	next.PeerMessages = slices.Clone(s.PeerMessages)
	next.Conditions = slices.Clone(s.Conditions)
	next.Signals = slices.Clone(s.Signals)
	if s.Hold != nil {
		h := *s.Hold
		next.Hold = &h
	}
	if s.Progress != nil {
		p := *s.Progress
		p.Kinds = slices.Clone(p.Kinds)
		next.Progress = &p
	}
	if s.Status != nil {
		st := *s.Status
		next.Status = &st
	}
	if s.Continuation != nil {
		k := *s.Continuation
		next.Continuation = &k
	}
	if s.Resource != nil {
		r := *s.Resource
		next.Resource = &r
	}
	next.Decisions = slices.Clone(s.Decisions)
	for i := range next.Decisions {
		next.Decisions[i].Roots = slices.Clone(next.Decisions[i].Roots)
	}
	next.BatchMarks = slices.Clone(s.BatchMarks)
	next.Exchanges = slices.Clone(s.Exchanges)
	return next
}

// cloneWork copies the participants of w with their roles, and its role policies.
func cloneWork(w Work) Work {
	if w.Participants != nil {
		participants := make([]Participant, len(w.Participants))
		for i, p := range w.Participants {
			p.Roles = slices.Clone(p.Roles)
			p.RoleGrants = cloneRoleGrants(p.RoleGrants)
			participants[i] = p
		}
		w.Participants = participants
	}
	w.Roles = slices.Clone(w.Roles)
	return w
}

// cloneRoleGrants copies grants and their capability lists without sharing slices.
func cloneRoleGrants(grants []RoleGrant) []RoleGrant {
	if grants == nil {
		return nil
	}
	cloned := make([]RoleGrant, len(grants))
	for i, grant := range grants {
		grant.Capabilities = slices.Clone(grant.Capabilities)
		cloned[i] = grant
	}
	return cloned
}

// cloneItem copies the dependency list of it.
func cloneItem(it Item) Item {
	if it.Return != nil {
		returned := *it.Return
		if returned.OwnerQuote != nil {
			quote := *returned.OwnerQuote
			returned.OwnerQuote = &quote
		}
		it.Return = &returned
	}
	it.DependsOn = slices.Clone(it.DependsOn)
	it.After = slices.Clone(it.After)
	if it.Merge != nil {
		merge := *it.Merge
		merge.Files = slices.Clone(merge.Files)
		it.Merge = &merge
	}
	return it
}

// cloneAttempt copies the result of a, including its evidence.
func cloneAttempt(a Attempt) Attempt {
	if a.Result != nil {
		r := *a.Result
		r.Evidence = slices.Clone(r.Evidence)
		r.Delivery = r.Delivery.clone()
		a.Result = &r
	}
	return a
}

// itemIndex returns the position of the item with the given id, or -1.
func (s State) itemIndex(id string) int {
	for i := range s.Items {
		if s.Items[i].ID == id {
			return i
		}
	}
	return -1
}

// attemptIndex returns the position of the attempt with the given execution
// request, or -1.
func (s State) attemptIndex(executionRequestID string) int {
	for i := range s.Attempts {
		if s.Attempts[i].ExecutionRequestID == executionRequestID {
			return i
		}
	}
	return -1
}

// attemptIndexByID returns the position of the attempt with the given id, or -1.
func (s State) attemptIndexByID(id string) int {
	for i := range s.Attempts {
		if s.Attempts[i].ID == id {
			return i
		}
	}
	return -1
}

// currentAttempt returns the position of the attempt of an item with the given
// generation, or -1.
func (s State) currentAttempt(itemID string, generation int64) int {
	for i := range s.Attempts {
		if s.Attempts[i].ItemID == itemID && s.Attempts[i].Generation == generation {
			return i
		}
	}
	return -1
}

// questionIndex returns the position of the question with the given id, or -1.
func (s State) questionIndex(id string) int {
	for i := range s.Questions {
		if s.Questions[i].ID == id {
			return i
		}
	}
	return -1
}

// conditionIndex returns the position of the condition with the given id, or -1.
func (s State) conditionIndex(id string) int {
	for i := range s.Conditions {
		if s.Conditions[i].ID == id {
			return i
		}
	}
	return -1
}

// assignmentRoot returns the position of the root assignment the item at position ii belongs to: it follows ParentID upward
// (a part, a fix, an obligation taken from a request) and, for a review item, the item under review. An item without
// either link is its own root.
func (s State) assignmentRoot(ii int) int {
	cur := ii
	for range len(s.Items) {
		next := s.Items[cur].ParentID
		if next == "" {
			next = s.Items[cur].ReviewOf
		}
		ni := s.itemIndex(next)
		if next == "" || ni < 0 {
			return cur
		}
		cur = ni
	}
	return cur
}

// isHumanRoot reports whether the item is the root assignment that a message of a person created: no parent, no item
// under review, a source message, and a task. The assignment an answer of the computer opened is none ([isAnswerRoot]).
func isHumanRoot(it Item) bool {
	return isAnswerRoot(it) && it.AuthorID != ComputerAuthorID
}

// latestCondition returns the sequence of the newest condition bound to the root item, or zero when it has none. The
// conditions recorded in the turn of the attempt executionRequestID are left out: that attempt wrote them.
func (s State) latestCondition(rootID, executionRequestID string) int64 {
	var latest int64
	for _, c := range s.Conditions {
		if c.RootItemID == rootID && (c.ExecutionRequestID == "" || c.ExecutionRequestID != executionRequestID) {
			latest = max(latest, c.Seq)
		}
	}
	return latest
}

// isParticipant reports whether id names a participant of the work.
func (s State) isParticipant(id string) bool {
	for _, p := range s.Work.Participants {
		if p.ID == id {
			return true
		}
	}
	return false
}

// messageIndex returns the position of the kept message with the given id, or -1.
func (s State) messageIndex(id string) int {
	for i := range s.Messages {
		if s.Messages[i].ID == id {
			return i
		}
	}
	return -1
}

// messageUsed reports whether a human message id is already kept, as a message of its
// own, as the source of an item or as an answer, so that a message is accepted only once.
func (s State) messageUsed(id string) bool {
	return s.peerIndex(id) >= 0 || s.humanMessageUsed(id)
}

// humanMessageUsed is messageUsed for the messages of people only. A message of a person and a message between
// participants share one namespace of identifiers, so the data layer never mistakes one for the other.
func (s State) humanMessageUsed(id string) bool {
	for i := range s.Messages {
		if s.Messages[i].ID == id {
			return true
		}
	}
	for i := range s.Items {
		if s.Items[i].SourceMessageID == id {
			return true
		}
	}
	for i := range s.Questions {
		if s.Questions[i].AnswerMessageID == id {
			return true
		}
	}
	return false
}

// depsDone reports whether every item the item depends on is done.
func (s State) depsDone(it Item) bool {
	for _, id := range it.DependsOn {
		i := s.itemIndex(id)
		if i < 0 || s.Items[i].State != ItemDone {
			return false
		}
	}
	return true
}

// activeCount returns how many attempts the participant holds, counting a
// stopping item because its attempt may still run until it is confirmed.
func (s State) activeCount(participantID string) int {
	n := 0
	for i := range s.Items {
		it := s.Items[i]
		if it.AssigneeID == participantID && (it.State == ItemRunning || it.State == ItemStopping) {
			n++
		}
	}
	return n
}

// readyFor returns the positions of the ready items assigned to the participant,
// in first in, first out order of AcceptedSeq.
func (s State) readyFor(participantID string) []int {
	var idx []int
	for i := range s.Items {
		if s.Items[i].State == ItemReady && s.Items[i].AssigneeID == participantID {
			idx = append(idx, i)
		}
	}
	// While an owner's follow-up waits for this participant, the item that serves its inbox goes first: the owner's word (an
	// instruction about the work itself, such as taking questions down) must not queue behind an older assignment that keeps
	// waking (D-187 item 5). Otherwise the order of acceptance holds.
	owner := s.ownerFollowupPending(participantID)
	slices.SortStableFunc(idx, func(a, b int) int {
		if sa, sb := owner && s.Items[a].serving(), owner && s.Items[b].serving(); sa != sb {
			if sa {
				return -1
			}
			return 1
		}
		return cmp.Compare(s.Items[a].AcceptedSeq, s.Items[b].AcceptedSeq)
	})
	return idx
}

// disposition decides how a result or a failure report for the attempt at position
// ai is handled. Judge means the attempt is current, Ignore means it is already
// reported or its unit is stopped, and Supersede means the work moved past it.
func (s State) disposition(ai int) threadcore.Disposition {
	att := s.Attempts[ai]
	if att.Result != nil {
		return threadcore.DispositionIgnore
	}
	ii := s.itemIndex(att.ItemID)
	if ii < 0 {
		return threadcore.DispositionIgnore
	}
	it := s.Items[ii]
	if att.Outcome == OutcomeOpen && it.State == ItemRunning && it.Generation == att.Generation && it.AssigneeID == att.ParticipantID {
		return threadcore.DispositionJudge
	}
	if att.Outcome != OutcomeOpen || it.State == ItemStopping || it.State == ItemStopped {
		return threadcore.DispositionIgnore
	}
	return threadcore.DispositionSupersede
}

// stopOrder returns the positions of the item at root and of every item that
// depends on it or is one of its delegated parts, directly or through other items.
// It never climbs from a delegated part to its parent. Traversal does not continue
// through a done item, so a finished part does not spread the stop.
func (s State) stopOrder(root int) []int {
	return s.stopCascade(root, false)
}

// stopCascade can also follow the unstarted sibling parts of an agent-controlled stop.
func (s State) stopCascade(root int, followAfter bool) []int {
	inSet := make([]bool, len(s.Items))
	inSet[root] = true
	order := []int{root}
	for q := 0; q < len(order); q++ {
		cur := s.Items[order[q]]
		if cur.State == ItemDone {
			continue
		}
		for i := range s.Items {
			// The parent depends on its delegated part only to wait for it; a
			// stopped part never stops the parent (Stop releases it instead).
			// A retried fix waits for the end of another fix of its task, not for its result (passSiblingFix).
			it := s.Items[i]
			upward := it.ID == cur.ParentID || it.followsSiblingFix(cur)
			follows := followAfter && it.internalPart() && it.ParentID == cur.ParentID && it.AuthorID == cur.AuthorID &&
				it.Generation == 0 && assignable(it) && slices.Contains(it.After, cur.ID)
			if !inSet[i] && ((slices.Contains(it.DependsOn, cur.ID) && !upward) || it.ParentID == cur.ID || it.ReviewOf == cur.ID || follows) {
				inSet[i] = true
				order = append(order, i)
			}
		}
	}
	return order
}

// assignable reports whether an item may receive a new executor: it has not
// started and is not waiting for anything but its dependencies.
func assignable(it Item) bool {
	return it.State == ItemAccepted || it.State == ItemReady ||
		(it.State == ItemWaiting && it.WaitReason == WaitDependency)
}

// validateWork checks the configuration of a work before it is registered.
func validateWork(w Work) error {
	if w.ID == "" || w.OwnerID == "" || w.RepresentativeID == "" || w.ConfigRevision == "" {
		return fmt.Errorf("%w: work needs an id, an owner, a representative and a config revision", ErrInvalid)
	}
	if w.Limits.MaxParallelPerParticipant < 1 || w.Limits.MaxAttempts < 1 {
		return fmt.Errorf("%w: limits must be at least 1", ErrInvalid)
	}
	if w.Limits.MaxReviewRounds < 0 {
		return fmt.Errorf("%w: the review rounds limit cannot be negative", ErrInvalid)
	}
	if err := validateFlowLimits(w.Limits); err != nil {
		return err
	}
	if len(w.Participants) == 0 {
		return fmt.Errorf("%w: work has no participants", ErrInvalid)
	}
	representative := false
	for i, p := range w.Participants {
		if p.ID == "" || p.AgentID == "" {
			return fmt.Errorf("%w: participant %d needs an id and an agent", ErrInvalid, i)
		}
		if err := validateKind(p); err != nil {
			return err
		}
		if err := validateRoleGrants(p); err != nil {
			return err
		}
		if slices.ContainsFunc(w.Participants[:i], func(other Participant) bool { return other.ID == p.ID }) {
			return fmt.Errorf("%w: participant %q is listed twice", ErrInvalid, p.ID)
		}
		if p.ID == w.RepresentativeID {
			representative = true
		}
	}
	if !representative {
		return fmt.Errorf("%w: representative %q is not a participant", ErrInvalid, w.RepresentativeID)
	}
	if rep, _ := (State{Work: w}).participant(w.RepresentativeID); rep.kind().Service() {
		return fmt.Errorf("%w: the representative %q cannot be a service participant", ErrInvalid, rep.ID)
	}
	if w.LocalCooperatorID != "" {
		if !w.LocalOnly || w.LocalCooperatorID == w.RepresentativeID {
			return fmt.Errorf("%w: a local cooperator needs a local Work and is distinct from its representative", ErrInvalid)
		}
		if _, err := (State{Work: w}).AgentPostParticipant(w.LocalCooperatorID); err != nil {
			return err
		}
		for _, p := range w.Participants {
			if p.kind() == ParticipantCooperator {
				return fmt.Errorf("%w: a local cooperator cannot share the role with the system cooperator", ErrInvalid)
			}
		}
	}
	return validateRoles(w)
}

// validateRoleGrants checks the known per-role grants without treating absent entries as empty grants.
func validateRoleGrants(p Participant) error {
	if len(p.RoleGrants) > len(p.Roles) {
		return fmt.Errorf("%w: participant %q has more role grants than roles", ErrInvalid, p.ID)
	}
	seen := make(map[string]struct{}, len(p.RoleGrants))
	for _, grant := range p.RoleGrants {
		if err := checkRoleKey(grant.Key); err != nil {
			return err
		}
		if !slices.Contains(p.Roles, grant.Key) {
			return fmt.Errorf("%w: participant %q has a grant for unheld role %q", ErrInvalid, p.ID, grant.Key)
		}
		if _, ok := seen[grant.Key]; ok {
			return fmt.Errorf("%w: participant %q has role grant %q twice", ErrInvalid, p.ID, grant.Key)
		}
		seen[grant.Key] = struct{}{}
		switch grant.Workspace {
		case "none", "read", "write":
		default:
			return fmt.Errorf("%w: participant %q has invalid workspace mode %q for role %q", ErrInvalid, p.ID, grant.Workspace, grant.Key)
		}
		if len(grant.Capabilities) > MaxRoleGrantCapabilities {
			return fmt.Errorf("%w: role grant %q of participant %q has more than %d capabilities", ErrInvalid, grant.Key, p.ID, MaxRoleGrantCapabilities)
		}
		for i, capability := range grant.Capabilities {
			if capability == "" || len(capability) > MaxRoleGrantCapabilityBytes || !utf8.ValidString(capability) || strings.ContainsRune(capability, 0) {
				return fmt.Errorf("%w: role grant %q of participant %q has an invalid capability name", ErrInvalid, grant.Key, p.ID)
			}
			if i > 0 && grant.Capabilities[i-1] >= capability {
				return fmt.Errorf("%w: capabilities of role grant %q of participant %q are not sorted and unique", ErrInvalid, grant.Key, p.ID)
			}
		}
	}
	return nil
}

// validateKind checks the kind of a participant against its id and its roles: the service ids belong to the service
// kinds only, a service participant has no role (K95), and an unknown kind is refused.
func validateKind(p Participant) error {
	switch p.kind() {
	case ParticipantMember:
		if p.ID == CooperatorID || p.ID == AmbientID {
			return fmt.Errorf("%w: id %q is reserved for a service participant", ErrInvalid, p.ID)
		}
	case ParticipantCooperator:
		if p.ID != CooperatorID {
			return fmt.Errorf("%w: the cooperator has the id %q, not %q", ErrInvalid, CooperatorID, p.ID)
		}
	case ParticipantAmbient:
		if p.ID != AmbientID {
			return fmt.Errorf("%w: the ambient has the id %q, not %q", ErrInvalid, AmbientID, p.ID)
		}
	default:
		return fmt.Errorf("%w: participant %q has the unknown kind %q", ErrInvalid, p.ID, p.Kind)
	}
	if p.kind().Service() && (len(p.Roles) > 0 || p.DefaultRole != "") {
		return fmt.Errorf("%w: service participant %q has no role", ErrInvalid, p.ID)
	}
	return nil
}

// validateFlowLimits checks the limits of the inbox, the waits, the continue actions and the service participants: none
// is negative and the nearest reconsideration is not after the furthest.
func validateFlowLimits(l Limits) error {
	if l.InboxTurnsPerHour < 0 || l.ContinuesPerItem < 0 || l.ReconsiderMinMs < 0 || l.ReconsiderMaxMs < 0 {
		return fmt.Errorf("%w: the inbox, continue and reconsideration limits cannot be negative", ErrInvalid)
	}
	if l.ProviderDeferralMs < 0 || l.CooperatorTurnsPerHour < 0 || l.NoProgressTurns < 0 || l.AmbientTurnsPerHour < 0 || l.AnswerWindowMs < 0 {
		return fmt.Errorf("%w: the limits of the service participants cannot be negative", ErrInvalid)
	}
	if l.ClaimWaitMs < 0 {
		return fmt.Errorf("%w: the claim wait of a task posted to a role cannot be negative", ErrInvalid)
	}
	if err := CheckSessionLimits(l.SessionBudgetTokens, l.SessionPressurePercent); err != nil {
		return err
	}
	if err := CheckSessionParticipants(l.SessionParticipants); err != nil {
		return err
	}
	lo, hi := l.reconsiderBounds()
	if lo > hi {
		return fmt.Errorf("%w: the nearest reconsideration is after the furthest", ErrInvalid)
	}
	return nil
}

// CheckFlow refuses limits of the inbox, the waits, the continue actions and the service participants that a work does
// not take: a negative one, or a nearest reconsideration after the furthest once the defaults of the domain stand for
// the zero values. A store that writes these limits apart from a registration checks them with it.
func (l Limits) CheckFlow() error {
	return validateFlowLimits(l)
}

// kind returns the kind of the participant, a member when none is set.
func (p Participant) kind() ParticipantKind {
	if p.Kind == "" {
		return ParticipantMember
	}
	return p.Kind
}

// sameConfig reports whether two registrations describe the same work configuration.
func sameConfig(a, b Work) bool {
	return a.ID == b.ID && a.OwnerID == b.OwnerID && a.RepresentativeID == b.RepresentativeID &&
		a.ConfigRevision == b.ConfigRevision && a.LocalOnly == b.LocalOnly && a.LocalCooperatorID == b.LocalCooperatorID &&
		a.Limits.Equal(b.Limits) && ParticipantsEqual(a.Participants, b.Participants) && slices.Equal(a.Roles, b.Roles)
}

// sameRegistrationReplay reports whether a same-revision registration replay is compatible with the saved snapshot.
// Missing grant entries are unknown and do not backfill or erase saved metadata; overlapping known grants must match.
func sameRegistrationReplay(a, b Work) bool {
	if a.ID != b.ID || a.OwnerID != b.OwnerID || a.RepresentativeID != b.RepresentativeID ||
		a.ConfigRevision != b.ConfigRevision || a.LocalOnly != b.LocalOnly || a.LocalCooperatorID != b.LocalCooperatorID || !a.Limits.Equal(b.Limits) || !slices.Equal(a.Roles, b.Roles) ||
		len(a.Participants) != len(b.Participants) {
		return false
	}
	for i, x := range a.Participants {
		y := b.Participants[i]
		if x.ID != y.ID || x.AgentID != y.AgentID || x.kind() != y.kind() || x.DefaultRole != y.DefaultRole ||
			!slices.Equal(x.Roles, y.Roles) || !compatibleKnownRoleGrants(x.RoleGrants, y.RoleGrants) {
			return false
		}
	}
	return true
}

// compatibleKnownRoleGrants reports whether overlapping known grants match; a missing role entry remains unknown.
func compatibleKnownRoleGrants(a, b []RoleGrant) bool {
	known := make(map[string]RoleGrant, len(a))
	for _, grant := range a {
		known[grant.Key] = grant
	}
	for _, other := range b {
		grant, ok := known[other.Key]
		if ok && (grant.Workspace != other.Workspace || !slices.Equal(grant.Capabilities, other.Capabilities)) {
			return false
		}
	}
	return true
}

// ParticipantsEqual reports whether two participant lists hold the same members in the same order, with the
// same agents, kinds, roles and default roles. The inbox cursor is a running position and is not compared.
func ParticipantsEqual(a, b []Participant) bool {
	return slices.EqualFunc(a, b, func(x, y Participant) bool {
		return x.ID == y.ID && x.AgentID == y.AgentID && x.kind() == y.kind() && x.DefaultRole == y.DefaultRole &&
			slices.Equal(x.Roles, y.Roles) && equalRoleGrants(x.RoleGrants, y.RoleGrants)
	})
}

// equalRoleGrants reports whether two known role-grant snapshots are identical, including known-empty capability lists.
func equalRoleGrants(a, b []RoleGrant) bool {
	return slices.EqualFunc(a, b, func(x, y RoleGrant) bool {
		return x.Key == y.Key && x.Workspace == y.Workspace && slices.Equal(x.Capabilities, y.Capabilities)
	})
}

// cooperator returns the id of the cooperator of the work, or an empty string when it has none.
func (s State) cooperator() string {
	if s.Work.LocalCooperatorID != "" {
		return s.Work.LocalCooperatorID
	}
	for _, p := range s.Work.Participants {
		if p.kind() == ParticipantCooperator {
			return p.ID
		}
	}
	return ""
}

// kindOf returns the kind of the participant with the given id; an unknown id has no kind and reports false.
func (s State) kindOf(id string) (ParticipantKind, bool) {
	p, ok := s.participant(id)
	return p.kind(), ok
}

// refuseAmbient refuses a command that names the ambient as its recipient (K99).
func (s State) refuseAmbient(id, what string) error {
	if k, ok := s.kindOf(id); id == AmbientID || (ok && k == ParticipantAmbient) {
		return coded(ErrForbidden, CodeAmbientNotAddressable, "%s names the ambient %q", what, id)
	}
	return nil
}

// MaxReasonBytes is the longest failure reason an item keeps. A reason comes from a
// person or from an executor report; a longer one is cut at a UTF-8 boundary and
// marked, so the item always keeps a reason of bounded size (§4: the task keeps its
// reason).
const MaxReasonBytes = 256

// MaxDependsOn bounds the items one item depends on; a delegation beyond it is refused as invalid. It equals the
// projection bound of the bridge (workbridgev1.MaxDependsOn), so a valid state always projects.
const MaxDependsOn = 256

// boundReason returns r cut to at most MaxReasonBytes bytes at a rune boundary, with
// an ellipsis when it was cut.
func boundReason(r string) string {
	if len(r) <= MaxReasonBytes {
		return r
	}
	const mark = "…"
	cut := MaxReasonBytes - len(mark)
	for cut > 0 && !utf8.RuneStart(r[cut]) {
		cut--
	}
	return r[:cut] + mark
}
