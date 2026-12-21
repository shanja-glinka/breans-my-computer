package persona

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/user"
)

// State says how one axis is configured (AP-I05). The four states are
// distinct from the five levels: none of them is the middle point or the
// first point of the scale (05-TRAITS.md §1).
type State string

// Axis states.
const (
	// StateUnset means «не настроено»: the axis is not mentioned in the
	// instructions at all. An axis missing from [Traits.Axes] is unset.
	StateUnset State = "unset"
	// StateUnknown means «нет данных»: the instructions explicitly forbid
	// inventing this side of the character. It may still carry conditional
	// rules (AP-I16, C-08 of IMPL-040): an imitation profile that observed
	// the axis only under a named condition keeps those rules, and the
	// base — the behaviour outside every condition — stays unknown.
	StateUnknown State = "unknown"
	// StateInherit means «наследовать»: take the value of the imitation
	// profile the behaviour version pins ([Traits.Profile], AP-I17). It is
	// resolved whenever a version is built or compiled (see
	// [MergeAcceptedTraits], [ApplyPinnedProfile] and [Compile]); without a
	// pinned profile an inherited axis compiles exactly like [StateUnset].
	StateInherit State = "inherit"
	// StateLevel means a chosen level 1..[Levels], optionally with
	// conditional rules.
	StateLevel State = "level"
)

// Origin says where a value came from; it is provenance, never a sixth
// level (05-TRAITS.md §1).
type Origin string

// Value origins.
const (
	// OriginManual is a value the operator chose.
	OriginManual Origin = "manual"
	// OriginDerived is a value derived from an imported dialogue (block F).
	OriginDerived Origin = "derived"
	// OriginDerivedEdited is a derived value the operator then changed by
	// hand: imitation with changes, not an exact reconstruction of the
	// person.
	OriginDerivedEdited Origin = "derived-edited"
)

// Mode is how the sources of behaviour are combined
// (06-COMPILER-AND-CONFLICTS.md §1).
type Mode string

// Resolution modes.
const (
	// ModeDesigned is a character constructed by the operator without any
	// claim about a real person; the default.
	ModeDesigned Mode = "designed"
	// ModeHybrid uses an imitation profile as a base with explicit operator
	// overrides.
	ModeHybrid Mode = "hybrid"
	// ModeStrict reflects only the reconstructed profile; an operator
	// override of a value is a conflict of origin.
	ModeStrict Mode = "strict"
)

// Limits on operator-supplied rule text.
const (
	// MaxRulesPerAxis bounds the conditional rules of one axis: each rule
	// is one line of the compiled instructions, and a handful of situations
	// per axis is what a readable character needs.
	MaxRulesPerAxis = 8

	// MaxConditionLength bounds one condition in runes; a condition names a
	// situation («с заказчиком»), not a paragraph of instructions.
	MaxConditionLength = 200
)

const (
	legacyCompilerRevision    = "1"
	previousCompilerRevision  = "2"
	emptyAxesCompilerRevision = "3"
	teasingCompilerRevision   = "4"
	decisionCompilerRevision  = "5"
	// cardCompilerRevision is revision 6 (D-170): the behaviour version carries a personality card the prompt shows instead of the
	// anchor list. It is pinned only together with an accepted card; a new version stays on [currentCompilerRevision].
	cardCompilerRevision    = "6"
	currentCompilerRevision = decisionCompilerRevision
)

// ErrUnsupportedCompilerRevision reports a stored traits document whose
// compiler revision cannot be read or rendered by this version of the
// service.
var ErrUnsupportedCompilerRevision = errors.New("unsupported compiler revision")

// Rule is a conditional level of an axis: under Condition the agent behaves
// as Level instead of the axis's base level (06 §2 «Контекстно разрешимое
// различие»). An empty Condition is indistinguishable from the base value.
type Rule struct {
	Level     int    `json:"level"`
	Condition string `json:"condition"`
}

// Value is the configuration of one axis. Level is meaningful only for
// [StateLevel]; Rules for [StateLevel] and [StateUnknown] (conditional
// levels next to an unknown base, AP-I16); Origin is optional and defaults
// to [OriginManual].
type Value struct {
	State  State  `json:"state"`
	Level  int    `json:"level,omitempty"`
	Origin Origin `json:"origin,omitempty"`
	Rules  []Rule `json:"rules,omitempty"`
	// Inherited marks a value resolved from the pinned profile
	// ([Traits.Profile]) for an axis the operator set to [StateInherit]
	// (AP-I17): its origin is always [OriginDerived] and a later profile
	// acceptance or edit re-resolves it instead of keeping it. It is
	// server-owned, so it is never part of the API document (json "-"):
	// only [Encode] and [Decode] persist it.
	Inherited bool `json:"-"`
}

// Traits is the character part of one behaviour version. Its JSON tags
// give the wire shape of the API, e.g. {"catalogVersion":"1",
// "mode":"designed","axes":{"P01":{"state":"level","level":4,
// "origin":"manual","rules":[{"level":2,"condition":"..."}]},
// "P07":{"state":"unknown"}}}; [Encode] gives the stored document of
// agent_behaviors.traits, which additionally keeps the server-owned
// [Traits.Profile], [Value.Inherited], and the character compiler revision.
// Mode is the operator's choice and is kept as chosen: accepting a profile
// never overwrites an explicit
// hybrid or strict mode (AP-I17). The zero value means «nothing
// configured». Traits belong to one behaviour version and are never edited
// in place.
type Traits struct {
	CatalogVersion string           `json:"catalogVersion"`
	Mode           Mode             `json:"mode,omitempty"`
	Axes           map[AxisID]Value `json:"axes"`
	// StrongLanguage is the switch «Использовать речевые обороты» (D-169 п. 9): a coarse colloquial vocabulary, in the language of
	// the conversation, is the agent's usual speech. It is off by default, a document without it stays byte for byte as it was,
	// and only the compiler of the current revision renders it (see [compileV5]).
	StrongLanguage bool `json:"strongLanguage,omitempty"`
	// KeepStrongLanguage marks input traits whose document did not carry the switch at all (a client built before it existed, or a
	// null): [ApplyPinnedProfile] then keeps the switch of the current behaviour instead of reading the missing value as off, and a
	// new agent takes it as off. An explicit false has it unset. It is transport state, never stored, never part of the API
	// document, and [Normalize] drops it.
	KeepStrongLanguage bool `json:"-"`
	// Profile holds, for every catalogue axis, the value of the imitation
	// profile this behaviour version pins (level or unknown, possibly with
	// conditional rules, always [OriginDerived]); it is empty for a version
	// without an accepted profile. Axes set to [StateInherit] resolve from
	// it (AP-I17). It is server-owned: filled by [MergeAcceptedTraits],
	// carried over by [ApplyPinnedProfile], never read from or written to
	// the API document (json "-").
	Profile map[AxisID]Value `json:"-"`
	// compilerRevision pins how this behavior version's character is
	// rendered. It is server-owned and is only persisted by [Encode]; an
	// absent revision is the original compiler, so older behavior versions
	// keep their original instructions.
	compilerRevision string
}

// CurrentCompilerRevision names the character compiler revision new behaviour versions pin (D-150 п. 4) and the one an upgrade
// moves existing versions to (D-162).
func CurrentCompilerRevision() string { return currentCompilerRevision }

// CompilerRevisionOutdated reports whether a stored revision is a supported one below the current: the absent original and the
// earlier revisions (D-162 п. 1). An unsupported revision is not outdated; it stays refused. Revision 6 (the personality card, D-170)
// is not outdated either: it is above the current one, and what an outdated card means is decided with the card's lifecycle.
func CompilerRevisionOutdated(revision string) bool {
	return supportedCompilerRevision(revision) && revision != currentCompilerRevision && revision != cardCompilerRevision
}

// CharacterDrivesContent reports whether t is rendered by a compiler revision in which the character decides the agent's stance,
// choices and reactions, not only the wording (revisions 5 and 6, D-169, D-170). The voice section of the prompt follows the same
// revision, so a behaviour version pinned to an earlier revision keeps its original instructions until it is moved (D-162).
func (t Traits) CharacterDrivesContent() bool {
	return t.compilerRevision == decisionCompilerRevision || t.compilerRevision == cardCompilerRevision
}

// HasCardRevision reports whether t is pinned to revision 6, the revision of a behaviour version that carries a personality card
// (D-170). The revision alone does not show a card: the version stores the card text and its digest next to it.
func (t Traits) HasCardRevision() bool { return t.compilerRevision == cardCompilerRevision }

// PinCurrentCompilerRevision returns t pinned to the current deterministic
// character compiler. Acceptance code calls it only when it creates a new
// behavior version; [Normalize] and [Decode] never upgrade older versions.
func (t Traits) PinCurrentCompilerRevision() Traits {
	t.compilerRevision = currentCompilerRevision
	return t
}

// PinCardCompilerRevision returns t pinned to revision 6 (D-170). A behaviour version calls it only together with an accepted
// personality card (agent.Behavior.WithCharacterCard); [Compile] renders revision 6 exactly as revision 5, so a version
// whose card is missing keeps its character.
func (t Traits) PinCardCompilerRevision() Traits {
	t.compilerRevision = cardCompilerRevision
	return t
}

// Normalize validates t against the catalogue and returns its canonical
// form: the current catalogue version and [ModeDesigned] when absent, unset
// axes dropped, origins defaulted to [OriginManual], conditions trimmed with
// inner whitespace collapsed, identical rules merged and a rule equal to
// the base value (no condition, same level) dropped (06 §5 step 2). The
// server-owned [Traits.Profile] and [Value.Inherited] are validated the
// same way and kept. It returns a [user.ValidationError] for an
// unsupported catalogue version, an unknown mode, axis, state or origin, a
// level outside 1..[Levels], a level on a state other than [StateLevel],
// rules on a state other than [StateLevel] or [StateUnknown], a rule
// without a condition on an unknown axis, too many rules or an overlong
// condition. It does not look for conflicts; see [Conflicts].
func Normalize(t Traits) (Traits, error) {
	if !supportedCompilerRevision(t.compilerRevision) {
		return Traits{}, invalid("traits.compilerRevision", fmt.Sprintf("unsupported version %q", t.compilerRevision))
	}
	out := Traits{CatalogVersion: t.CatalogVersion, Mode: t.Mode, Axes: map[AxisID]Value{}, StrongLanguage: t.StrongLanguage, compilerRevision: t.compilerRevision}
	if out.CatalogVersion == "" {
		out.CatalogVersion = CatalogVersion
	}
	if out.CatalogVersion != CatalogVersion {
		return Traits{}, invalid("traits.catalogVersion", fmt.Sprintf("unsupported version %q", t.CatalogVersion))
	}
	switch out.Mode {
	case "":
		out.Mode = ModeDesigned
	case ModeDesigned, ModeHybrid, ModeStrict:
	default:
		return Traits{}, invalid("traits.mode", fmt.Sprintf("unknown value %q", t.Mode))
	}
	catalog := NewCatalog()
	known := 0
	for _, a := range catalog.Axes {
		v, ok := t.Axes[a.ID]
		if !ok {
			continue
		}
		known++
		// The additional axes are set by the owner only (D-169 п. 3): a profile never describes them, so there is nothing to inherit. An
		// impossible state is refused like the other ones here, not turned into a derived value the operator never chose.
		if v.State == StateInherit && a.Group == GroupExtra {
			return Traits{}, invalid("traits.axes."+string(a.ID)+".state", "inherit is not available for an axis the imitation profile does not describe")
		}
		// The same holds for provenance: a derived origin on such an axis would show «from the dialogue» for a value no dialogue produced.
		if a.Group == GroupExtra && v.Origin != "" && v.Origin != OriginManual {
			return Traits{}, invalid("traits.axes."+string(a.ID)+".origin", "an axis the imitation profile does not describe is set by hand only")
		}
		nv, keep, err := normalizeValue(string(a.ID), v)
		if err != nil {
			return Traits{}, err
		}
		if keep {
			out.Axes[a.ID] = nv
		}
	}
	if known != len(t.Axes) {
		for id := range t.Axes {
			if _, ok := catalog.Axis(id); !ok {
				return Traits{}, invalid("traits.axes", fmt.Sprintf("unknown axis %q", id))
			}
		}
	}
	profile, err := normalizeProfile(catalog, t.Profile)
	if err != nil {
		return Traits{}, err
	}
	out.Profile = profile
	return out, nil
}

// normalizeProfile validates the pinned profile's values like operator
// axes; a profile value is a derived observation, never inherited itself.
func normalizeProfile(catalog Catalog, profile map[AxisID]Value) (map[AxisID]Value, error) {
	if len(profile) == 0 {
		return nil, nil
	}
	out := make(map[AxisID]Value, len(profile))
	for id, v := range profile {
		if _, ok := catalog.Axis(id); !ok {
			return nil, invalid("traits.profile", fmt.Sprintf("unknown axis %q", id))
		}
		nv, keep, err := normalizeValue("profile."+string(id), v)
		if err != nil {
			return nil, err
		}
		if keep {
			nv.Inherited = false
			out[id] = nv
		}
	}
	return out, nil
}

// normalizeValue validates one axis; keep is false for an unset axis.
func normalizeValue(id string, v Value) (out Value, keep bool, err error) {
	field := "traits.axes." + id
	origin := v.Origin
	switch origin {
	case "":
		origin = OriginManual
	case OriginManual, OriginDerived, OriginDerivedEdited:
	default:
		return Value{}, false, invalid(field+".origin", fmt.Sprintf("unknown value %q", v.Origin))
	}
	inherited := v.Inherited && origin == OriginDerived
	switch v.State {
	case StateUnset, StateInherit:
		if v.Level != 0 || len(v.Rules) > 0 {
			return Value{}, false, invalid(field, "level is allowed only with state level, rules only with state level or unknown")
		}
		if v.State == StateUnset {
			return Value{}, false, nil
		}
		return Value{State: v.State, Origin: origin}, true, nil
	case StateUnknown:
		if v.Level != 0 {
			return Value{}, false, invalid(field, "level is allowed only with state level")
		}
		rules, err := normalizeRules(field, 0, v.Rules)
		if err != nil {
			return Value{}, false, err
		}
		return Value{State: StateUnknown, Origin: origin, Rules: rules, Inherited: inherited}, true, nil
	case StateLevel:
	default:
		return Value{}, false, invalid(field+".state", fmt.Sprintf("unknown value %q", v.State))
	}
	if !validLevel(v.Level) {
		return Value{}, false, invalid(field+".level", fmt.Sprintf("must be between 1 and %d", Levels))
	}
	rules, err := normalizeRules(field, v.Level, v.Rules)
	if err != nil {
		return Value{}, false, err
	}
	return Value{State: StateLevel, Level: v.Level, Origin: origin, Rules: rules, Inherited: inherited}, true, nil
}

// normalizeRules validates and canonicalises the conditional rules of one
// axis whose base level is base (0 for an unknown base): conditions are
// trimmed with inner whitespace collapsed, identical rules are merged and a
// rule equal to the base value is dropped. A rule without a condition is
// indistinguishable from the base; on an unknown base it would silently
// turn «нет данных» into a level, so it is refused there.
func normalizeRules(field string, base int, rules []Rule) ([]Rule, error) {
	if len(rules) > MaxRulesPerAxis {
		return nil, invalid(field+".rules", fmt.Sprintf("must have at most %d rules", MaxRulesPerAxis))
	}
	seen := map[string]bool{}
	if base != 0 {
		seen[conditionKey("")+"\x00"+fmt.Sprint(base)] = true
	}
	var out []Rule
	for _, r := range rules {
		if !validLevel(r.Level) {
			return nil, invalid(field+".rules.level", fmt.Sprintf("must be between 1 and %d", Levels))
		}
		condition := strings.Join(strings.Fields(r.Condition), " ")
		if utf8.RuneCountInString(condition) > MaxConditionLength {
			return nil, invalid(field+".rules.condition", fmt.Sprintf("must be at most %d characters", MaxConditionLength))
		}
		if base == 0 && conditionKey(condition) == "" {
			return nil, invalid(field+".rules.condition", "must not be empty on an axis with no base level")
		}
		key := conditionKey(condition) + "\x00" + fmt.Sprint(r.Level)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, Rule{Level: r.Level, Condition: condition})
	}
	return out, nil
}

// conditionKey is the comparison form of a condition: case, surrounding
// quotes, repeated whitespace and trailing punctuation do not distinguish
// two situations. Anything beyond that is left to behavioural tests; a
// structural check cannot prove two free-text conditions different
// (06 §5 «Ограничение»).
func conditionKey(condition string) string {
	key := strings.ToLower(strings.Join(strings.Fields(condition), " "))
	return strings.Trim(key, " .,;:!?«»\"'")
}

func validLevel(level int) bool { return level >= 1 && level <= Levels }

// Equal reports whether t and o encode to the same canonical document
// ([Encode]); the zero value equals an empty designed character of the
// current catalogue. Compare normalized values: an omitted origin and
// [OriginManual] differ before [Normalize].
func (t Traits) Equal(o Traits) bool {
	return bytes.Equal(Encode(t), Encode(o))
}

// IsEmpty reports whether t configures nothing: no axis other than unset,
// the switch of strong language off and the default designed mode.
func (t Traits) IsEmpty() bool {
	return len(t.Axes) == 0 && !t.StrongLanguage && (t.Mode == "" || t.Mode == ModeDesigned)
}

// WithDefaults returns t with the defaults a reader may rely on: the
// current catalogue version and [ModeDesigned] when absent and a non-nil
// axes map. It does not validate; see [Normalize].
func (t Traits) WithDefaults() Traits {
	if t.CatalogVersion == "" {
		t.CatalogVersion = CatalogVersion
	}
	if t.Mode == "" {
		t.Mode = ModeDesigned
	}
	if t.Axes == nil {
		t.Axes = map[AxisID]Value{}
	}
	return t
}

// storedValue and storedTraits are the persisted form of [Value] and
// [Traits]: the API shape plus the server-owned [Value.Inherited],
// [Traits.Profile], and compiler revision, which the API document never
// carries.
type storedValue struct {
	State     State  `json:"state"`
	Level     int    `json:"level,omitempty"`
	Origin    Origin `json:"origin,omitempty"`
	Rules     []Rule `json:"rules,omitempty"`
	Inherited bool   `json:"inherited,omitempty"`
}

type storedTraits struct {
	CatalogVersion   string                 `json:"catalogVersion"`
	Mode             Mode                   `json:"mode,omitempty"`
	Axes             map[AxisID]storedValue `json:"axes"`
	StrongLanguage   bool                   `json:"strongLanguage,omitempty"`
	Profile          map[AxisID]storedValue `json:"profile,omitempty"`
	CompilerRevision string                 `json:"compilerRevision,omitempty"`
}

func toStored(values map[AxisID]Value) map[AxisID]storedValue {
	if values == nil {
		return nil
	}
	out := make(map[AxisID]storedValue, len(values))
	for id, v := range values {
		out[id] = storedValue(v)
	}
	return out
}

func fromStored(values map[AxisID]storedValue) map[AxisID]Value {
	if values == nil {
		return nil
	}
	out := make(map[AxisID]Value, len(values))
	for id, v := range values {
		out[id] = Value(v)
	}
	return out
}

// Encode returns the canonical stored document of t with
// [Traits.WithDefaults] applied, including the server-owned
// [Traits.Profile], [Value.Inherited], and the compiler revision; map keys
// are sorted, so equal traits encode to equal bytes. A document without
// server-owned data is byte-identical to the API shape, so documents written
// before those parts existed decode unchanged. It never fails: every field
// is a plain string, number, bool or slice.
func Encode(t Traits) []byte {
	t = t.WithDefaults()
	raw, err := json.Marshal(storedTraits{CatalogVersion: t.CatalogVersion, Mode: t.Mode, Axes: toStored(t.Axes), StrongLanguage: t.StrongLanguage, Profile: toStored(t.Profile), CompilerRevision: t.compilerRevision})
	if err != nil {
		// Unreachable: Traits holds only strings, ints, bools and slices of them.
		return []byte(`{"catalogVersion":"` + CatalogVersion + `","mode":"designed","axes":{}}`)
	}
	return raw
}

// Decode parses a document written by [Encode] (or the API shape, which is
// its subset), checking the server-owned compiler revision but not
// normalizing axis values. An empty document is the zero value. Callers that
// accept operator input pass the result through [Normalize].
func Decode(raw []byte) (Traits, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return Traits{}, nil
	}
	// Inspect the server-owned field independently so a valid JSON value with
	// an unsupported or unreadable revision cannot be mistaken for the
	// historical malformed-traits fallback used by storage adapters.
	var revisionField struct {
		CompilerRevision json.RawMessage `json:"compilerRevision"`
	}
	if err := json.Unmarshal(raw, &revisionField); err == nil {
		if err := validateCompilerRevision(revisionField.CompilerRevision); err != nil {
			return Traits{}, fmt.Errorf("decode traits: %w", err)
		}
	}
	var st storedTraits
	if err := json.Unmarshal(raw, &st); err != nil {
		return Traits{}, fmt.Errorf("decode traits: %w", err)
	}
	return Traits{CatalogVersion: st.CatalogVersion, Mode: st.Mode, Axes: fromStored(st.Axes), StrongLanguage: st.StrongLanguage, Profile: fromStored(st.Profile), compilerRevision: st.CompilerRevision}, nil
}

func validateCompilerRevision(raw json.RawMessage) error {
	if len(raw) == 0 {
		return nil
	}
	var revision string
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) || json.Unmarshal(raw, &revision) != nil {
		return fmt.Errorf("%w: expected a string", ErrUnsupportedCompilerRevision)
	}
	if !supportedCompilerRevision(revision) {
		return fmt.Errorf("%w: %q", ErrUnsupportedCompilerRevision, revision)
	}
	return nil
}

func supportedCompilerRevision(revision string) bool {
	return revision == "" || revision == legacyCompilerRevision || revision == previousCompilerRevision || revision == emptyAxesCompilerRevision || revision == teasingCompilerRevision || revision == decisionCompilerRevision || revision == cardCompilerRevision
}

// invalid builds the shared domain [user.ValidationError], so the transport
// maps trait validation to the same 400 response as any other input.
func invalid(field, reason string) error {
	return &user.ValidationError{Field: field, Reason: reason}
}
