package work

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
)

// Bounds of roles, actions and the data layer of an attempt (IMPL-067 B4, N1 and N3). The package cannot
// import the wire contract, so each constant that the wire also defines equals it, and a test outside the
// package (internal/app/workruntime) asserts the equality.
const (
	// MaxRolesPerParticipant bounds the roles one participant holds; it equals workbridgev1.MaxRolesPerParticipant.
	MaxRolesPerParticipant = 8
	// MaxRoleKeyBytes bounds a role key; it equals workbridgev1.MaxRoleKeyBytes.
	MaxRoleKeyBytes = 64
	// MaxDelegatedParts bounds the child items one delegation creates; it equals workbridgev1.MaxDelegatedParts. It is 16
	// (IMPL-071, D-130): a plan of up to twelve subtasks, its integration and its acceptance in one action.
	MaxDelegatedParts = 16
	// MaxDelegationDepth bounds how deep delegated items nest below a top item; it equals
	// workbridgev1.MaxDelegationDepth.
	MaxDelegationDepth = 4
	// MaxTextBytes bounds a goal, a question, a remark and a result text an action carries; it equals
	// workbridgev1.MaxInstructionBytes, because a goal is sent as the instruction of an attempt.
	MaxTextBytes = 64 << 10
	// MaxEvidenceItems bounds the evidence values of a submitted result; it equals workbridgev1.MaxEvidenceItems.
	MaxEvidenceItems = 64
	// MaxEvidenceBytes bounds one evidence value; it equals workbridgev1.MaxEvidenceBytes.
	MaxEvidenceBytes = 1024
	// MaxContextBytes bounds the data layer an attempt freezes; it equals workbridgev1.MaxContextBytes.
	MaxContextBytes = 64 << 10
	// ContextBudgetBytes is the budget of the data layer the local core assembles (design item 8); the cut is
	// marked in the text.
	ContextBudgetBytes = 48 << 10
	// MaxRawOutputBytes bounds the raw output an attempt keeps when its action output was invalid.
	MaxRawOutputBytes = 16 << 10
)

// validateRoles checks the roles of the participants and the review policy of a registered work: role keys are
// non-empty and bounded, a participant's default role is one of its roles, the review policy names a role that
// another participant holds for every participant that holds the reviewed role, and a reviewing role has no
// review of its own.
func validateRoles(w Work) error {
	specs := make(map[string]RoleSpec, len(w.Roles))
	reviewing := false
	for i, spec := range w.Roles {
		if err := checkRoleKey(spec.Key); err != nil {
			return err
		}
		if _, dup := specs[spec.Key]; dup {
			return fmt.Errorf("%w: role %q is listed twice (position %d)", ErrInvalid, spec.Key, i)
		}
		if spec.ReviewBy != "" {
			if err := checkRoleKey(spec.ReviewBy); err != nil {
				return err
			}
			reviewing = true
		}
		specs[spec.Key] = spec
	}
	if reviewing && w.Limits.MaxReviewRounds < 1 {
		return fmt.Errorf("%w: a review policy needs at least one review round", ErrInvalid)
	}
	for _, spec := range w.Roles {
		if spec.ReviewBy == "" {
			continue
		}
		if specs[spec.ReviewBy].ReviewBy != "" {
			return fmt.Errorf("%w: reviewing role %q has a review of its own", ErrInvalid, spec.ReviewBy)
		}
	}
	for _, spec := range w.Roles {
		if spec.TakeoverBy == "" {
			continue
		}
		if err := checkTakeover(w, spec, specs); err != nil {
			return err
		}
	}
	for _, p := range w.Participants {
		if err := validateParticipantRoles(p); err != nil {
			return err
		}
		for _, r := range p.Roles {
			q := specs[r].ReviewBy
			if q == "" {
				continue
			}
			if !slices.ContainsFunc(w.Participants, func(other Participant) bool {
				return other.ID != p.ID && slices.Contains(other.Roles, q)
			}) {
				return fmt.Errorf("%w: role %q of participant %q needs a reviewer with role %q other than the participant", ErrInvalid, r, p.ID, q)
			}
		}
	}
	return nil
}

// checkTakeover checks the take-over role of spec (IMPL-071, D-138, F2, F5): it is a role key that a member holds, it has a
// reviewing role of its own, it is not a reviewing role of any role, it is not the role itself, and it has no take-over of
// its own, so a take-over never chains.
func checkTakeover(w Work, spec RoleSpec, specs map[string]RoleSpec) error {
	t := spec.TakeoverBy
	if err := checkRoleKey(t); err != nil {
		return err
	}
	switch {
	case t == spec.Key:
		return fmt.Errorf("%w: role %q takes over its own tasks", ErrInvalid, spec.Key)
	case !slices.ContainsFunc(w.Participants, func(p Participant) bool {
		return p.kind() == ParticipantMember && slices.Contains(p.Roles, t)
	}):
		return fmt.Errorf("%w: role %q takes over the tasks of role %q, but no member holds it", ErrInvalid, t, spec.Key)
	case specs[t].ReviewBy == "":
		return fmt.Errorf("%w: role %q takes over the tasks of role %q, but has no reviewing role", ErrInvalid, t, spec.Key)
	case slices.ContainsFunc(w.Roles, func(other RoleSpec) bool { return other.ReviewBy == t }):
		return fmt.Errorf("%w: role %q takes over the tasks of role %q, but is a reviewing role", ErrInvalid, t, spec.Key)
	case specs[t].TakeoverBy != "":
		return fmt.Errorf("%w: role %q takes over the tasks of role %q, but has a take-over of its own", ErrInvalid, t, spec.Key)
	}
	return nil
}

// validateParticipantRoles checks the roles and the default role of one participant.
func validateParticipantRoles(p Participant) error {
	if len(p.Roles) > MaxRolesPerParticipant {
		return fmt.Errorf("%w: participant %q has %d roles, more than %d", ErrInvalid, p.ID, len(p.Roles), MaxRolesPerParticipant)
	}
	if len(p.Roles) == 0 {
		if p.DefaultRole != "" {
			return fmt.Errorf("%w: participant %q has a default role and no roles", ErrInvalid, p.ID)
		}
		return nil
	}
	for i, r := range p.Roles {
		if err := checkRoleKey(r); err != nil {
			return err
		}
		if slices.Contains(p.Roles[:i], r) {
			return fmt.Errorf("%w: participant %q lists role %q twice", ErrInvalid, p.ID, r)
		}
	}
	if !slices.Contains(p.Roles, p.DefaultRole) {
		return fmt.Errorf("%w: the default role of participant %q is not one of its roles", ErrInvalid, p.ID)
	}
	return nil
}

// checkRoleKey refuses an empty, oversized or non-UTF-8 role key.
func checkRoleKey(key string) error {
	if key == "" || len(key) > MaxRoleKeyBytes || !utf8.ValidString(key) || strings.ContainsRune(key, 0) {
		return fmt.Errorf("%w: role key %q is empty, longer than %d bytes or not text", ErrInvalid, key, MaxRoleKeyBytes)
	}
	return nil
}

// participant returns the participant with the given id.
func (s State) participant(id string) (Participant, bool) {
	for _, p := range s.Work.Participants {
		if p.ID == id {
			return p, true
		}
	}
	return Participant{}, false
}

// roleFor resolves the role an item takes when it is assigned to participant id. A selected role must be one of the
// participant's roles. Without one, a participant that holds the item's current role keeps it, and any other
// participant with roles takes its default role. A participant without roles gives the item no role.
func (s State) roleFor(id, selected, current string) (string, error) {
	p, ok := s.participant(id)
	if !ok {
		return "", fmt.Errorf("%w: participant %q", ErrNotFound, id)
	}
	if selected != "" {
		if !slices.Contains(p.Roles, selected) {
			return "", fmt.Errorf("%w: participant %q does not hold role %q", ErrInvalid, id, selected)
		}
		return selected, nil
	}
	if len(p.Roles) == 0 {
		return "", nil
	}
	if current != "" && slices.Contains(p.Roles, current) {
		return current, nil
	}
	return p.DefaultRole, nil
}

// reviewBy returns the role that reviews the results of role, or an empty string.
func (s State) reviewBy(role string) string {
	if role == "" {
		return ""
	}
	for _, spec := range s.Work.Roles {
		if spec.Key == role {
			return spec.ReviewBy
		}
	}
	return ""
}

// reviewRoleOf returns the role that must review the result a review item is about: the review role of the reviewed
// item's role, or an empty string for an item that is not a review item.
func (s State) reviewRoleOf(it Item) string {
	if it.ReviewOf == "" {
		return ""
	}
	xi := s.itemIndex(it.ReviewOf)
	if xi < 0 {
		return ""
	}
	return s.reviewBy(s.Items[xi].Role)
}

// reviewerFor returns the participant that reviews a result of authorID in role, or an empty string when nobody but
// the author holds the role. An author never reviews its own result. A holder that is free comes first, in the order of
// the work, so the reviews of one role spread over its holders instead of piling on the first (D-126: a suitable and free
// participant, or else a suitable one); when no holder is free the first one reviews.
func (s State) reviewerFor(authorID, role string) string {
	first := ""
	for _, p := range s.Work.Participants {
		if p.ID == authorID || !slices.Contains(p.Roles, role) {
			continue
		}
		if s.isFree(p.ID) {
			return p.ID
		}
		if first == "" {
			first = p.ID
		}
	}
	return first
}

// takeoverOf returns the role that takes over a task of role once its review rounds are used up, or an empty string.
func (s State) takeoverOf(role string) string {
	if role == "" {
		return ""
	}
	for _, spec := range s.Work.Roles {
		if spec.Key == role {
			return spec.TakeoverBy
		}
	}
	return ""
}

// takeoverHolder chooses the participant that takes over a rejected task of role (IMPL-071, D-138, F4). It is a member that
// holds the take-over role of role and is none of the excluded participants, the author of the rejected result and the author
// of the verdict. A free one comes first, in the order of the work, as reviewerFor chooses. It returns the take-over role and
// the participant; both are empty when the role has no take-over or no member can take it, and the task then waits for the owner.
func (s State) takeoverHolder(role string, excluded ...string) (takeover, participant string) {
	t := s.takeoverOf(role)
	if t == "" {
		return "", ""
	}
	first := ""
	for _, p := range s.Work.Participants {
		if p.kind() != ParticipantMember || slices.Contains(excluded, p.ID) || !slices.Contains(p.Roles, t) {
			continue
		}
		if s.isFree(p.ID) {
			return t, p.ID
		}
		if first == "" {
			first = p.ID
		}
	}
	if first == "" {
		return "", ""
	}
	return t, first
}

// hasTakeover reports whether the original item with the given id already has a take-over fix, which allows one take-over
// per task: after a rejected take-over the task waits for the owner (D-135).
func (s State) hasTakeover(rootID string) bool {
	return slices.ContainsFunc(s.Items, func(it Item) bool { return it.ParentID == rootID && it.Takeover })
}

// depth returns how many parents the item at position i has.
func (s State) depth(i int) int {
	n := 0
	for cur := s.Items[i]; cur.ParentID != "" && n <= MaxDelegationDepth+1; n++ {
		pi := s.itemIndex(cur.ParentID)
		if pi < 0 {
			break
		}
		cur = s.Items[pi]
	}
	return n
}

// rootIndex returns the position of the original item of the review chain that contains the item at position i: the
// parent of a fix item, and the item itself otherwise.
func (s State) rootIndex(i int) int {
	if s.Items[i].FixOf == "" {
		return i
	}
	if r := s.itemIndex(s.Items[i].ParentID); r >= 0 {
		return r
	}
	return i
}

// fixRounds returns how many fix items the item with the given id has.
func (s State) fixRounds(rootID string) int {
	n := 0
	for i := range s.Items {
		if s.Items[i].ParentID == rootID && s.Items[i].FixOf != "" {
			n++
		}
	}
	return n
}

// ReviewRound returns the number of the round of the review loop that the item with the given id belongs to, counted from 1,
// and 0 for an item that is no part of a loop (and for an unknown id, or a review item whose reviewed item is unknown). The
// k-th fix item of an original item is in round k, as the fix rounds the limit counts; a review item is in the round that
// follows the item it reviews: round 1 when it reviews the original item and round k+1 when it reviews the k-th fix. So the
// review that requests the k-th fix is in round k and the fix it creates is in round k as well.
func (s State) ReviewRound(id string) int {
	i := s.itemIndex(id)
	if i < 0 {
		return 0
	}
	it := s.Items[i]
	switch {
	case it.FixOf != "":
		n := 0
		for j := 0; j <= i; j++ {
			if s.Items[j].ParentID == it.ParentID && s.Items[j].FixOf != "" {
				n++
			}
		}
		return n
	case it.ReviewOf != "":
		xi := s.itemIndex(it.ReviewOf)
		switch {
		case xi < 0:
			return 0
		case s.Items[xi].FixOf != "":
			return s.ReviewRound(it.ReviewOf) + 1
		}
		return 1
	}
	return 0
}

// clipText returns text cut to at most limit bytes at a rune boundary.
func clipText(text string, limit int) (string, bool) {
	if len(text) <= limit {
		return text, false
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut], true
}

// ReasonInvalidActionOutput is the failure reason of an attempt whose run was sent with the action schema and
// answered with output that does not pass the checks of an action (B4 N1). The attempt fails with it through
// FailAttempt, counts against Limits.MaxAttempts and keeps the raw output as history (Attempt.RawOutput).
const ReasonInvalidActionOutput = "invalid_action_output"

// AttemptSnapshot returns the snapshot frozen with the attempt that the execution request identifies, so a resend of the
// execute request builds its body from the snapshot and never from the current configuration of the work (B4 N3).
func (s State) AttemptSnapshot(executionRequestID string) (Snapshot, bool) {
	ai := s.attemptIndex(executionRequestID)
	if ai < 0 {
		return Snapshot{}, false
	}
	snapshot := s.Attempts[ai].Snapshot
	// Older schedules copied neighbour goals into a discoverability section.
	// An unsent attempt recovered after an upgrade may still contain it.
	snapshot.Context = removeLegacyPeerContext(snapshot.Context)
	snapshot.SessionDelta = removeLegacyPeerContext(snapshot.SessionDelta)
	if snapshot.ResumeAfter != "" && s.sessionContainsLegacyPeers(snapshot.SessionKey, ai+1) {
		// The provider's native transcript may also hold this context.
		// Reconstruct from the sanitized full prompt without opening it.
		snapshot.ResumeAfter, snapshot.SessionDelta = "", ""
	}
	return snapshot, true
}

const legacyPeerContextHeading = "## Other works of the owner on this computer (ids for message_work; information only)\n"

func removeLegacyPeerContext(input string) string {
	if rest, ok := strings.CutPrefix(input, legacyPeerContextHeading); ok {
		if end := strings.Index(rest, "\n## "); end >= 0 {
			return rest[end+1:]
		}
		return ""
	}
	before, rest, found := strings.Cut(input, "\n"+legacyPeerContextHeading)
	if found {
		if end := strings.Index(rest, "\n## "); end >= 0 {
			return before + rest[end:]
		}
		return before
	}
	return input
}

func (s State) sessionContainsLegacyPeers(key string, bound int) bool {
	if key == "" {
		return false
	}
	for _, a := range s.Attempts[:bound] {
		if a.Snapshot.SessionKey == key && (strings.Contains(a.Snapshot.Context, legacyPeerContextHeading) ||
			strings.Contains(a.Snapshot.SessionDelta, legacyPeerContextHeading)) {
			return true
		}
	}
	return false
}

// NeedsReview reports whether a result delivered now for the attempt that the execution request identifies creates a
// review item, so the caller of RecordResult, or of Reconcile with a happened finding, must name its identifier in
// ReviewItemID. The attempt is the current one, or the unknown effect an item waits on for the owner's reconciliation.
func (s State) NeedsReview(executionRequestID string) bool {
	ai := s.attemptIndex(executionRequestID)
	if ai < 0 {
		return false
	}
	if s.disposition(ai) != threadcore.DispositionJudge {
		att := s.Attempts[ai]
		ii := s.itemIndex(att.ItemID)
		if ii < 0 || att.Outcome != OutcomeUnknownEffect || s.Items[ii].State != ItemWaiting || s.Items[ii].WaitReason != WaitExecutor || s.Items[ii].Generation != att.Generation {
			return false
		}
	}
	return s.reviewerOfAttempt(s.Attempts[ai]) != ""
}

// DutyTarget returns the first participant, in the order of the work, that holds a role marked for duty, and that
// role (B4 N7): the slot a duty event is addressed to. It reports false when no role is marked or nobody holds it.
func (s State) DutyTarget() (participantID, role string, ok bool) {
	for _, p := range s.Work.Participants {
		for _, r := range p.Roles {
			if slices.ContainsFunc(s.Work.Roles, func(spec RoleSpec) bool { return spec.Key == r && spec.Duty }) {
				return p.ID, r, true
			}
		}
	}
	return "", "", false
}
