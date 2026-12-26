package fakecli

import "fmt"

// Output pair of a discussion turn, ported from fake-executor.ts and
// demo-position.ts of the TypeScript fake. The field order and the null
// values follow the reference schema of Core (contract.Schema); the package
// may not import Core's domain, so the shape is declared here and checked
// against contract.Parse in the tests.

// pair is the answer of one discussion turn.
type pair struct {
	Abstain     bool         `json:"abstain"`
	PublicReply *publicReply `json:"publicReply"`
	Position    position     `json:"position"`
	Offer       any          `json:"offer"`
}

// publicReply is the short contribution shown in the thread.
type publicReply struct {
	Addressee         *string  `json:"addressee"`
	Text              string   `json:"text"`
	DecisiveCondition *string  `json:"decisiveCondition"`
	Sources           []string `json:"sources"`
}

// position is the service record of the turn.
type position struct {
	Stance             string `json:"stance"`
	StatementType      string `json:"statementType"`
	Thesis             string `json:"thesis"`
	Grounds            string `json:"grounds"`
	Assumptions        string `json:"assumptions"`
	Unknowns           string `json:"unknowns"`
	RevisionConditions string `json:"revisionConditions"`
	Change             string `json:"change"`
}

// stanceNotEvaluated is the stance of an abstention.
const stanceNotEvaluated = "not_evaluated"

// fakeAssumption is the provenance every record of the fake carries instead
// of an invented ground.
const fakeAssumption = "Ответ составлен fake-исполнителем без модели."

// demoPosition is the ready-made position of one evaluated stance; reply is
// the sentence the public reply opens with.
type demoPosition struct {
	stance, statementType, thesis, grounds, unknowns, revisionConditions, reply string
}

// demoPositions returns the four demonstration positions in a fixed order:
// one short Russian position per evaluated stance, openly generated filler
// rather than an opinion (INV-08, INV-09).
func demoPositions() [4]demoPosition {
	return [4]demoPosition{
		{
			stance:             "supports",
			statementType:      "preference",
			thesis:             "Предложение стоит принять в нынешнем виде.",
			grounds:            "В срезе обсуждения не названо возражений по существу.",
			unknowns:           "Цена внедрения не обсуждалась.",
			revisionConditions: "Появится возражение с проверяемым основанием.",
			reply:              "Поддерживаю предложение: возражений по существу в обсуждении нет.",
		},
		{
			stance:             "objects",
			statementType:      "hypothesis",
			thesis:             "Предложение не стоит принимать без переработки.",
			grounds:            "Риски перехода в срезе обсуждения не разобраны.",
			unknowns:           "Объём переработки неизвестен.",
			revisionConditions: "Будет показан разбор рисков перехода.",
			reply:              "Возражаю: риски перехода в обсуждении не разобраны.",
		},
		{
			stance:             "supports_conditionally",
			statementType:      "forecast",
			thesis:             "Предложение сработает при выполнении одного условия.",
			grounds:            "Выигрыш зависит от объёма работы, который пока не назван.",
			unknowns:           "Границы применимости не определены.",
			revisionConditions: "Условие будет снято или опровергнуто.",
			reply:              "Поддерживаю условно: результат зависит от названного условия.",
		},
		{
			stance:             "insufficient_data",
			statementType:      "fact",
			thesis:             "Данных обсуждения недостаточно для оценки предложения.",
			grounds:            "В срезе нет ни измерений, ни источника.",
			unknowns:           "Исходные данные отсутствуют.",
			revisionConditions: "В тред попадут данные или источник.",
			reply:              "Данных в обсуждении недостаточно, чтобы оценить предложение.",
		},
	}
}

// positionOfStance returns the demonstration position of stance, so that an
// overridden stance also changes the text; false for not_evaluated and
// for a value that is not a stance.
func positionOfStance(stance string) (demoPosition, bool) {
	for _, p := range demoPositions() {
		if p.stance == stance {
			return p, true
		}
	}
	return demoPosition{}, false
}

// positionOfName picks the position of an agent by name, the same one on
// every turn, so that a thread of several fake agents shows different
// stances (D-60).
func positionOfName(name string) demoPosition {
	all := demoPositions()
	return all[nameHash(name)%uint32(len(all))]
}

// nameHash is FNV-1a over the code points of name, bit for bit the hash of
// the TypeScript fake; only stability matters.
func nameHash(name string) uint32 {
	h := uint32(0x811c9dc5)
	for _, r := range name {
		h ^= uint32(r) //nolint:gosec // ranging over a string yields non-negative code points
		h *= 0x01000193
	}
	return h
}

// validStance reports whether s is a stance of the output contract.
func validStance(s string) bool {
	_, ok := positionOfStance(s)
	return ok || s == stanceNotEvaluated
}

// buildPair builds the output pair of one turn: the demonstration position
// of this agent plus either a public reply or an abstention, following the
// rules of participation Core states in the prompt. Every marker wins over
// those rules; a stance marker that is not a contract stance is ignored.
// The reply never quotes the slice: a quoted message would carry the names
// of other participants into every answer of the round, and the fake would
// then read its own echo as an address (INV-08).
func buildPair(executor string, m Markers, c promptContext, mode MutualReplyMode, attachmentNotes string) pair {
	assumptions := fakeAssumption
	if attachmentNotes != "" {
		assumptions += " " + attachmentNotes
	}
	name := c.agentName
	if name == "" {
		name = executor
	}
	stance := m.Stance
	if !validStance(stance) {
		stance = ""
	}
	// An overridden stance also chooses the text, so that the reply never
	// contradicts the record (OUTPUT-CONTRACTS, «The link between the two outputs»).
	demo, ok := positionOfStance(stance)
	if !ok {
		demo = positionOfName(name)
	}
	addressedBy := namedBy(c.window, name)
	// [fake:addressee=…] is an explicit request for a reply and keeps driving
	// mutual rounds whatever the configured mode says.
	answers := m.Addressee != "" || repliesInMutualRound(mode, addressedBy != "")
	if m.Abstain || (c.round > 0 && !answers) {
		change := "позиция не изменилась, добавить нечего"
		if c.round == 0 {
			change = "добавить нечего"
		}
		return pair{
			Abstain: true,
			Position: position{
				// An abstention evaluated nothing new; Core's protocol block
				// asks for exactly this pair (prompt.go, «If there is nothing to add»).
				Stance: firstNonEmpty(stance, stanceNotEvaluated), StatementType: demo.statementType,
				Assumptions: assumptions, Change: change,
			},
		}
	}
	var addressee *string
	if to := firstNonEmpty(m.Addressee, addressedBy); to != "" {
		addressee = &to
	}
	change := "позиция не изменилась"
	if c.round == 0 {
		change = "первая оценка в этом цикле"
	}
	return pair{
		PublicReply: &publicReply{
			Addressee: addressee,
			Text:      fmt.Sprintf("%s (fake %s, раунд %d)", demo.reply, executor, c.round),
			Sources:   []string{},
		},
		Position: position{
			Stance: firstNonEmpty(stance, demo.stance), StatementType: demo.statementType,
			Thesis: demo.thesis, Grounds: demo.grounds, Assumptions: assumptions, Unknowns: demo.unknowns,
			RevisionConditions: demo.revisionConditions, Change: change,
		},
	}
}

// repliesInMutualRound applies mode to one mutual round; addressed is
// whether another agent named this agent in the reaction window.
func repliesInMutualRound(mode MutualReplyMode, addressed bool) bool {
	switch mode {
	case ReplyAlways:
		return true
	case ReplyNever:
		return false
	default:
		return addressed
	}
}
