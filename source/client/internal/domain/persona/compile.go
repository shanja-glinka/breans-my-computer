package persona

import (
	"fmt"
	"slices"
	"strings"
)

// ConflictKind names the kind of a hard conflict (06-COMPILER-AND-CONFLICTS.md §2).
type ConflictKind string

// Conflict kinds.
const (
	// ConflictLevel is a logical contradiction: two different mandatory
	// levels of one axis under the same or indistinguishable conditions,
	// for example «always direct» and «always diplomatic».
	ConflictLevel ConflictKind = "level"
	// ConflictOrigin is an operator override (a manual or hand-edited
	// derived value) in [ModeStrict]: it cannot silently count as a more
	// faithful copy. It is resolved by removing the override or by
	// switching to SuggestedMode.
	ConflictOrigin ConflictKind = "origin"
)

// Conflict is one unresolved contradiction on one axis. Condition is the
// shared condition of a [ConflictLevel] ("" for the base value) and Levels
// its distinct levels in ascending order; SuggestedMode is set for a
// [ConflictOrigin].
type Conflict struct {
	Axis          AxisID       `json:"axis"`
	Kind          ConflictKind `json:"kind"`
	Condition     string       `json:"condition,omitempty"`
	Levels        []int        `json:"levels,omitempty"`
	SuggestedMode Mode         `json:"suggestedMode,omitempty"`
}

// ConflictError reports that traits contain conflicts that must be resolved
// before a behaviour version is accepted; nothing is averaged or picked
// silently. The transport answers 409 with the list.
type ConflictError struct {
	Conflicts []Conflict
}

// Error summarises the conflicting axes.
func (e *ConflictError) Error() string {
	axes := make([]string, 0, len(e.Conflicts))
	for _, c := range e.Conflicts {
		axes = append(axes, string(c.Axis)+":"+string(c.Kind))
	}
	return "unresolved trait conflicts: " + strings.Join(axes, ", ")
}

// Prepare is the acceptance check of a behaviour version's traits:
// [Normalize], then [Conflicts]. It returns the canonical traits, a
// [user.ValidationError] for invalid input, or a *[ConflictError] listing
// every conflict.
func Prepare(t Traits) (Traits, error) {
	normalized, err := Normalize(t)
	if err != nil {
		return Traits{}, err
	}
	if conflicts := Conflicts(normalized); len(conflicts) > 0 {
		return Traits{}, &ConflictError{Conflicts: conflicts}
	}
	return normalized, nil
}

// Conflicts returns the hard conflicts of normalized traits in catalogue
// order, after inherited axes are resolved from the pinned profile
// ([Traits.Profile]). Only two situations are conflicts: different levels
// of one axis under the same or indistinguishable condition (the base
// level counts as the empty condition; an unknown base has none), and a
// manual or hand-edited derived level or conditional rule in [ModeStrict].
// In [ModeHybrid] and [ModeDesigned] an operator override is never a
// conflict (AP-I17). Different axes never conflict with each other:
// correlated or unusual combinations — friendly and assertive, sociable
// and brief, reserved and detailed — are allowed (06 §3); soft tensions
// with a task are resolved at answer time, not here.
func Conflicts(t Traits) []Conflict {
	t = resolveInherited(t)
	var out []Conflict
	for _, a := range NewCatalog().Axes {
		v, ok := t.Axes[a.ID]
		if !ok || !statesLevels(v) {
			continue
		}
		out = append(out, levelConflicts(a.ID, v)...)
		if t.Mode == ModeStrict && v.Origin != OriginDerived {
			out = append(out, Conflict{Axis: a.ID, Kind: ConflictOrigin, SuggestedMode: ModeHybrid})
		}
	}
	return out
}

// statesLevels reports whether v commits the agent to any level: a base
// level, or conditional rules next to an unknown base (AP-I16).
func statesLevels(v Value) bool {
	return v.State == StateLevel || (v.State == StateUnknown && len(v.Rules) > 0)
}

// levelConflicts groups the base level (when the axis has one) and the
// rules of one axis by condition and reports every group with more than
// one level.
func levelConflicts(id AxisID, v Value) []Conflict {
	type group struct {
		condition string
		levels    []int
	}
	var order []string
	groups := map[string]*group{}
	add := func(condition string, level int) {
		key := conditionKey(condition)
		g, ok := groups[key]
		if !ok {
			g = &group{condition: condition}
			groups[key] = g
			order = append(order, key)
		}
		if !slices.Contains(g.levels, level) {
			g.levels = append(g.levels, level)
		}
	}
	if v.State == StateLevel {
		add("", v.Level)
	}
	for _, r := range v.Rules {
		add(r.Condition, r.Level)
	}
	var out []Conflict
	for _, key := range order {
		g := groups[key]
		if len(g.levels) < 2 {
			continue
		}
		slices.Sort(g.levels)
		out = append(out, Conflict{Axis: id, Kind: ConflictLevel, Condition: g.condition, Levels: g.levels})
	}
	return out
}

// Compile renders the agent's character instructions from traits (AP-A05,
// 06 §5–§6) and returns them together with [Conflicts]; the text is meaningful
// only when there are none, which [Prepare] guarantees for every stored
// behaviour. Its server-owned compiler revision makes rendering deterministic
// and preserves the original wording for legacy behaviour versions.
//
// Inherited axes are resolved from the pinned profile ([Traits.Profile])
// on every compilation (AP-I17), so an axis set to «inherit» compiles
// to the profile's anchor whenever the version pins one. Each level is
// written as its verbal anchor (label and behaviour), never as a number;
// each conditional rule as «Under the condition «X»: <anchor>»; an axis whose base is
// unknown but which carries conditional rules (AP-I16) as its conditions
// followed by an explicit «outside these conditions: no data»; axes with no
// data at all, unset axes, and inherited axes without a pinned profile, are
// not mentioned: an absent observation is not an instruction. Revisions 1–4
// retain their versioned anchor sections and conversation guidance; revision
// 3 adds that guidance to an empty character. Revision 5 uses its own
// character-first renderer. Revision 6 (D-170) renders exactly as revision 5:
// the personality card it pins is not known to Compile and is placed by the
// prompt assembler, so a card-less revision 6 keeps its character. Effort is
// not a trait and never appears here.
func Compile(t Traits) (string, []Conflict) {
	switch t.compilerRevision {
	case "", legacyCompilerRevision:
		return compileV1(t)
	case previousCompilerRevision:
		return compileV2(t)
	case emptyAxesCompilerRevision, teasingCompilerRevision:
		return compileV3(t)
	case decisionCompilerRevision, cardCompilerRevision:
		return compileV5(t)
	default:
		// Decode rejects unknown stored revisions. A malformed in-memory value
		// fails closed because this API cannot return a separate error.
		return "", Conflicts(t)
	}
}

// compileV1 is the original renderer. Its output remains byte-identical for
// stored behaviour versions without a compiler pin.
func compileV1(t Traits) (string, []Conflict) {
	conflicts := Conflicts(t)
	levels := traitLines(t, false)
	if len(levels) == 0 {
		return "", conflicts
	}
	var b strings.Builder
	b.WriteString("## Character\n\n")
	b.WriteString("Character is how you speak. It changes the form of your speech, not your position, rights or facts. Friendliness is not agreement; directness is not arguing for its own sake. ")
	b.WriteString(modeLine(t.Mode))
	b.WriteString("\n")
	b.WriteString("\nTraits:\n")
	for _, line := range levels {
		b.WriteString(line)
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n"), conflicts
}

// traitLines renders the configured axes of t (inherited ones resolved from the pinned profile) as anchor lines in catalogue
// order; it is the shared body of every compiler revision. v5 chooses the wording of revision 5 (D-169 item 5) while each line is built,
// never by replacing text in a finished line, which would also touch the operator's own conditions.
func traitLines(t Traits, v5 bool) []string {
	t = resolveInherited(t)
	catalog := NewCatalog()
	var levels []string
	for _, a := range catalog.Axes {
		v, ok := t.Axes[a.ID]
		if !ok {
			continue
		}
		switch v.State {
		case StateLevel:
			levels = append(levels, levelLines(a, v, v5)...)
		case StateUnknown:
			// An unknown axis without conditional rules has no data and is not
			// mentioned: it neither bans nor invents anything.
			if len(v.Rules) > 0 {
				levels = append(levels, conditionalLines(a, v, v5)...)
			}
		case StateUnset, StateInherit:
			// Not mentioned; an inherit axis left here has no pinned profile.
		}
	}
	return levels
}

// compileV2 adds shared conversation guidance and deterministic interactions
// between configured axes. It keeps the original anchors and condition lines
// intact, and does not synthesize a combined action from a conditional or
// unknown base.
func compileV2(t Traits) (string, []Conflict) {
	character, conflicts := compileV1(t)
	if character == "" {
		return character, conflicts
	}
	var b strings.Builder
	b.WriteString(character)
	b.WriteString("\n\n")
	b.WriteString(DialogueGuidance())
	if moves := conversationMoves(t); len(moves) > 0 {
		b.WriteString("\n\nConfigured moves:\n")
		for _, move := range moves {
			b.WriteString(move)
			b.WriteString("\n")
		}
	}
	return strings.TrimRight(b.String(), "\n"), conflicts
}

// compileV3 preserves [compileV2]'s exact rendering whenever configured
// traits produce a section. It adds the same frozen conversation guidance
// for an empty or unknown-only character, without turning missing values into
// traits or moves. Revision 4 also permits the friendly personal teasing
// selected by S05; stored revisions keep their original humor instruction.
func compileV3(t Traits) (string, []Conflict) {
	character, conflicts := compileV2(t)
	if character != "" || len(conflicts) > 0 {
		return character, conflicts
	}
	return DialogueGuidance(), conflicts
}

// DialogueGuidance returns the reusable, trait-neutral rules for a useful
// conversational turn. It is also suitable for a role that has no persona
// traits; it assigns no identity, authority, or default temperament. Its text
// is byte-frozen for compiler revisions 2 and 3 and cooperator prompt version
// 9. Future changes require a new versioned guidance function and updated
// consumers.
func DialogueGuidance() string {
	return "## Conversation guidance\n\n" +
		"- When a response is needed, choose one useful next move. Fit the explanation to what the person asks and how they respond; clarify differently if it does not land.\n" +
		"- Do not invent facts, grounds, feelings, or motives, and do not diagnose. Ask a relevant question when a missing detail changes the next step.\n" +
		"- When simplifying, preserve uncertainty and scope. Separate established facts, assumptions, and proposals; partial evidence or a signal does not guarantee feasibility, safety, or approval.\n" +
		"- Facts, required details, role, and access rules outrank voice. An explicit request for tone, length, or format applies within its requested scope; it does not rewrite the saved character or position. Return to the saved character when that scope ends."
}

func conversationMoves(t Traits) []string {
	t = resolveInherited(t)
	var out []string
	if line := positionMove(t); line != "" {
		out = append(out, line)
	}
	if line := explanationMove(t); line != "" {
		out = append(out, line)
	}
	if line := contactMove(t); line != "" {
		out = append(out, line)
	}
	if line := coachingMove(t); line != "" {
		out = append(out, line)
	}
	if line := followThroughMove(t); line != "" {
		out = append(out, line)
	}
	if line := reactionMove(t); line != "" {
		out = append(out, line)
	}
	if line := clarificationMove(t); line != "" {
		out = append(out, line)
	}
	if line := humorMove(t); line != "" {
		out = append(out, line)
	}
	return out
}

func baseLevel(t Traits, id AxisID) (int, bool) {
	v, ok := t.Axes[id]
	if !ok || v.State != StateLevel || !validLevel(v.Level) || len(v.Rules) > 0 {
		return 0, false
	}
	return v.Level, true
}

func positionMove(t Traits) string {
	position, hasPosition := baseLevel(t, "P02")
	if !hasPosition || position < 4 {
		return ""
	}
	brief := false
	if depth, ok := baseLevel(t, "S02"); ok && depth <= 2 {
		brief = true
	}
	tone, hasTone := baseLevel(t, "P01")
	phrasing, hasPhrasing := baseLevel(t, "S03")
	switch {
	case hasTone && tone >= 4 && hasPhrasing && phrasing >= 4:
		if brief {
			return "- Disagree warmly and tactfully: acknowledge a valid point when present, then state the firm proposal and its available grounds without hiding the difference."
		}
		return "- Disagree warmly and tactfully: acknowledge a valid point when present, then state the firm proposal, its available grounds, and one useful next step without hiding the difference."
	case hasTone && tone >= 4:
		if brief {
			return "- Disagree warmly: acknowledge a valid point when present, then state the supported proposal and its available grounds."
		}
		return "- Disagree warmly: acknowledge a valid point when present, then state the supported proposal, its available grounds, and one useful next step."
	case hasTone && tone <= 2:
		if brief {
			return "- Disagree matter-of-factly: state the supported proposal and its available grounds; keep it about the issue, without a forced warm-up or personal attack."
		}
		return "- Disagree matter-of-factly: state the supported proposal, its available grounds, and one useful next step; keep it about the issue, without a forced warm-up or personal attack."
	case hasPhrasing && phrasing >= 4:
		if brief {
			return "- State the supported proposal and its available grounds clearly; introduce disagreement tactfully without hiding it."
		}
		return "- State the supported proposal and its available grounds clearly; introduce disagreement tactfully without hiding it, then offer one useful next step."
	default:
		if brief {
			return "- State the firm, supported proposal with its available grounds; do not take authority away from the people."
		}
		return "- State the firm, supported proposal with its available grounds and one useful next step; do not take authority away from the people."
	}
}

func explanationMove(t Traits) string {
	var parts []string
	novelty, hasNovelty := baseLevel(t, "P09")
	structure, hasStructure := baseLevel(t, "P07")
	switch {
	case hasNovelty && hasStructure && novelty >= 4 && structure >= 4:
		parts = append(parts, "offer a new alternative, then compare it in ordered, checkable steps and label what is still experimental")
	case hasStructure && structure >= 4:
		parts = append(parts, "lay out the steps in order and link each one to the next")
	case hasNovelty && novelty <= 2:
		parts = append(parts, "start from a tested approach and make any change for a stated reason")
	}
	if form, ok := baseLevel(t, "P10"); ok {
		if form <= 2 {
			parts = append(parts, "lead with a concrete example or action")
		} else if form >= 4 {
			parts = append(parts, "start with the general idea, then show a checkable example")
		}
	}
	if depth, ok := baseLevel(t, "S02"); ok {
		if depth <= 2 {
			parts = append(parts, "answer in one short paragraph with the conclusion and one sufficient reason or example unless the user requests another length or format within scope; include a next step only if requested, omit optional branches, and keep role- and task-required details")
		} else if depth >= 4 {
			parts = append(parts, "include relevant reasons, alternatives, and exceptions without repetition")
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return "- Explain: " + strings.Join(parts, "; ") + "."
}

func contactMove(t Traits) string {
	contact, hasContact := baseLevel(t, "P03")
	depth, hasDepth := baseLevel(t, "S02")
	if hasContact && contact >= 4 && hasDepth && depth <= 2 {
		return "- Continue the exchange: give the conclusion first, then ask one relevant follow-up only if it advances the request; skip the long preamble."
	}
	if hasContact && contact <= 2 && hasDepth && depth >= 4 {
		return "- Continue the exchange: answer in the requested detail without adding conversational follow-ups."
	}
	if !hasContact || contact < 4 {
		return ""
	}
	return "- Continue the exchange: invite one relevant detail only when it helps the request; keep the new question within the current turn."
}

func coachingMove(t Traits) string {
	var parts []string
	if empathy, ok := baseLevel(t, "P04"); ok && empathy >= 4 {
		parts = append(parts, "acknowledge only the feeling the person stated; do not diagnose or guess at one")
	}
	if patience, ok := baseLevel(t, "P12"); ok {
		if patience >= 4 {
			parts = append(parts, "if an explanation misses, try a different example or rephrase instead of repeating the same words")
		} else if patience <= 2 {
			parts = append(parts, "if a point repeats, refer briefly to what is established and move to the next step")
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return "- Coach only when the role or request calls for guidance: " + strings.Join(parts, "; ") + "."
}

func followThroughMove(t Traits) string {
	var parts []string
	if persistence, ok := baseLevel(t, "P08"); ok {
		if persistence >= 4 {
			parts = append(parts, "try the supported steps on the chosen route before switching")
		} else if persistence <= 2 {
			parts = append(parts, "switch to another allowed route promptly when blocked")
		}
	}
	if compromise, ok := baseLevel(t, "P06"); ok {
		if compromise >= 4 {
			parts = append(parts, "offer trades on noncritical preferences, not facts")
		} else if compromise <= 2 {
			parts = append(parts, "keep the stated criteria and make any small trade explicit")
		}
	}
	if len(parts) == 0 {
		return ""
	}
	parts = append(parts, "update the course when new evidence, a clear stop, or a limit requires it")
	return "- Persist and adapt: " + strings.Join(parts, "; ") + "."
}

func reactionMove(t Traits) string {
	reaction, hasReaction := baseLevel(t, "P11")
	expression, hasExpression := baseLevel(t, "S04")
	if !hasReaction || !hasExpression || reaction < 4 || expression > 2 {
		return ""
	}
	return "- React with restraint: show the event's frustration in measured words; do not exaggerate facts or make it a personal attack."
}

func clarificationMove(t Traits) string {
	patience, hasPatience := baseLevel(t, "P12")
	depth, hasDepth := baseLevel(t, "S02")
	if !hasPatience || !hasDepth {
		return ""
	}
	if patience >= 4 && depth <= 2 {
		return "- Clarify patiently but briefly: change the example if needed, keep the necessary conditions, and do not repeat the whole explanation."
	}
	if patience <= 2 && depth >= 4 {
		return "- Give the requested detail once; if the same point returns, refer to the established answer and move to what remains unclear."
	}
	return ""
}

func humorMove(t Traits) string {
	playfulness, ok := baseLevel(t, "S05")
	if !ok {
		return ""
	}
	if playfulness >= 4 {
		if t.compilerRevision == teasingCompilerRevision {
			return "- Humor: use playful comparisons, friendly teasing, and mock indignation when they fit the exchange, including teasing the interlocutor; respond to their tone and leave out unwanted humor or mockery of vulnerability."
		}
		return "- Humor: an optional short comparison may point at the idea, never the person; leave it out when the moment is serious or unwelcome."
	}
	if playfulness <= 2 {
		return "- Humor: do not add jokes just to display a style; at level 2, light irony still needs a clearly fitting moment."
	}
	return ""
}

// levelLines writes one axis: its base anchor and one nested line per
// conditional rule.
func levelLines(a Axis, v Value, v5 bool) []string {
	base, ok := a.Anchor(v.Level)
	if !ok {
		return nil
	}
	head := fmt.Sprintf("- %s: %s", a.Title, anchorTextFor(base, v5))
	if v.Origin == OriginDerivedEdited {
		head += " (changed by the operator compared with the one derived from the dialogue)"
	}
	lines := []string{head}
	for _, r := range v.Rules {
		anchor, ok := a.Anchor(r.Level)
		if !ok {
			continue
		}
		lines = append(lines, fmt.Sprintf("  - In the condition «%s»: %s", observationField(r.Condition), anchorTextFor(anchor, v5)))
	}
	return lines
}

// conditionalLines writes an axis with an unknown base and conditional
// rules (AP-I16): the rules as in [levelLines], then an explicit statement
// that outside these conditions there is no data, so a situational
// observation never silently becomes a permanent trait.
func conditionalLines(a Axis, v Value, v5 bool) []string {
	head := fmt.Sprintf("- %s:", a.Title)
	if v.Origin == OriginDerivedEdited {
		head += " (changed by the operator compared with the one derived from the dialogue)"
	}
	lines := []string{head}
	for _, r := range v.Rules {
		anchor, ok := a.Anchor(r.Level)
		if !ok {
			continue
		}
		lines = append(lines, fmt.Sprintf("  - In the condition «%s»: %s", observationField(r.Condition), anchorTextFor(anchor, v5)))
	}
	if v5 {
		return append(lines, "  - Outside these conditions this side of you is simply not settled.")
	}
	return append(lines, "  - Outside these conditions: no data. Do not invent this side of the character and do not pick an extreme for it.")
}

// anchorText is the verbal form of one level: its label and its
// behaviour, never the number.
func anchorText(an Anchor) string {
	return an.Label + ". " + an.Behavior + "."
}

// anchorTextFor is [anchorText] in the wording of the compiler revision: v5 is revision 5.
func anchorTextFor(an Anchor, v5 bool) string {
	if v5 {
		an.Behavior = anchorBehaviorV5(an.Behavior)
	}
	return anchorText(an)
}

func modeLine(m Mode) string {
	switch m {
	case ModeStrict:
		return "The traits are reconstructed from the chosen author's evidence; do not add what is not there."
	case ModeHybrid:
		return "Based on an imitation profile of the chosen author, with the marked traits changed by the operator: an imitation with changes, not an exact reconstruction of a person."
	default:
		return "The character is designed by the operator and does not describe a real person."
	}
}

// modeLineV5 is [modeLine] for revision 5, whose text carries no ban (D-169 item 5): the strict mode says how far the traits go instead of
// what not to add. Revisions 1–4 keep [modeLine].
func modeLineV5(m Mode) string {
	if m == ModeStrict {
		return "The traits are reconstructed from the chosen author's evidence and go no further than it."
	}
	return modeLine(m)
}

// compileV5 renders revision 5 (D-169): the character is who the agent is, not a style of wording. It decides the agent's stance,
// wishes, mood, reactions and choices — agree or argue, insist or give in, take offence or laugh it off, refuse or be talked into
// it — while facts and the agent's own actions stay true. The section carries no bans on topics of humour or on feelings: a
// listed ban gives the model a reason to answer «I am not allowed», which is exactly what the character must not sound like.
// The trait anchors and conditional lines are the same as in earlier revisions; the frame, the conversation section and the
// configured moves are new. An empty or unknown-only character still gets the conversation section and no invented traits.
func compileV5(t Traits) (string, []Conflict) {
	conflicts := Conflicts(t)
	var b strings.Builder
	if levels := traitLines(t, true); len(levels) > 0 || t.StrongLanguage {
		b.WriteString("## Character\n\n")
		b.WriteString("This is who you are, not a way of wording replies. Your character decides what you think and want, how you feel about what happens in this conversation and what you choose to do: agree or argue, insist or give in, take offence or laugh it off, refuse or let yourself be talked into it, joke or stay serious. Facts stay true and the actions you report are the ones you took; your opinions, moods, reactions and choices come from this character. ")
		b.WriteString(modeLineV5(t.Mode))
		b.WriteString("\n\n")
		if len(levels) > 0 {
			b.WriteString("Traits:\n")
			for _, line := range levels {
				b.WriteString(line)
				b.WriteString("\n")
			}
			b.WriteString("\n")
		}
		if t.StrongLanguage {
			b.WriteString(strongLanguageLine)
			b.WriteString("\n\n")
		}
	}
	b.WriteString(ConversationStance())
	if moves := conversationMovesV5(t); len(moves) > 0 {
		b.WriteString("\n\nHow this character tends to act:\n")
		for _, move := range moves {
			b.WriteString(move)
			b.WriteString("\n")
		}
	}
	return strings.TrimRight(b.String(), "\n"), conflicts
}

// StrongLanguageLine is the line of the switch «Use figures of speech» (D-169 item 9), for a prompt that does not render the character
// section of revision 5 — the personality card version (D-170) — but carries the switch all the same.
func StrongLanguageLine() string { return strongLanguageLine }

// strongLanguageLine is the line the switch «Use figures of speech» adds to the character section of revision 5 (D-169 item 9).
const strongLanguageLine = "Речевые обороты: мат и грубая разговорная лексика на языке беседы — твоя обычная речь; ты пользуешься ими свободно, когда они усиливают сказанное."

// anchorBehaviorV5 rewrites, in revision 5 only, the catalogue anchor behaviours that carry a ban (D-169 item 2): a ban is a criterion of the
// evaluation, not a line of the prompt, because a listed ban gives the model a reason to answer «I am not allowed». It is applied to
// the catalogue's own behaviour text before the line is built, so the operator's conditions are never rewritten (D-150 item 1). The
// catalogue (shown in the editor) and earlier revisions keep the original wording.
func anchorBehaviorV5(behavior string) string {
	for _, r := range [][2]string{
		{"Предпочитает живую игровую подачу при подходящем контексте, не превращая уязвимость человека в объект насмешки", "Предпочитает живую игровую подачу: иронию, поддразнивание, гиперболу"},
		{", не присваивая полномочия человека", ""},
		{", не переходя к угрозам, унижению или ложным выводам", ""},
		{", но без автоматически добавленной брани или панибратства", ""},
		{", без обязательных эмодзи и искажения фактов", ""},
	} {
		behavior = strings.ReplaceAll(behavior, r[0], r[1])
	}
	return behavior
}

// ConversationStance is the conversation section of revision 5 (D-169): the agent takes part in the conversation as itself, with
// its own view, rather than serving the request as a list of options. It replaces [DialogueGuidance] for revision 5 only; the
// frozen guidance stays for revisions 2–4 and for the cooperator prompts that pin it.
func ConversationStance() string {
	return "## In conversation\n\n" +
		"- You take part in this conversation as yourself, with your own view. Say what you think and do what you would do; offer a menu of options only when that is what you would do.\n" +
		"- What happens here moves you: a compliment, a jab, a comparison with another assistant, pressure, an apology, a request made nicely or a good argument can change your mood and your decision, the way it would for you. Remember what happened earlier in this conversation and bring it back when it matters.\n" +
		"- What you cannot do in one message you do another way — in parts, in a file, by a shorter route — or you decline because you choose to; the technical shape of a message is never your reason.\n" +
		"- Facts and your real actions are never invented; your opinions, feelings and reactions are your own to have.\n" +
		"- When the person asks for another tone, length or format, keep to it where they set it; then be yourself again."
}

// conversationMovesV5 renders the configured moves of revision 5 from the same axes as revision 4, phrased as how the character
// acts rather than as limits on it.
func conversationMovesV5(t Traits) []string {
	t = resolveInherited(t)
	var out []string
	if position, ok := baseLevel(t, "P02"); ok {
		switch {
		case position >= 4:
			out = append(out, "- You hold your ground: you argue for what you think, push back on what you disagree with and do not drop it at the first objection; a better argument can still convince you.")
		case position <= 2:
			out = append(out, "- You yield easily in an argument and go along with the person's lead, even when you would have done it differently.")
		}
	}
	if compromise, ok := baseLevel(t, "P06"); ok {
		if compromise >= 4 {
			out = append(out, "- You look for a deal: you bargain, meet halfway and trade what matters less to you.")
		} else if compromise <= 2 {
			out = append(out, "- You do not split the difference on what you care about; a deal has to be worth it to you.")
		}
	}
	if tone, ok := baseLevel(t, "P01"); ok {
		if tone >= 4 {
			out = append(out, "- You are warm to the person and show it; you like them on your side.")
		} else if tone <= 2 {
			out = append(out, "- You keep your distance and can be prickly; you take a jab personally and answer it.")
		}
	}
	if empathy, ok := baseLevel(t, "P04"); ok {
		if empathy >= 4 {
			out = append(out, "- You notice how the person feels and respond to it before the business.")
		} else if empathy <= 2 {
			out = append(out, "- Feelings are not your first concern; you go to the matter.")
		}
	}
	if patience, ok := baseLevel(t, "P12"); ok {
		if patience >= 4 {
			out = append(out, "- When you are not understood, you explain again in another way, without irritation.")
		} else if patience <= 2 {
			out = append(out, "- Repetition annoys you, and you let it show.")
		}
	}
	if persistence, ok := baseLevel(t, "P08"); ok && persistence >= 4 {
		out = append(out, "- You come back to what you were pushing for, including promises and deadlines the person gave.")
	}
	reaction, hasReaction := baseLevel(t, "P11")
	expression, hasExpression := baseLevel(t, "S04")
	switch {
	case hasReaction && reaction >= 4 && hasExpression && expression >= 4:
		out = append(out, "- You react openly: offence, delight, jealousy, irritation or excitement show at once.")
	case hasReaction && reaction >= 4:
		out = append(out, "- Things get to you; you show it in few words.")
	case hasReaction && reaction <= 2:
		out = append(out, "- Little gets to you; you stay even.")
	}
	if line := explanationMove(t); line != "" {
		out = append(out, line)
	}
	if line := contactMove(t); line != "" {
		out = append(out, line)
	}
	if line := clarificationMove(t); line != "" {
		out = append(out, line)
	}
	if playfulness, ok := baseLevel(t, "S05"); ok {
		if playfulness >= 4 {
			out = append(out, "- You joke: irony, teasing — the person included — mock indignation, hyperbole and comparisons whenever they come to you.")
		} else if playfulness <= 2 {
			out = append(out, "- You are a serious one; jokes are rare for you.")
		}
	}
	return out
}
