package contract

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/thread"
)

// Version is the contract version stored with every position record.
const Version = 1

// MaxReplyLength bounds the public reply text in characters, as in the
// schema.
const MaxReplyLength = 1500

// schemaJSON is the JSON Schema (draft-07) of [Result], written by hand
// once and sent to the runner unchanged as outputSchema.
//
//go:embed schema.json
var schemaJSON []byte

// Schema returns the JSON Schema of a valid result as raw JSON. The runner
// validates the executor's text against it and returns null output when it
// does not match; the domain then re-checks the pair with [Result.Validate].
func Schema() json.RawMessage {
	return json.RawMessage(schemaJSON)
}

// Stance is the relation of the agent to the thesis (CONCEPT-OUTPUT
// «Stance»).
type Stance string

// Stances. StanceNotEvaluated is the honest answer of a question or an
// abstention and never accompanies a public reply.
const (
	StanceSupports              Stance = "supports"
	StanceObjects               Stance = "objects"
	StanceSupportsConditionally Stance = "supports_conditionally"
	StanceInsufficientData      Stance = "insufficient_data"
	StanceNotEvaluated          Stance = "not_evaluated"
)

// ParseStance rejects unknown values with a reason string.
func ParseStance(raw string) (Stance, error) {
	switch s := Stance(raw); s {
	case StanceSupports, StanceObjects, StanceSupportsConditionally, StanceInsufficientData, StanceNotEvaluated:
		return s, nil
	default:
		return "", fmt.Errorf("position.stance: unknown value %q", raw)
	}
}

// StatementType tells a fact from a hypothesis, forecast or preference; the
// type is never inferred from the confidence of the tone.
type StatementType string

// Statement types.
const (
	StatementFact       StatementType = "fact"
	StatementHypothesis StatementType = "hypothesis"
	StatementForecast   StatementType = "forecast"
	StatementPreference StatementType = "preference"
)

// ParseStatementType rejects unknown values with a reason string.
func ParseStatementType(raw string) (StatementType, error) {
	switch s := StatementType(raw); s {
	case StatementFact, StatementHypothesis, StatementForecast, StatementPreference:
		return s, nil
	default:
		return "", fmt.Errorf("position.statementType: unknown value %q", raw)
	}
}

// PublicReply is the short contribution shown in the thread. Addressee is
// the display name of the agent of the composition the reply answers, or ""
// for the whole thread; a person is not addressed this way, and a name that
// belongs to nobody who has spoken in the cycle leaves the placement of the
// reply to the branch rules (D-60, cycles.AcceptResult). Sources are never
// invented: an empty list is the honest absence of one.
type PublicReply struct {
	Addressee         string   `json:"addressee"`
	Text              string   `json:"text"`
	DecisiveCondition string   `json:"decisiveCondition"`
	Sources           []string `json:"sources"`
}

// DecisionDraft is a proposal backed by numbers from the delivered discussion history.
type DecisionDraft struct {
	Text  string   `json:"text"`
	Basis []string `json:"basis"`
}

// AuthorOffer proposes one private order based on messages in the delivered history.
type AuthorOffer struct {
	Kind    string   `json:"kind"`
	Name    string   `json:"name"`
	Purpose string   `json:"purpose"`
	Basis   []string `json:"basis"`
}

var offerNumber = regexp.MustCompile(`^⟨м[1-9]\d*⟩$`)

// Valid checks the shape of an offer before its references are resolved.
func (o AuthorOffer) Valid() bool {
	if (o.Kind != "skill" && o.Kind != "role") || len(o.Basis) == 0 || len(o.Basis) > 6 ||
		len(o.Name) > 128 || !utf8.ValidString(o.Name) || strings.TrimSpace(o.Name) == "" || strings.ContainsAny(o.Name, "\r\n\x00") ||
		len(o.Purpose) > 4096 || !utf8.ValidString(o.Purpose) || strings.TrimSpace(o.Purpose) == "" || strings.ContainsRune(o.Purpose, 0) {
		return false
	}
	for i, label := range o.Basis {
		if !offerNumber.MatchString(label) || slices.Contains(o.Basis[:i], label) {
			return false
		}
	}
	return true
}

func parseAuthorOffer(raw json.RawMessage) *AuthorOffer {
	var o AuthorOffer
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&o) != nil {
		return nil
	}
	o.Name = strings.TrimSpace(StripDecisionNumbers(o.Name))
	o.Purpose = strings.TrimSpace(StripDecisionNumbers(o.Purpose))
	normalizeBasis(o.Basis)
	if !o.Valid() {
		return nil
	}
	return &o
}

// ComeBack is a public promise to check a condition, or to withdraw an earlier promise.
type ComeBack struct {
	On    *string `json:"on"`
	Check string  `json:"check"`
}

// Due validates a new promise against the UTC day of publication.
func (c ComeBack) Due(now time.Time) (time.Time, error) {
	if c.On == nil {
		return time.Time{}, &ViolationError{Reasons: []string{"comeBack.on is required to schedule a return"}}
	}
	day, err := time.Parse(time.DateOnly, *c.On)
	today := now.UTC().Truncate(24 * time.Hour)
	if err != nil || day.Format(time.DateOnly) != *c.On || day.Before(today.AddDate(0, 0, 1)) || day.After(today.AddDate(0, 0, 60)) {
		return time.Time{}, &ViolationError{Reasons: []string{"comeBack.on must be a date from tomorrow through 60 days from now"}}
	}
	if strings.TrimSpace(c.Check) == "" || utf8.RuneCountInString(c.Check) > 300 || strings.ContainsAny(c.Check, "\x00\r\n\v\f\u0085\u2028\u2029") {
		return time.Time{}, &ViolationError{Reasons: []string{"comeBack.check must be one line of 1 to 300 characters"}}
	}
	return day.Add(7 * time.Hour), nil
}

// Valid reports whether the draft fits the bounds before its sources are resolved.
func (d DecisionDraft) Valid() bool {
	return len(d.Basis) > 0 && len(d.Basis) <= thread.MaxDecisionSources && !strings.ContainsRune(d.Text, 0) && thread.CheckDecisionInput(d.Text, nil) == nil
}

// decisionNumber matches the internal reference syntax used in discussion prompts.
var decisionNumber = regexp.MustCompile(`⟨[мМmM]\d+⟩[ 	]*`)

// StripDecisionNumbers removes internal references before text crosses into a public reply or a stored position.
func StripDecisionNumbers(s string) string {
	return decisionNumber.ReplaceAllString(s, "")
}

func parseDecisionDraft(raw json.RawMessage) *DecisionDraft {
	var draft *DecisionDraft
	if json.Unmarshal(raw, &draft) != nil || draft == nil {
		return nil
	}
	draft.Text = strings.TrimSpace(StripDecisionNumbers(draft.Text))
	if !draft.Valid() {
		return nil
	}
	normalizeBasis(draft.Basis)
	return draft
}

func normalizeBasis(basis []string) {
	for i, label := range basis {
		label = strings.TrimSpace(label)
		if strings.HasPrefix(label, "м") {
			label = "⟨" + label + "⟩"
		}
		basis[i] = label
	}
}

func parseComeBack(raw json.RawMessage) (*ComeBack, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var fields *struct {
		On    json.RawMessage `json:"on"`
		Check *string         `json:"check"`
	}
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, &ViolationError{Reasons: []string{"comeBack must be null or an object with on and check"}}
	}
	if fields == nil {
		return nil, nil
	}
	var on *string
	if fields.Check == nil || json.Unmarshal(fields.On, &on) != nil {
		return nil, &ViolationError{Reasons: []string{"comeBack requires on (a date or null) and a check string"}}
	}
	return &ComeBack{On: on, Check: *fields.Check}, nil
}

// Position is the service record of one version of the agent's position.
type Position struct {
	Stance             Stance        `json:"stance"`
	StatementType      StatementType `json:"statementType"`
	Thesis             string        `json:"thesis"`
	Grounds            string        `json:"grounds"`
	Assumptions        string        `json:"assumptions"`
	Unknowns           string        `json:"unknowns"`
	RevisionConditions string        `json:"revisionConditions"`
	Change             string        `json:"change"`
}

// Result is the pair an agent returns for one turn. Abstain true means the
// agent has nothing to add: PublicReply must be nil and the position keeps
// the state of participation (typically [StanceNotEvaluated]). Abstain
// false requires a non-empty PublicReply and an evaluated stance.
type Result struct {
	Abstain       bool           `json:"abstain"`
	PublicReply   *PublicReply   `json:"publicReply"`
	Position      Position       `json:"position"`
	DecisionDraft *DecisionDraft `json:"decisionDraft,omitempty"`
	Offer         *AuthorOffer   `json:"offer"`
	ComeBack      *ComeBack      `json:"comeBack,omitempty"`
}

// ViolationError lists, in plain words, why a result violates the
// contract. It is the only error [Parse] and [Result.Validate] return for
// business outcomes; decoding failures are reported the same way so that a
// retry can quote them.
type ViolationError struct {
	Reasons []string
}

// Error joins the reasons with "; ".
func (e *ViolationError) Error() string {
	return "contract violation: " + strings.Join(e.Reasons, "; ")
}

// Parse decodes raw JSON into a [Result] and validates it. It returns a
// [*ViolationError] for malformed JSON, unknown enum values or an invalid
// pair. Internal decision references are omitted from public and position text.
func Parse(raw json.RawMessage) (Result, error) {
	var wire struct {
		Abstain       *bool           `json:"abstain"`
		DecisionDraft json.RawMessage `json:"decisionDraft"`
		Offer         json.RawMessage `json:"offer"`
		ComeBack      json.RawMessage `json:"comeBack"`
		PublicReply   *struct {
			Addressee         *string  `json:"addressee"`
			Text              string   `json:"text"`
			DecisiveCondition *string  `json:"decisiveCondition"`
			Sources           []string `json:"sources"`
		} `json:"publicReply"`
		Position *struct {
			Stance             string `json:"stance"`
			StatementType      string `json:"statementType"`
			Thesis             string `json:"thesis"`
			Grounds            string `json:"grounds"`
			Assumptions        string `json:"assumptions"`
			Unknowns           string `json:"unknowns"`
			RevisionConditions string `json:"revisionConditions"`
			Change             string `json:"change"`
		} `json:"position"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		return Result{}, &ViolationError{Reasons: []string{"result is not valid JSON: " + err.Error()}}
	}
	var reasons []string
	if wire.Abstain == nil {
		reasons = append(reasons, "abstain is required")
	}
	if wire.Position == nil {
		reasons = append(reasons, "position is required")
	}
	if len(reasons) > 0 {
		return Result{}, &ViolationError{Reasons: reasons}
	}
	stance, err := ParseStance(wire.Position.Stance)
	if err != nil {
		reasons = append(reasons, err.Error())
	}
	statementType, err := ParseStatementType(wire.Position.StatementType)
	if err != nil {
		reasons = append(reasons, err.Error())
	}
	if len(reasons) > 0 {
		return Result{}, &ViolationError{Reasons: reasons}
	}
	r := Result{
		Abstain: *wire.Abstain,
		Position: Position{
			Stance: stance, StatementType: statementType,
			Thesis: StripDecisionNumbers(wire.Position.Thesis), Grounds: StripDecisionNumbers(wire.Position.Grounds), Assumptions: StripDecisionNumbers(wire.Position.Assumptions),
			Unknowns: StripDecisionNumbers(wire.Position.Unknowns), RevisionConditions: StripDecisionNumbers(wire.Position.RevisionConditions), Change: StripDecisionNumbers(wire.Position.Change),
		},
	}
	if wire.PublicReply != nil {
		r.PublicReply = &PublicReply{Text: StripDecisionNumbers(wire.PublicReply.Text), Sources: wire.PublicReply.Sources}
		if wire.PublicReply.Addressee != nil {
			r.PublicReply.Addressee = StripDecisionNumbers(*wire.PublicReply.Addressee)
		}
		if wire.PublicReply.DecisiveCondition != nil {
			r.PublicReply.DecisiveCondition = StripDecisionNumbers(*wire.PublicReply.DecisiveCondition)
		}
		if r.PublicReply.Sources == nil {
			r.PublicReply.Sources = []string{}
		}
		for i, source := range r.PublicReply.Sources {
			r.PublicReply.Sources[i] = StripDecisionNumbers(source)
		}
		r.PublicReply.Text, r.PublicReply.Sources = LiftCitations(r.PublicReply.Text, r.PublicReply.Sources)
	}
	if !r.Abstain {
		r.DecisionDraft = parseDecisionDraft(wire.DecisionDraft)
		r.Offer = parseAuthorOffer(wire.Offer)
		r.ComeBack, err = parseComeBack(wire.ComeBack)
		if err != nil {
			return Result{}, err
		}
	}
	if err := r.Validate(); err != nil {
		return Result{}, err
	}
	return r, nil
}

// Validate checks the link between the two outputs (CONCEPT-OUTPUT «The link
// between the two outputs», «Abstention»): an abstention carries no public reply; a
// contribution carries a non-blank reply within [MaxReplyLength] and a
// stance other than [StanceNotEvaluated] and a non-blank thesis. It returns
// nil or a [*ViolationError] listing every failed rule.
func (r Result) Validate() error {
	var reasons []string
	if r.Abstain {
		if r.PublicReply != nil {
			reasons = append(reasons, "abstain is true but publicReply is not null")
		}
	} else {
		switch {
		case r.PublicReply == nil:
			reasons = append(reasons, "abstain is false but publicReply is null")
		case strings.TrimSpace(r.PublicReply.Text) == "":
			reasons = append(reasons, "publicReply.text must not be blank")
		case utf8.RuneCountInString(r.PublicReply.Text) > MaxReplyLength:
			reasons = append(reasons, fmt.Sprintf("publicReply.text must be at most %d characters", MaxReplyLength))
		}
		if r.Position.Stance == StanceNotEvaluated {
			reasons = append(reasons, "position.stance must not be not_evaluated when a public reply is given")
		}
		if strings.TrimSpace(r.Position.Thesis) == "" {
			reasons = append(reasons, "position.thesis must not be blank when a public reply is given")
		}
	}
	if len(reasons) > 0 {
		return &ViolationError{Reasons: reasons}
	}
	return nil
}
