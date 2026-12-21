package fakecli

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
)

// Ambient digest, ported from ambient-digest.ts of the TypeScript fake.
// Core sends the positions of a thread as one line per participant
// (internal/app/opinion/prompt.go) and a schema with a single digest string.
// The block is read back and turned into a short Russian observation by a
// template: who holds which stance, what the disagreement is about, what
// changed, what stays unknown and who is in the minority (ALG-05 шаг 8,
// D-60). The fake repeats the stored fields, says openly that no model wrote
// the text (INV-13), never names a winner and never recommends anything
// (INV-10).

// digestMaxLength is the bound of the digest schema of Core
// (opinion.MaxDigestLength).
const digestMaxLength = 1200

// digestOutput is the answer of a digest run.
type digestOutput struct {
	Digest string `json:"digest"`
}

// digestParticipant is one participant line of the digest prompt.
type digestParticipant struct {
	// stance is a stance token of the output contract, or abstained.
	stance string
	name   string
	// thesis, unknowns and change are "" when the record states none.
	thesis, unknowns, change string
	// abstainedLastRound is whether the newest attempt was an abstention.
	abstainedLastRound bool
}

const (
	// emptyField is the value Core writes for an empty field of a record.
	emptyField = "—"
	// abstainedNote marks an abstention in the newest round.
	abstainedNote = "(в последнем раунде воздержался)"
)

var (
	participantLineRe = regexp.MustCompile(`^-\s+\[([a-z_]+)\]\s+(.+)$`)
	statedHeadRe      = regexp.MustCompile(`^(.+?),\s+раунд\s+\d+,\s+версий\s+\d+`)
	abstainedHeadRe   = regexp.MustCompile(`^(.+?)\s+—\s+позиции не заявлял`)
)

// stanceOrder is the order the stances appear in, so the text is stable.
func stanceOrder() []string {
	return []string{"supports", "supports_conditionally", "objects", "insufficient_data", "not_evaluated", "abstained"}
}

// stanceLabel is the Russian name of a stance as the digest shows it.
func stanceLabel(stance string) string {
	switch stance {
	case "supports":
		return "поддерживают"
	case "supports_conditionally":
		return "поддерживают условно"
	case "objects":
		return "возражают"
	case "insufficient_data":
		return "считают данные недостаточными"
	case "not_evaluated":
		return "не дали оценки"
	case "abstained":
		return "не заявили позиции"
	default:
		return stance
	}
}

// isDigestSchema recognises the digest schema of Core (D-60): a digest
// property, unlike the output pair and the naming schema.
func isDigestSchema(props map[string]json.RawMessage) bool {
	return has(props, "digest") && !has(props, "position") && !has(props, "title")
}

// readDigestParticipants reads the participant block of the digest prompt
// in the order Core wrote it.
func readDigestParticipants(userPrompt string) []digestParticipant {
	var out []digestParticipant
	for line := range strings.SplitSeq(userPrompt, "\n") {
		m := participantLineRe.FindStringSubmatch(strings.TrimSpace(line))
		if m == nil {
			continue
		}
		if p, ok := readParticipant(m[1], m[2]); ok {
			out = append(out, p)
		}
	}
	return out
}

// readParticipant reads one participant line after its stance was cut off.
func readParticipant(stance, rest string) (digestParticipant, bool) {
	fields := strings.Split(rest, " | ")
	if m := statedHeadRe.FindStringSubmatch(fields[0]); m != nil {
		return digestParticipant{
			stance: stance, name: strings.TrimSpace(m[1]),
			thesis: fieldOf(fields, "Тезис"), unknowns: fieldOf(fields, "Неизвестные"), change: fieldOf(fields, "Изменение"),
			abstainedLastRound: strings.Contains(rest, abstainedNote),
		}, true
	}
	if m := abstainedHeadRe.FindStringSubmatch(fields[0]); m != nil {
		return digestParticipant{stance: stance, name: strings.TrimSpace(m[1]), abstainedLastRound: true}, true
	}
	return digestParticipant{}, false
}

// fieldOf picks one "Название: значение" field of a participant line; ""
// when it is absent or empty.
func fieldOf(fields []string, name string) string {
	prefix := name + ": "
	for _, f := range fields {
		if !strings.HasPrefix(f, prefix) {
			continue
		}
		value := strings.TrimSpace(strings.Replace(f[len(prefix):], abstainedNote, "", 1))
		if value == emptyField {
			return ""
		}
		return value
	}
	return ""
}

// buildDigest builds the digest of one run from the positions in its
// prompt, never longer than [digestMaxLength] characters.
func buildDigest(userPrompt string) digestOutput {
	ps := readDigestParticipants(userPrompt)
	if len(ps) == 0 {
		return digestOutput{Digest: "Позиций в этом треде пока нет: выжимать нечего. Текст составлен fake-исполнителем без модели."}
	}
	var sentences []string
	for _, s := range []string{
		positionsSentence(ps), disagreementSentence(ps), changesSentence(ps), unknownsSentence(ps), minoritySentence(ps),
		"Текст составлен fake-исполнителем без модели: он пересказывает служебные записи и ничего не решает.",
	} {
		if s != "" {
			sentences = append(sentences, s)
		}
	}
	return digestOutput{Digest: cutText(strings.Join(sentences, " "), digestMaxLength)}
}

// namesOf lists the names of the participants holding stance.
func namesOf(ps []digestParticipant, stance string) []string {
	var names []string
	for _, p := range ps {
		if p.stance == stance {
			names = append(names, p.name)
		}
	}
	return names
}

// positionsSentence says who holds which stance.
func positionsSentence(ps []digestParticipant) string {
	var parts []string
	for _, stance := range stanceOrder() {
		if names := namesOf(ps, stance); len(names) > 0 {
			parts = append(parts, strings.Join(names, ", ")+" "+stanceLabel(stance))
		}
	}
	return "Позиции: " + strings.Join(parts, "; ") + "."
}

// disagreementSentence names the distinct theses, each with the
// participants stating it; "" when no thesis is stated.
func disagreementSentence(ps []digestParticipant) string {
	var theses []string
	byThesis := map[string][]string{}
	for _, p := range ps {
		if p.thesis == "" {
			continue
		}
		if _, seen := byThesis[p.thesis]; !seen {
			theses = append(theses, p.thesis)
		}
		byThesis[p.thesis] = append(byThesis[p.thesis], p.name)
	}
	if len(theses) == 0 {
		return ""
	}
	listed := make([]string, 0, len(theses))
	for _, t := range theses {
		listed = append(listed, "«"+t+"» ("+strings.Join(byThesis[t], ", ")+")")
	}
	if len(theses) == 1 {
		return "Общий тезис один: " + listed[0] + "."
	}
	return "Предмет расхождения — разные тезисы: " + strings.Join(listed, "; ") + "."
}

// changesSentence says which positions changed and who abstained in the
// newest round; "" when neither happened.
func changesSentence(ps []digestParticipant) string {
	var changed, silent, parts []string
	for _, p := range ps {
		if isChange(p.change) {
			changed = append(changed, p.name+": "+p.change)
		}
		if p.abstainedLastRound {
			silent = append(silent, p.name)
		}
	}
	if len(changed) > 0 {
		parts = append(parts, "Изменения позиций: "+strings.Join(changed, "; ")+".")
	}
	if len(silent) > 0 {
		parts = append(parts, "В последнем раунде воздержались: "+strings.Join(silent, ", ")+" — молчание не означает согласия.")
	}
	return strings.Join(parts, " ")
}

// isChange reports whether change describes a revision at all: a first
// assessment and an unchanged position are not changes, and listing them
// would invent a movement that did not happen (INV-09).
func isChange(change string) bool {
	if change == "" {
		return false
	}
	lower := strings.ToLower(change)
	for _, prefix := range []string{"позиция не изменилась", "первая оценка", "нет прежней версии", "no previous version"} {
		if strings.HasPrefix(lower, prefix) {
			return false
		}
	}
	return true
}

// unknownsSentence lists the distinct unknowns the records name; "" when
// none are stated.
func unknownsSentence(ps []digestParticipant) string {
	var unknowns []string
	for _, p := range ps {
		if p.unknowns != "" && !slices.Contains(unknowns, p.unknowns) {
			unknowns = append(unknowns, p.unknowns)
		}
	}
	if len(unknowns) == 0 {
		return ""
	}
	return "Неизвестные и пробелы: " + strings.Join(unknowns, "; ") + "."
}

// minoritySentence names the smallest stance group, kept visible on purpose
// (INV-11); "" when everybody holds the same stance.
func minoritySentence(ps []digestParticipant) string {
	var smallest []string
	var smallestStance string
	groups := 0
	for _, stance := range stanceOrder() {
		names := namesOf(ps, stance)
		if len(names) == 0 {
			continue
		}
		groups++
		if smallest == nil || len(names) < len(smallest) {
			smallest, smallestStance = names, stance
		}
	}
	if groups < 2 {
		return ""
	}
	return "Меньшинство: " + strings.Join(smallest, ", ") + " (" + stanceLabel(smallestStance) + "); оно сохраняется как есть."
}
