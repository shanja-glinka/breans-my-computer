package contract

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"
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
	Abstain     bool         `json:"abstain"`
	PublicReply *PublicReply `json:"publicReply"`
	Position    Position     `json:"position"`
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
// pair; the text is never altered.
func Parse(raw json.RawMessage) (Result, error) {
	var wire struct {
		Abstain     *bool `json:"abstain"`
		PublicReply *struct {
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
			Thesis: wire.Position.Thesis, Grounds: wire.Position.Grounds, Assumptions: wire.Position.Assumptions,
			Unknowns: wire.Position.Unknowns, RevisionConditions: wire.Position.RevisionConditions, Change: wire.Position.Change,
		},
	}
	if wire.PublicReply != nil {
		r.PublicReply = &PublicReply{Text: wire.PublicReply.Text, Sources: wire.PublicReply.Sources}
		if wire.PublicReply.Addressee != nil {
			r.PublicReply.Addressee = *wire.PublicReply.Addressee
		}
		if wire.PublicReply.DecisiveCondition != nil {
			r.PublicReply.DecisiveCondition = *wire.PublicReply.DecisiveCondition
		}
		if r.PublicReply.Sources == nil {
			r.PublicReply.Sources = []string{}
		}
		r.PublicReply.Text, r.PublicReply.Sources = LiftCitations(r.PublicReply.Text, r.PublicReply.Sources)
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
