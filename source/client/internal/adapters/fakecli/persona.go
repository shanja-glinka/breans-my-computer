package fakecli

import (
	"encoding/json"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
)

// Prepare-profile answer, ported from persona-preparation.ts of the
// TypeScript fake (IMPL-037 block F): no model runs, but the answer keeps
// the evidence contract Core checks — every claim cites real line indices
// of the chosen author, and most of the axis catalogue stays honestly
// unknown. The shape follows persona.PreparationSchema with every declared
// field present, as a strict provider emits it.

// preparationOutput is the answer of a prepare-profile run.
type preparationOutput struct {
	Utterances  []utterance `json:"utterances"`
	AxisLevels  []axisLevel `json:"axisLevels"`
	UnknownAxes []string    `json:"unknownAxes"`
	Quotes      []int       `json:"quotes"`
}

// axisLevel is one element of the axisLevels array.
type axisLevel struct {
	AxisID          string     `json:"axisId"`
	Level           int        `json:"level"`
	Confidence      string     `json:"confidence"`
	EvidenceIndices []int      `json:"evidenceIndices"`
	Rules           []axisRule `json:"rules"`
}

// axisRule is one conditional level of an axis entry.
type axisRule struct {
	Level           int    `json:"level"`
	Condition       string `json:"condition"`
	EvidenceIndices []int  `json:"evidenceIndices"`
}

// utterance is one observation with its evidence.
type utterance struct {
	Category        string `json:"category"`
	Text            string `json:"text"`
	EvidenceIndices []int  `json:"evidenceIndices"`
	Condition       string `json:"condition"`
}

// framedLine is one "[index] Speaker: text" line of the prompt.
type framedLine struct {
	index         int
	speaker, text string
}

var (
	framedLineRe    = regexp.MustCompile(`^\[(\d+)\]\s(.+?):\s(.*)$`)
	targetHeadingRe = regexp.MustCompile(`##\s*Автор для подражания\s*\n([^\n]+)`)
)

// isPersonaPreparationSchema recognises persona.PreparationSchema: both
// axisLevels and utterances, unlike the pair, the digest and the title.
func isPersonaPreparationSchema(props map[string]json.RawMessage) bool {
	return has(props, "axisLevels") && has(props, "utterances")
}

// parseFramedDialogue reads back the indexed transcript and the chosen
// author exactly as persona.BuildPreparationPrompt wrote them; the author
// is "" when the prompt names none.
func parseFramedDialogue(userPrompt string) (lines []framedLine, target string) {
	for raw := range strings.SplitSeq(userPrompt, "\n") {
		m := framedLineRe.FindStringSubmatch(raw)
		if m == nil {
			continue
		}
		index, err := strconv.Atoi(m[1])
		if err != nil {
			continue
		}
		lines = append(lines, framedLine{index: index, speaker: m[2], text: m[3]})
	}
	if m := targetHeadingRe.FindStringSubmatch(userPrompt); m != nil {
		target = strings.TrimSpace(m[1])
	}
	return lines, target
}

// buildPersonaPreparation builds a deterministic, evidence-linked answer:
// every utterance and axis cites indices of the chosen author's own lines,
// never another participant's; P01 and P05 are always reported unknown so
// the "нет данных" wording stays observable in fake-mode E2E.
func buildPersonaPreparation(userPrompt string) preparationOutput {
	lines, target := parseFramedDialogue(userPrompt)
	indices := []int{}
	total := 0
	for _, l := range lines {
		if l.speaker == target {
			indices = append(indices, l.index)
			// Length in UTF-16 code units, as the TypeScript fake counts it.
			total += len(utf16.Encode([]rune(l.text)))
		}
	}
	out := preparationOutput{Utterances: []utterance{}, AxisLevels: []axisLevel{}, UnknownAxes: []string{"P01", "P05"}, Quotes: slices.Clone(indices[:min(3, len(indices))])}
	if len(indices) == 0 {
		return out
	}
	// An openly heuristic level of S02 (лаконичный—развёрнутый) from the
	// average line length; the fake only needs to be evidence-linked and
	// reproducible.
	level := int(math.Round(float64(total) / float64(len(indices)) / 20))
	level = max(1, min(5, level))
	out.AxisLevels = append(out.AxisLevels, axisLevel{
		AxisID: "S02", Level: level, Confidence: "low (fake executor, heuristic only)", EvidenceIndices: indices, Rules: []axisRule{},
	})
	out.Utterances = append(out.Utterances, utterance{
		Category: "речь", Text: "Отвечает по существу и опирается на конкретный пример (fake-исполнитель без модели).",
		EvidenceIndices: []int{indices[0]}, Condition: "",
	})
	return out
}
