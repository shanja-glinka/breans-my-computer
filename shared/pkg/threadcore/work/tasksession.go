package work

import (
	"fmt"
	"slices"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
)

// The session of a task (IMPL-072 A1, D-148): the turns one participant takes on one task go on in one native session of its CLI on the
// owner's computer, instead of each turn starting the task again. The work core names the session and says after which accepted turn it
// may go on; the computer keeps the session itself, with the passport of the turn that last wrote it, and goes on only when everything
// matches, otherwise it starts the turn from the whole Work data as before and says so. Nothing of the native session leaves the computer.
const (
	// sessionKeyPrefix starts the key of the session of a task; the id of the attempt that opened the session follows.
	sessionKeyPrefix = "ts-"
	// titleSinceLastTurn titles the delta a resumed turn reads instead of the whole Work data.
	titleSinceLastTurn = "Work data changed since your last turn on this task (only the sections that changed; the rest is as you read it in that turn)"
)

// Continuation outcomes the computer reports for a turn of a task session.
const (
	// ContinuationResumed: the turn went on in the native session of the task; it read the delta.
	ContinuationResumed = "resumed"
	// ContinuationReconstructed: the turn started from the whole Work data (a new session, or one that could not go on).
	ContinuationReconstructed = "reconstructed"
)

// The budget of the session of a task and its early warning are settings of the work (Limits.SessionBudgetTokens, Limits.SessionPressurePercent;
// IMPL-072 A2, D-148 item 3, the owner's requirement of 17 November). A work that sets none runs with the defaults, the values the core used before
// they became settings; a value is taken only within its bounds.
const (
	// DefaultSessionBudgetTokens bounds the context one session of a task holds when the work sets no budget (A2, R72-01), in tokens: about the usable
	// window of the models the CLIs run, with room left for the turn's own output and handoff.
	DefaultSessionBudgetTokens = 128_000
	// MinSessionBudgetTokens and MaxSessionBudgetTokens bound the budget a work may set.
	MinSessionBudgetTokens = 16_000
	MaxSessionBudgetTokens = 1_000_000

	// DefaultSessionPressurePercent is the share of the budget at which the cooperator is told in advance, once for a session, that the session of a
	// task grows (context_pressure), when the work sets none: the decision to renew it is its own, the core only measures (D-148 item 1).
	DefaultSessionPressurePercent = 70
	// MinSessionPressurePercent and MaxSessionPressurePercent bound the share a work may set.
	MinSessionPressurePercent = 30
	MaxSessionPressurePercent = 95
)

// CheckSessionLimits refuses a budget of the session of a task or a share of its early warning that is set (not zero) and outside its bounds; a value
// is never clamped. Zero is not set and passes: the default applies.
func CheckSessionLimits(budgetTokens int64, pressurePercent int) error {
	if budgetTokens != 0 && (budgetTokens < MinSessionBudgetTokens || budgetTokens > MaxSessionBudgetTokens) {
		return fmt.Errorf("%w: the session budget %d is outside [%d, %d] tokens", ErrInvalid, budgetTokens, MinSessionBudgetTokens, MaxSessionBudgetTokens)
	}
	if pressurePercent != 0 && (pressurePercent < MinSessionPressurePercent || pressurePercent > MaxSessionPressurePercent) {
		return fmt.Errorf("%w: the session warning %d%% is outside [%d, %d]", ErrInvalid, pressurePercent, MinSessionPressurePercent, MaxSessionPressurePercent)
	}
	return nil
}

// MaxSessionParticipants bounds the settings of single participants a work may hold, and MaxSessionParticipantIDBytes the id one names.
const (
	MaxSessionParticipants       = 64
	MaxSessionParticipantIDBytes = 128
)

// CheckSessionParticipants refuses settings of single participants that are not in order: an entry without a participant or with an id longer
// than MaxSessionParticipantIDBytes, an entry that sets nothing, a value outside its bounds (CheckSessionLimits), a participant named twice,
// entries not ordered by the id, or more than MaxSessionParticipants of them. Whether the participant belongs to the work is not judged here:
// an entry of a participant the work no longer has is ignored, not refused.
func CheckSessionParticipants(list []SessionSetting) error {
	if len(list) > MaxSessionParticipants {
		return fmt.Errorf("%w: %d settings of participants, at most %d", ErrInvalid, len(list), MaxSessionParticipants)
	}
	for i, s := range list {
		if s.ParticipantID == "" || len(s.ParticipantID) > MaxSessionParticipantIDBytes {
			return fmt.Errorf("%w: a setting of the session names no participant or a too long id", ErrInvalid)
		}
		if s.BudgetTokens == 0 && s.PressurePercent == 0 {
			return fmt.Errorf("%w: the setting of participant %q sets nothing", ErrInvalid, s.ParticipantID)
		}
		if err := CheckSessionLimits(s.BudgetTokens, s.PressurePercent); err != nil {
			return fmt.Errorf("participant %q: %w", s.ParticipantID, err)
		}
		if i > 0 && list[i-1].ParticipantID >= s.ParticipantID {
			return fmt.Errorf("%w: the settings of participants are not ordered by id or name one twice", ErrInvalid)
		}
	}
	return nil
}

// Where a setting of the session of a task comes from (SessionSettings.BudgetFrom, PressureFrom): the participant, the work or the default.
const (
	SessionFromParticipant = "participant"
	SessionFromWork        = "work"
	SessionFromDefault     = "default"
)

// SessionSettings are the budget of the session of one participant and the share of it at which the cooperator is told, with where each
// comes from.
type SessionSettings struct {
	Budget                   int64
	Pressure                 int
	BudgetFrom, PressureFrom string
}

// SessionFor returns the settings of the session of a task of participantID (its executor): the participant's value, else the work's, else the
// default, each on its own (IMPL-072, D-148 item 3). A stored value outside its bounds, which CheckFlow refuses on every write, is read as none
// rather than trusted.
func (l Limits) SessionFor(participantID string) SessionSettings {
	out := SessionSettings{Budget: l.SessionBudget(), Pressure: l.SessionPressure(), BudgetFrom: SessionFromDefault, PressureFrom: SessionFromDefault}
	if out.Budget == l.SessionBudgetTokens {
		out.BudgetFrom = SessionFromWork
	}
	if out.Pressure == l.SessionPressurePercent {
		out.PressureFrom = SessionFromWork
	}
	if participantID == "" {
		return out
	}
	for _, s := range l.SessionParticipants {
		if s.ParticipantID != participantID {
			continue
		}
		if s.BudgetTokens >= MinSessionBudgetTokens && s.BudgetTokens <= MaxSessionBudgetTokens {
			out.Budget, out.BudgetFrom = s.BudgetTokens, SessionFromParticipant
		}
		if s.PressurePercent >= MinSessionPressurePercent && s.PressurePercent <= MaxSessionPressurePercent {
			out.Pressure, out.PressureFrom = s.PressurePercent, SessionFromParticipant
		}
		break
	}
	return out
}

// SessionBudget returns the budget of the session of a task the limits set, or DefaultSessionBudgetTokens when they set none. A stored value outside
// its bounds, which CheckFlow refuses on every write, is read as none rather than trusted.
func (l Limits) SessionBudget() int64 {
	if l.SessionBudgetTokens >= MinSessionBudgetTokens && l.SessionBudgetTokens <= MaxSessionBudgetTokens {
		return l.SessionBudgetTokens
	}
	return DefaultSessionBudgetTokens
}

// SessionPressure returns the share of the budget, in percent, at which the cooperator is told, or DefaultSessionPressurePercent when the limits set
// none; a stored value outside its bounds is read as none.
func (l Limits) SessionPressure() int {
	if l.SessionPressurePercent >= MinSessionPressurePercent && l.SessionPressurePercent <= MaxSessionPressurePercent {
		return l.SessionPressurePercent
	}
	return DefaultSessionPressurePercent
}

// sessionBytesPerToken turns the bytes the core sent and got into an estimate of tokens.
const sessionBytesPerToken = 4

// The policies of the cooperator for a session of a task of a member that reaches its budget (Work.SessionPolicy).
const (
	// SessionOnLimitRenew opens a new session of the task from the whole Work data and the handoff of the turn before.
	SessionOnLimitRenew = "renew"
	// SessionOnLimitPause pauses the task (WaitContextLimit) until the cooperator decides; it is also what the empty policy does.
	SessionOnLimitPause = "pause"
)

// Why an attempt opened a new session where the session of its task could have gone on (Snapshot.SessionRenewed).
const (
	// SessionRenewedRequested: the cooperator asked for it with renew_session.
	SessionRenewedRequested = "requested"
	// SessionRenewedLimit: the session reached its budget, and the policy renew of the cooperator renewed it.
	SessionRenewedLimit = "limit"
)

// sessionBytes returns the bytes the session key accumulated, as the core counts them: the input of each turn (the whole layer of a first turn or the
// delta of a resumed one, and the goal of its item that Core sends with either as the task) and what each turn left (its result, its raw output and
// its handoff). The CLI reads more than that (its own system prompt,
// the outputs of its tools), which only its measured usage shows (sessionUsage).
func (s State) sessionBytes(key string) int {
	n := 0
	for _, a := range s.Attempts {
		if a.Snapshot.SessionKey == key {
			n += s.turnInputBytes(a) + attemptOutputBytes(a)
		}
	}
	return n
}

// sessionUsage is how large the core holds a session of a task to be: Estimated from the bytes it counted; Measured, the input of the last call of
// the newest turn of the session that reported one, as its CLI measured it (zero when none did); Since, what the session holds beyond that input (the
// answer of that turn, what later turns added and the next input); and Tokens, the larger of Estimated and Measured+Since, compared with the budget.
type sessionUsage struct {
	Tokens, Estimated, Measured, Since int64
	// Budget and Pressure are the budget of the session and the share of it, in percent, at which the cooperator is told: the settings in force
	// for the participant of the session when the usage is read (its own, else the work's, else the default; BudgetFrom and PressureFrom say
	// which), so a change of the settings applies to the next decision about every session.
	Budget, Pressure         int64
	BudgetFrom, PressureFrom string
}

// sessionUsage returns the usage of the session key; extraBytes are bytes the next turn would add (its delta). The CLI measures the input of a call to
// the model, so its figure lacks what the session got after that input (owner's finding P2 of 16 November): the answer of the measured turn, in its
// output tokens as the CLI reported them or else in the bytes of its result, raw output and handoff; the input and the outputs of every later turn of
// the session, in bytes; and the input of the next turn. Measured+Since adds them all. It is an estimate, not a bound: the parts in bytes are counted
// at sessionBytesPerToken, which a text dense in tokens exceeds; and where the CLI reports the output of the whole turn (Claude) rather than of the
// measured call (Codex, IMPL-072 A2), the outputs of the calls before the last, whose answers the measured input already holds, make the sum larger.
func (s State) sessionUsage(key string, extraBytes int) sessionUsage {
	// The session belongs to the participant of its attempts, and its settings are that participant's (IMPL-072, D-148).
	participantID := ""
	for _, a := range slices.Backward(s.Attempts) {
		if a.Snapshot.SessionKey == key {
			participantID = a.ParticipantID
			break
		}
	}
	set := s.Work.Limits.SessionFor(participantID)
	u := sessionUsage{
		Estimated: int64(s.sessionBytes(key)+extraBytes) / sessionBytesPerToken, Budget: set.Budget, Pressure: int64(set.Pressure),
		BudgetFrom: set.BudgetFrom, PressureFrom: set.PressureFrom,
	}
	mi := -1
	for i, a := range slices.Backward(s.Attempts) {
		if a.Snapshot.SessionKey == key && a.ContextTokens > 0 {
			mi = i
			break
		}
	}
	u.Tokens = u.Estimated
	if mi < 0 {
		return u
	}
	measured := s.Attempts[mi]
	u.Measured = measured.ContextTokens
	since := 0
	if measured.OutputTokens > 0 {
		u.Since = measured.OutputTokens
	} else {
		since += attemptOutputBytes(measured)
	}
	for _, a := range s.Attempts[mi+1:] {
		if a.Snapshot.SessionKey == key {
			since += s.turnInputBytes(a) + attemptOutputBytes(a)
		}
	}
	u.Since += int64(since+extraBytes) / sessionBytesPerToken
	u.Tokens = max(u.Tokens, u.Measured+u.Since)
	return u
}

// taskFramingBytes is the heading Core puts between the Work data of a message of a task session and its task ("\n## Your task\n").
const taskFramingBytes = 14

// turnInputBytes is the user input a turn of a session added to it (review of P2, 16 November): the whole layer of a first turn or the delta of a
// resumed one, and the task Core sends after it every time, the goal of the item (workbridge sends it as the instruction). The goal is the item's
// current one; an attempt keeps no copy of the goal it was sent.
func (s State) turnInputBytes(a Attempt) int {
	n := len(a.Snapshot.SessionDelta)
	if a.Snapshot.ResumeAfter == "" {
		n = len(a.Snapshot.Context)
	}
	return n + s.taskBytes(a.ItemID)
}

// taskBytes is the task of a message of the item: its goal and the heading before it.
func (s State) taskBytes(itemID string) int {
	if it, ok := s.Item(itemID); ok {
		return len(it.Goal) + taskFramingBytes
	}
	return taskFramingBytes
}

// attemptOutputBytes is what a turn left in its session as the core holds it: its raw output, its result and its handoff.
func attemptOutputBytes(a Attempt) int {
	n := len(a.RawOutput)
	if a.Result != nil {
		n += len(a.Result.Text)
	}
	if a.Handoff != nil {
		n += handoffSize(*a.Handoff)
	}
	return n
}

// overBudget reports whether the session holds more than its budget.
func (u sessionUsage) overBudget() bool { return u.Tokens > u.Budget }

// pressed reports whether the session reached the share of its budget at which the cooperator is told.
func (u sessionUsage) pressed() bool {
	return u.Tokens*100 >= u.Budget*u.Pressure
}

// detail is the fact a signal about the session carries: the session, its participant, the size against the budget and whether the size was measured
// by the CLI or estimated by the core (a CLI that reported no usage leaves an estimate, and it says so). The settings in force, the budget and the
// share of it at which the cooperator is told, come before the explanation, which a long detail may lose to its bound.
func (u sessionUsage) detail(key, participantID string) string {
	how := "estimated from the bytes the core sent and got; the CLI reported no usage"
	switch {
	case u.Measured > 0 && u.Measured+u.Since >= u.Estimated:
		how = fmt.Sprintf("measured by the CLI at its last call to the model (%d) plus %d for the answer and what came after it (the estimate from bytes is %d)", u.Measured, u.Since, u.Estimated)
	case u.Measured > 0:
		how = fmt.Sprintf("estimated from bytes (the CLI measured %d at its last call to the model, %d with the answer and what came after it)", u.Measured, u.Measured+u.Since)
	}
	return fmt.Sprintf("session %s of participant %s: %d of %d tokens (budget %d %s, warning at %d%% %s), %s", key, participantID,
		u.Tokens, u.Budget, u.Budget, sessionFromWords(u.BudgetFrom), u.Pressure, sessionFromWords(u.PressureFrom), how)
}

// sessionFromWords says in a signal where a setting of the session comes from.
func sessionFromWords(from string) string {
	switch from {
	case SessionFromParticipant:
		return "set for the participant"
	case SessionFromWork:
		return "set for the work"
	}
	return "by default"
}

// ValidContinuation reports whether outcome is one the computer reports.
func ValidContinuation(outcome string) bool {
	return outcome == ContinuationResumed || outcome == ContinuationReconstructed
}

// sessionStart is what [State.sessionFor] decided for the next attempt of a task: the session it runs in, the accepted turn it goes on after and
// the delta it reads, why it renewed a session that could have gone on, or that it holds the task at the budget of its session.
type sessionStart struct {
	key, resumeAfter, delta, renewed string
	hold                             bool
}

// sessionFor chooses the session of the next attempt of the item at position ii for the participant, whose snapshot is snap (A1 steps
// 1–3, 6, 7): the session of the newest attempt of the same item when that attempt was the same participant's, ended as a turn the work
// accepted (continue or wait), and was frozen with the same revision of the sessions (Work.SessionGround: a change of only the memory of a task keeps
// it), role and schema; then the attempt goes on after it and
// reads the delta of the layer. Any other case opens a new session named after the new attempt: a new task, a failed, cancelled or unknown
// turn (its native state is not accepted as memory), another participant, or a changed configuration. A work whose Core did not announce
// the session of a task (Work.TaskSession) has none, and so has an attempt without the action schema.
//
// The cooperator decides about the memory of a task (D-148 items 1, 3): a task it marked with renew_session opens a new session. A session that
// would pass its budget with the delta goes on no further: it opens a new session from the whole Work data and its handoff only under the policy
// renew the cooperator chose in advance, and is otherwise held until the cooperator decides. Engineering Work renews its cooperator's own tasks automatically.
func (s State) sessionFor(ii int, participantID, attemptID string, snap Snapshot) sessionStart {
	if !s.Work.TaskSession || !snap.Schema {
		return sessionStart{}
	}
	itemID := s.Items[ii].ID
	fresh := sessionStart{key: sessionKeyPrefix + attemptID}
	pi := -1
	for i, a := range slices.Backward(s.Attempts) {
		if a.ItemID == itemID {
			pi = i
			break
		}
	}
	if pi < 0 {
		return fresh
	}
	prev := s.Attempts[pi]
	switch {
	case prev.ParticipantID != participantID, prev.Snapshot.SessionKey == "",
		prev.Outcome != OutcomeContinued && prev.Outcome != OutcomeSuspended,
		prev.Snapshot.sessionRevision() != snap.sessionRevision(), prev.Snapshot.Role != snap.Role, prev.Snapshot.SchemaKind != snap.SchemaKind:
		return fresh
	}
	if s.Items[ii].RenewSession {
		fresh.renewed = SessionRenewedRequested
		return fresh
	}
	if s.sessionContainsLegacyPeers(prev.Snapshot.SessionKey, pi+1) {
		return fresh
	}
	delta := layerDelta(prev.Snapshot.Context, snap.Context)
	// The next input is the delta and the task Core sends after it, the goal of the item (review of P2, 16 November).
	if s.sessionUsage(prev.Snapshot.SessionKey, len(delta)+s.taskBytes(itemID)).overBudget() {
		if s.Work.SessionPolicy == SessionOnLimitRenew || s.ownCooperatorTask(s.Items[ii]) {
			fresh.renewed = SessionRenewedLimit
			return fresh
		}
		return sessionStart{hold: true}
	}
	return sessionStart{key: prev.Snapshot.SessionKey, resumeAfter: prev.ExecutionRequestID, delta: delta}
}

// ownCooperatorTask identifies the tasks whose memory is renewed without a coordination turn.
func (s State) ownCooperatorTask(it Item) bool {
	coop := s.cooperator()
	return s.Work.Engineer && coop != "" && it.AssigneeID == coop && it.kind() == ItemKindTask
}

// SessionGround returns the revision the sessions of tasks of the work go on under: SessionRevision, or ConfigRevision while it is empty
// (IMPL-072, D-148).
func (w Work) SessionGround() string {
	if w.SessionRevision != "" {
		return w.SessionRevision
	}
	return w.ConfigRevision
}

// sessionRevision returns the revision the session of the attempt went on under: SessionRevision, or ConfigRevision while it is empty, as an
// attempt frozen before the revision of the sessions existed has it.
func (s Snapshot) sessionRevision() string {
	if s.SessionRevision != "" {
		return s.SessionRevision
	}
	return s.ConfigRevision
}

// SameButMemory reports whether two sets of limits are the same but for the memory of a task (SessionBudgetTokens, SessionPressurePercent,
// SessionParticipants; IMPL-072, D-148): a change of only those keeps the sessions of tasks going on, and the new values apply to the check of
// the budget of the next turn.
// A limit is compared by the value it takes effect with, so a zero that stands for the default equals the default named.
func (l Limits) SameButMemory(o Limits) bool {
	return l.effectiveFlow().Equal(o.effectiveFlow())
}

// effectiveFlow returns the limits without the memory of a task, every limit of the flow at the value it takes effect with.
func (l Limits) effectiveFlow() Limits {
	e := Limits{MaxParallelPerParticipant: l.MaxParallelPerParticipant, MaxAttempts: l.MaxAttempts, MaxReviewRounds: l.MaxReviewRounds}
	e.InboxTurnsPerHour, e.ContinuesPerItem, e.ProviderDeferralMs = l.inboxTurns(), l.continues(), l.providerDeferral()
	e.ReconsiderMinMs, e.ReconsiderMaxMs = l.reconsiderBounds()
	e.CooperatorTurnsPerHour, e.AmbientTurnsPerHour = l.serviceTurns(ParticipantCooperator), l.serviceTurns(ParticipantAmbient)
	e.NoProgressTurns, e.AnswerWindowMs, e.ClaimWaitMs = l.noProgress(), l.answerWindow(), l.claimWait()
	return e
}

// layerDelta returns what a resumed turn reads instead of the whole layer now: the sections of now that the layer before did not have or had
// with other text, whole, and the titles of the sections it no longer has. Sections are the "## " headings the core writes; a text inside a
// section never starts a line with one (neutralize and frame quote it), so the split is the core's own. The same two layers give the same bytes.
func layerDelta(before, now string) string {
	old := layerSections(before)
	var b strings.Builder
	b.WriteString("## " + titleSinceLastTurn + "\n\n")
	changed := 0
	seen := map[string]bool{}
	for _, sec := range layerSectionList(now) {
		seen[sec.title] = true
		if prev, ok := old[sec.title]; ok && prev == sec.body {
			continue
		}
		b.WriteString(sec.text)
		changed++
	}
	var gone []string
	for _, sec := range layerSectionList(before) {
		if !seen[sec.title] {
			gone = append(gone, sec.title)
		}
	}
	if len(gone) > 0 {
		b.WriteString("## No longer in the Work data\n" + strings.Join(gone, "\n") + "\n\n")
	}
	if changed == 0 && len(gone) == 0 {
		b.WriteString("Nothing changed in the Work data since your last turn.\n")
	}
	return strings.TrimRight(b.String(), "\n") + "\n"
}

// layerSection is one "## " section of a data layer: its title, its body and its whole text with the heading.
type layerSection struct {
	title, body, text string
}

// layerSectionList splits a layer into its sections in order; text before the first heading is a section with an empty title.
func layerSectionList(layer string) []layerSection {
	var out []layerSection
	cur := layerSection{}
	var body strings.Builder
	flush := func() {
		if cur.title == "" && body.Len() == 0 {
			return
		}
		cur.body = body.String()
		if cur.title == "" {
			cur.text = cur.body
		} else {
			cur.text = "## " + cur.title + "\n" + cur.body
		}
		out = append(out, cur)
	}
	for line := range strings.SplitAfterSeq(layer, "\n") {
		if title, ok := strings.CutPrefix(line, "## "); ok {
			flush()
			cur, body = layerSection{title: strings.TrimRight(title, "\n")}, strings.Builder{}
			continue
		}
		body.WriteString(line)
	}
	flush()
	return out
}

// layerSections returns the bodies of the sections of a layer by title.
func layerSections(layer string) map[string]string {
	out := map[string]string{}
	for _, sec := range layerSectionList(layer) {
		out[sec.title] = sec.body
	}
	return out
}

// NoteContinuationInput is the report of the computer on how the turn of the attempt ExecutionRequestID began: in the native session of its
// task, or from the whole Work data.
type NoteContinuationInput struct {
	CommandRef         string
	Origin             threadcore.Origin
	ExecutionRequestID string
	Outcome            string
}

// NoteContinuation records how the turn of an attempt began (T01–T03): a fact of the run, kept whether the attempt is still current or not,
// written once. An outcome that is not one the computer reports is ErrInvalid; a second report of the same outcome changes nothing, of
// another one is ErrConflict. An attempt without a session takes none.
func (s State) NoteContinuation(cmd NoteContinuationInput) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	if !ValidContinuation(cmd.Outcome) {
		return s, nil, nil, fmt.Errorf("%w: continuation %q", ErrInvalid, cmd.Outcome)
	}
	ai := s.attemptIndex(cmd.ExecutionRequestID)
	if ai < 0 {
		return s, nil, nil, fmt.Errorf("%w: attempt %q", ErrNotFound, cmd.ExecutionRequestID)
	}
	a := s.Attempts[ai]
	switch {
	case a.Snapshot.SessionKey == "":
		return s, nil, nil, fmt.Errorf("%w: attempt %q has no session of a task", ErrInvalid, cmd.ExecutionRequestID)
	case a.Continuation == cmd.Outcome:
		return s, nil, nil, nil
	case a.Continuation != "":
		return s, nil, nil, fmt.Errorf("%w: attempt %q began as %s", ErrConflict, cmd.ExecutionRequestID, a.Continuation)
	}
	next := s.clone()
	next.Attempts[ai].Continuation = cmd.Outcome
	return next, []Event{newEvent(&next, EventContinuationNoted, a.ItemID, cmd.CommandRef, cmd.Origin)}, nil, nil
}

// NoteSessionUsageInput is the size of the context of the turn of the attempt ExecutionRequestID as its CLI measured it at its last call to the model,
// and the output tokens the CLI reported for the turn (zero when it reported none).
type NoteSessionUsageInput struct {
	CommandRef         string
	Origin             threadcore.Origin
	ExecutionRequestID string
	ContextTokens      int64
	OutputTokens       int64
}

// NoteSessionUsage records the measured size of the context of a turn of a session of a task and the output tokens of the turn (IMPL-072 A2; owner's
// finding P2 of 16 November): facts of the run, kept whether the attempt is still current or not. Nothing is recorded for an attempt without a
// session, a size that is not positive, or the figures already kept, so a report without usage leaves the estimate of the core alone; output tokens
// below zero are kept as none, and the answer is then estimated from its bytes. An unknown attempt is ErrNotFound.
func (s State) NoteSessionUsage(cmd NoteSessionUsageInput) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	ai := s.attemptIndex(cmd.ExecutionRequestID)
	if ai < 0 {
		return s, nil, nil, fmt.Errorf("%w: attempt %q", ErrNotFound, cmd.ExecutionRequestID)
	}
	a := s.Attempts[ai]
	output := max(0, cmd.OutputTokens)
	if a.Snapshot.SessionKey == "" || cmd.ContextTokens <= 0 || a.ContextTokens == cmd.ContextTokens && a.OutputTokens == output {
		return s, nil, nil, nil
	}
	next := s.clone()
	next.Attempts[ai].ContextTokens, next.Attempts[ai].OutputTokens = cmd.ContextTokens, output
	return next, []Event{newEvent(&next, EventSessionUsageNoted, a.ItemID, cmd.CommandRef, cmd.Origin)}, nil, nil
}

// RenewSessionInput is the action renew_session of the cooperator's attempt ExecutionRequestID: the next turn of the task ItemID opens a new session.
type RenewSessionInput struct {
	CommandRef         string
	Origin             threadcore.Origin
	ExecutionRequestID string
	ItemID             string
}

// SetSessionPolicyInput is the action session_policy of the cooperator's attempt ExecutionRequestID: OnLimit is SessionOnLimitRenew or
// SessionOnLimitPause.
type SetSessionPolicyInput struct {
	CommandRef         string
	Origin             threadcore.Origin
	ExecutionRequestID string
	OnLimit            string
}

// sessionActor checks the attempt that takes renew_session or session_policy: a current attempt of the cooperator of a work with sessions of tasks.
func (s State) sessionActor(ref string, origin threadcore.Origin, executionRequestID, action string) error {
	if err := s.begin(ref, origin); err != nil {
		return err
	}
	if !s.Work.Coop || !s.Work.TaskSession {
		return coded(ErrForbidden, CodeSessionUnavailable, "work %q keeps no sessions of tasks", s.Work.ID)
	}
	if executionRequestID == "" {
		return fmt.Errorf("%w: %s needs an attempt", ErrInvalid, action)
	}
	ai := s.attemptIndex(executionRequestID)
	if ai < 0 {
		return fmt.Errorf("%w: attempt %q", ErrNotFound, executionRequestID)
	}
	if err := s.refuseAmbientAction(executionRequestID, action); err != nil {
		return err
	}
	if actor, coop := s.Attempts[ai].ParticipantID, s.cooperator(); coop == "" || actor != coop {
		return fmt.Errorf("%w: only the cooperator takes %s, not %q", ErrForbidden, action, actor)
	}
	if s.disposition(ai) != threadcore.DispositionJudge {
		return fmt.Errorf("%w: attempt %q is not current", ErrInvalidTransition, executionRequestID)
	}
	return nil
}

// RenewSession marks the task ItemID so that its next turn opens a new session from the whole Work data and its handoff (IMPL-072 A2 step 4, D-148
// item 3): the decision of the cooperator about the memory of the task, after context_pressure or context_limit. A task held at the budget of its
// session (WaitContextLimit) becomes ready. The item must be a task of this work that has a session and is not finished, otherwise the action is
// refused with CodeSessionInvalid; a task already marked and not held changes nothing.
func (s State) RenewSession(cmd RenewSessionInput) (State, []Event, []Outgoing, error) {
	if err := s.sessionActor(cmd.CommandRef, cmd.Origin, cmd.ExecutionRequestID, "renew_session"); err != nil {
		return s, nil, nil, err
	}
	ii := s.itemIndex(cmd.ItemID)
	if ii < 0 {
		return s, nil, nil, coded(ErrNotFound, CodeSessionInvalid, "item %q is not an item of this work", cmd.ItemID)
	}
	switch s.Items[ii].State {
	case ItemDone, ItemFailed, ItemStopping, ItemStopped:
		return s, nil, nil, coded(ErrInvalidTransition, CodeSessionInvalid, "item %q is finished", cmd.ItemID)
	}
	if !slices.ContainsFunc(s.Attempts, func(a Attempt) bool { return a.ItemID == cmd.ItemID && a.Snapshot.SessionKey != "" }) {
		return s, nil, nil, coded(ErrInvalidTransition, CodeSessionInvalid, "item %q has no session", cmd.ItemID)
	}
	held := s.Items[ii].State == ItemWaiting && s.Items[ii].WaitReason == WaitContextLimit
	if s.Items[ii].RenewSession && !held {
		return s, nil, nil, nil
	}
	next := s.clone()
	it := &next.Items[ii]
	it.RenewSession = true
	if held {
		it.State, it.WaitReason = ItemReady, ""
	}
	it.Revision++
	return next, []Event{newEvent(&next, EventSessionRenewRequested, it.ID, cmd.CommandRef, cmd.Origin)}, nil, nil
}

// SetSessionPolicy records what the core does when a session of a task of a member reaches its budget while the cooperator is not there to decide
// (A2 step 6, D-148 item 3): SessionOnLimitRenew opens a new session from the whole Work data and the handoff, SessionOnLimitPause holds the task.
// Choosing renew also lets go the tasks held at the budget now, each with a new session. Another policy is refused with CodeSessionInvalid; the
// policy in force changes nothing.
func (s State) SetSessionPolicy(cmd SetSessionPolicyInput) (State, []Event, []Outgoing, error) {
	if err := s.sessionActor(cmd.CommandRef, cmd.Origin, cmd.ExecutionRequestID, "session_policy"); err != nil {
		return s, nil, nil, err
	}
	if cmd.OnLimit != SessionOnLimitRenew && cmd.OnLimit != SessionOnLimitPause {
		return s, nil, nil, coded(ErrInvalid, CodeSessionInvalid, "policy %q is neither renew nor pause", cmd.OnLimit)
	}
	if s.Work.SessionPolicy == cmd.OnLimit {
		return s, nil, nil, nil
	}
	next := s.clone()
	next.Work.SessionPolicy = cmd.OnLimit
	evs := []Event{newEvent(&next, EventSessionPolicySet, "", cmd.CommandRef, cmd.Origin)}
	if cmd.OnLimit == SessionOnLimitRenew {
		for i := range next.Items {
			it := &next.Items[i]
			if it.State == ItemWaiting && it.WaitReason == WaitContextLimit {
				it.State, it.WaitReason, it.RenewSession = ItemReady, "", true
				it.Revision++
				evs = append(evs, newEvent(&next, EventSessionRenewRequested, it.ID, cmd.CommandRef, cmd.Origin))
			}
		}
	}
	return next, evs, nil, nil
}
