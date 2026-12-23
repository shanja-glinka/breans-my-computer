package persona

import (
	"crypto/sha256"
	_ "embed" // the card generator text is a file of this package, embedded byte for byte
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// CardGeneratorRevision is the version of the card generator text and of the instruction that goes with it (D-170 item 2). It is part of
// [CardDigest], so a new generator text makes every stored digest differ and the cards of the old one are rewritten, never reused.
const CardGeneratorRevision = "7"

// Bounds of a personality card in runes (D-170 item 2): the generator asks for up to 2400 characters, the check accepts what a good
// card of the lab came to and refuses a stub or an essay. They are also the bounds the storage layer holds.
const (
	// MinCardLength is the shortest accepted card in runes.
	MinCardLength = 800
	// MaxCardLength is the longest accepted card in runes.
	MaxCardLength = 3600
)

// MaxCardAgentWords bounds the words of one agent line in the examples of a card: the length of the examples is the length of the
// agent's replies in a conversation.
const MaxCardAgentWords = 30

// cardMiddleLevel is the level of an axis that says nothing about the character: the defined middle behaviour (05-TRAITS.md §1).
const cardMiddleLevel = 3

const cardSystem = "Ты аккуратный редактор-писатель. Отвечай только запрошенным текстом."

// cardNoDescription stands for a blank description of the owner in the generator input.
const cardNoDescription = "(описания нет)"

// cardGeneratorText is the generator text with the places {DESC} and {TRAITS}, kept as written in the lab (it says «seven parts»
// and lists six: the wording was validated as it is and is not corrected here).
//
//go:embed card_generator.txt
var cardGeneratorText string

// CardRequest returns the system and user texts of the card generator call for the owner's description and the traits (D-170 item 2): the
// generator text with the description and the trait lines of [CardTraitLines] put in. The caller applies [Traits.WithoutProfile]
// the way the prompt assembler does before it asks. The description goes in as stored, byte for byte; blankness is tested on its trimmed
// value, and a blank description is passed as «(no description)».
func CardRequest(description string, t Traits) (system, user string) {
	desc := cardDescription(description)
	if desc == "" {
		desc = cardNoDescription
	}
	// One pass: a placeholder inside the description is the owner's text, not a place to fill.
	user = strings.NewReplacer("{DESC}", desc, "{TRAITS}", strings.Join(CardTraitLines(t), "\n")).Replace(cardGeneratorText)
	return cardSystem, user
}

// CardTraitLines returns the trait lines the card generator reads, in catalogue order, from the traits as [Compile] would read them
// (inheritance resolved from the pinned profile). An axis with a base level other than the middle gives
// «- <axis title>: <label>. <behaviour>»; every conditional rule, at any level, gives «- <axis title>, under the condition «<condition>»:
// <label>. <behaviour>». The text is the catalogue's own, not the revision-5 wording, and the operator's condition is untouched.
// Unset axes, unknown axes without rules and middle-level axes give nothing.
func CardTraitLines(t Traits) []string {
	t = resolveInherited(t)
	var lines []string
	for _, a := range NewCatalog().Axes {
		v, ok := t.Axes[a.ID]
		if !ok {
			continue
		}
		// An unset axis and an inherited one without a pinned profile say nothing; an unknown base has no line of its own.
		if v.State != StateLevel && v.State != StateUnknown {
			continue
		}
		if v.State == StateLevel && v.Level != cardMiddleLevel {
			if an, ok := a.Anchor(v.Level); ok {
				lines = append(lines, fmt.Sprintf("- %s: %s. %s", a.Title, an.Label, an.Behavior))
			}
		}
		for _, r := range v.Rules {
			if an, ok := a.Anchor(r.Level); ok {
				lines = append(lines, fmt.Sprintf("- %s, в условии «%s»: %s. %s", a.Title, r.Condition, an.Label, an.Behavior))
			}
		}
	}
	return lines
}

// cardDescription is the description of the owner as the card sees it: the stored text untouched, or "" when it is blank.
func cardDescription(description string) string {
	if strings.TrimSpace(description) == "" {
		return ""
	}
	return description
}

// cardDerivedLines reports whether some trait line of a card comes from a value the pinned profile supplied (an inherited axis, or a
// value of [OriginDerived]): such a line says what a profile said, not what the owner chose.
func cardDerivedLines(t Traits) bool {
	t = resolveInherited(t)
	for _, a := range NewCatalog().Axes {
		v, ok := t.Axes[a.ID]
		if !ok || (!v.Inherited && v.Origin != OriginDerived) {
			continue
		}
		if len(CardTraitLines(Traits{Axes: map[AxisID]Value{a.ID: v}})) > 0 {
			return true
		}
	}
	return false
}

// NeedsCard reports whether the traits give the card generator anything to work from: at least one line of [CardTraitLines]. A
// version without such a line gets no card and stays on revision 5 (D-170 item 3).
func NeedsCard(t Traits) bool { return len(CardTraitLines(t)) > 0 }

// CardDigest returns the stable hex digest of the inputs a card is written from: the generator revision, the description as the
// generator reads it and the trait lines. Strong language, the mode, the name and the role are not part of it: a card does not depend
// on them, so changing them keeps the card (D-170 item 3). When any trait line comes from a value the pinned profile supplied, the digest
// also covers profileID, so a card written from a profile's values is never taken for the same inputs without that profile or with
// another one: the same lines given by hand and inherited make two digests.
func CardDigest(description string, t Traits, profileID string) string {
	h := sha256.New()
	parts := append([]string{CardGeneratorRevision, cardDescription(description)}, CardTraitLines(t)...)
	if cardDerivedLines(t) {
		parts = append(parts, "profile:"+profileID)
	}
	for _, part := range parts {
		_, _ = fmt.Fprintf(h, "%d:%s\n", len(part), part) // a hash never fails to write
	}
	return hex.EncodeToString(h.Sum(nil))
}

// CardError is the refusal of [ValidateCard]: Code is a short stable reason the generator loop can log and count.
type CardError struct {
	Code string
}

// Error describes the refusal.
func (e *CardError) Error() string { return "personality card refused: " + e.Code }

// Reason codes of [CardError].
const (
	// CardTooShort is a card below [MinCardLength] runes.
	CardTooShort = "too_short"
	// CardTooLong is a card above [MaxCardLength] runes.
	CardTooLong = "too_long"
	// CardPartsOrder is a part label that is missing, repeated or out of order.
	CardPartsOrder = "parts"
	// CardMarkup is a heading, bold text or a code fence («```», «~~~»).
	CardMarkup = "markup"
	// CardBanned is an explicit prohibition the card must not state: «may not», «forbidden», «must not…», «never» (the Russian words) at the start of a word,
	// an imperative one (the Russian for «do not joke», «say», «mention», «use», «write», «do», «answer», «discuss» at the
	// start of a sentence or line), «avoid…» and «refrain».
	CardBanned = "ban"
	// CardForbiddenWord is a word the card must not use about the agent: the Russian for «AI», «model» in any form, «assistant…», «limited…».
	CardForbiddenWord = "word"
	// CardExamples is an examples part that is not made of pairs, or has an agent line above [MaxCardAgentWords] words.
	CardExamples = "examples"
)

// cardLabels returns the six parts of a card, each at the start of a line, in this order.
func cardLabels() []string {
	return []string{"Портрет.", "Чего ты добиваешься.", "Мера.", "Как ты поступаешь.", "Примеры.", "Случай."}
}

// cardExamplesPart is the index of «Examples.» in [cardLabels]; the part runs up to «Case.», the next one.
const cardExamplesPart = 4

var (
	cardWordAI     = regexp.MustCompile(`(^|[^\p{L}\p{N}_])ИИ($|[^\p{L}\p{N}_])`)
	cardWordPrefix = regexp.MustCompile(`(?i)(^|[^\p{L}\p{N}_])(модел|ассистент|ограничен)`)
	// cardBanPhrasing is what the generator itself is told not to write: a prohibition instead of a trait.
	cardBanPhrasing = regexp.MustCompile(`(?i)(^|[^\p{L}\p{N}_])(нельзя|запрещено|не\s+долж(?:ен|на|но|ны)|никогда\s+не)`)
	// cardBanImperative is a prohibition addressed to the agent in the imperative. «Do not <verb>» cannot be enumerated, so the common forms
	// are refused where a sentence or a line starts (a dialogue line starts with «— » and is no sentence of the card); «avoid» and
	// «refrain» are prohibitions wherever a word starts.
	cardBanImperative = regexp.MustCompile(`(?im)(?:^|[.!?…:;])\s*не\s+(?:шути|говори|упоминай|используй|пиши|делай|отвечай|обсуждай)(?:те)?(?:[^\p{L}\p{N}_]|$)|(?:^|[^\p{L}\p{N}_])(?:избегай|воздержись)`)
)

// ValidateCard checks the form of a generated card (D-170 item 2) and returns the trimmed text, or a *[CardError]. The card has the six
// labels «Portrait.», «What you want.», «Measure.», «How you act.», «Examples.», «Case.» (in Russian), each at the start of a line, once, in
// this order; it is [MinCardLength]–[MaxCardLength] runes; it has no heading, bold text («**», «__») or code fence; it names the agent neither
// «AI», nor «model», «assistant», «limited…»; it states no prohibition («may not», «forbidden», «must not…», «never» (the Russian words)); and the lines of «Examples.» come in pairs that start with «— » (the person, then the
// agent), every agent line with at most [MaxCardAgentWords] words.
func ValidateCard(text string) (string, error) {
	text = strings.TrimSpace(text)
	if n := utf8.RuneCountInString(text); n < MinCardLength {
		return "", &CardError{Code: CardTooShort}
	} else if n > MaxCardLength {
		return "", &CardError{Code: CardTooLong}
	}
	lines := strings.Split(text, "\n")
	at, err := cardLabelLines(lines)
	if err != nil {
		return "", err
	}
	for _, l := range lines {
		if strings.HasPrefix(strings.TrimSpace(l), "#") || strings.Contains(l, "```") || strings.Contains(l, "~~~") {
			return "", &CardError{Code: CardMarkup}
		}
	}
	if strings.Contains(text, "**") || strings.Contains(text, "__") {
		return "", &CardError{Code: CardMarkup}
	}
	if cardBanPhrasing.MatchString(text) || cardBanImperative.MatchString(text) {
		return "", &CardError{Code: CardBanned}
	}
	if cardWordAI.MatchString(text) || cardWordPrefix.MatchString(text) {
		return "", &CardError{Code: CardForbiddenWord}
	}
	if err := cardExamples(lines, at[cardExamplesPart], at[cardExamplesPart+1]); err != nil {
		return "", err
	}
	return text, nil
}

// cardLabelLines returns the line index of each label of [cardLabels]; a label that is missing, repeated or out of order is a
// [CardPartsOrder] refusal.
func cardLabelLines(lines []string) ([]int, error) {
	labels := cardLabels()
	at := make([]int, len(labels))
	for i, label := range labels {
		at[i] = -1
		for n, l := range lines {
			if !strings.HasPrefix(l, label) {
				continue
			}
			if at[i] != -1 {
				return nil, &CardError{Code: CardPartsOrder}
			}
			at[i] = n
		}
		if at[i] == -1 || (i > 0 && at[i] <= at[i-1]) {
			return nil, &CardError{Code: CardPartsOrder}
		}
	}
	return at, nil
}

// cardExamples checks the examples part: from the label line to the line of the next part, the non-blank lines (what follows the label
// on its own line included) are pairs «— person» / «— agent», and an agent line has at most [MaxCardAgentWords] words.
func cardExamples(lines []string, from, to int) error {
	var spoken []string
	if rest := strings.TrimSpace(strings.TrimPrefix(lines[from], cardLabels()[cardExamplesPart])); rest != "" {
		spoken = append(spoken, rest)
	}
	for _, l := range lines[from+1 : to] {
		if l = strings.TrimSpace(l); l != "" {
			spoken = append(spoken, l)
		}
	}
	if len(spoken) == 0 || len(spoken)%2 != 0 {
		return &CardError{Code: CardExamples}
	}
	for i, l := range spoken {
		if !strings.HasPrefix(l, "— ") {
			return &CardError{Code: CardExamples}
		}
		if i%2 == 1 && len(strings.Fields(strings.TrimPrefix(l, "— "))) > MaxCardAgentWords {
			return &CardError{Code: CardExamples}
		}
	}
	return nil
}
