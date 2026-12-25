package agentsheet

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode/utf8"
)

// MaxAnswerMessageBytes bounds the whole text of the message the person sends when the window is answered: the readable markdown and
// the structured block together. It is the size of a text the thread read returns whole (workprojection.MaxThreadTextBytes), so
// the decision can always be read back from the message.
const MaxAnswerMessageBytes = 8 << 10

// MaxWordRunes bounds each of the two words of the interface the message needs.
const MaxWordRunes = 32

// AnswerFence names the block of the structured answer at the end of the message of the person.
const AnswerFence = "breans-sheet-answer"

const (
	fenceOpen  = "\n\n```" + AnswerFence + "\n"
	fenceClose = "\n```"
)

// Answer is the answer of the person to one question of a window, as the client sends it: the chosen labels, the own words of
// «Other» (nil when it is not chosen) and the words of a text question.
type Answer struct {
	// ID is the id of the question.
	ID string
	// Picked are the labels of the chosen options; at most one for a single choice.
	Picked []string
	// Other is «Other» chosen with these words (possibly still empty), or nil when it is not chosen.
	Other *string
	// Text are the words of a text question.
	Text string
}

// Words are the two words of the readable answer that are not the agent's: the interface's dictionary gives them.
type Words struct {
	// Other goes before the own words of «Other» when an option was chosen too.
	Other string
	// Skipped stands for an optional question left without an answer.
	Skipped string
}

// Message is what the person sends when the window is answered: the readable markdown, the structured payload for the agent and the
// text of the message that holds both.
type Message struct {
	// Markdown is the readable answer: a paragraph per question, its short name in bold, a dash and the answer.
	Markdown string
	// Payload is the structured answer, {"sheetId", "answers"} with the answers by question id in the order of the questions.
	Payload []byte
	// Text is the markdown and the payload in a closing block; it is the text of the message in the thread, which the agent reads.
	Text string
}

// AnswerCode says why an answer was refused.
type AnswerCode string

// The codes of a refused answer.
const (
	// AnswerUnknownQuestion names a question the window does not have.
	AnswerUnknownQuestion AnswerCode = "unknown_question"
	// AnswerDuplicate answers one question twice.
	AnswerDuplicate AnswerCode = "duplicate_answer"
	// AnswerUnknownOption chooses a label that is not an option of the question.
	AnswerUnknownOption AnswerCode = "unknown_option"
	// AnswerTooManyPicked chooses more than one option of a single choice, or the same option twice.
	AnswerTooManyPicked AnswerCode = "too_many_picked"
	// AnswerNotAllowed gives what the type of the question does not take: words to a choice, a choice to a text question.
	AnswerNotAllowed AnswerCode = "not_allowed"
	// AnswerOtherNotAllowed chooses «Other» of a question that does not offer it, or together with an option of a single choice.
	AnswerOtherNotAllowed AnswerCode = "other_not_allowed"
	// AnswerOtherEmpty chooses «Other» with no words.
	AnswerOtherEmpty AnswerCode = "other_empty"
	// AnswerRequired leaves a required question unanswered.
	AnswerRequired AnswerCode = "required"
	// AnswerTooLong gives own words over the limit of an answer.
	AnswerTooLong AnswerCode = "too_long"
	// AnswerNotText gives words that are not storable text.
	AnswerNotText AnswerCode = "not_text"
	// AnswerSecretNotHere gives an answer to a secret question: its value goes only through the login relay, never through the answer
	// of a window, so it can never become part of a message.
	AnswerSecretNotHere AnswerCode = "secret_not_here"
)

// AnswerProblem is one refusal: what is wrong with the answer to which question.
type AnswerProblem struct {
	// QuestionID is the question, "" for a problem of the whole answer.
	QuestionID string
	// Code says what is wrong.
	Code AnswerCode
}

// ErrAnswerInvalid is the answer that does not fit the window; the error carries every problem.
var ErrAnswerInvalid = errors.New("agentsheet: the answer does not fit the window")

// AnswerError is [ErrAnswerInvalid] with the problems found.
type AnswerError struct{ Problems []AnswerProblem }

// Error lists the problems.
func (e *AnswerError) Error() string {
	parts := make([]string, len(e.Problems))
	for i, p := range e.Problems {
		parts[i] = fmt.Sprintf("%s (%s)", p.Code, p.QuestionID)
	}
	return ErrAnswerInvalid.Error() + ": " + strings.Join(parts, ", ")
}

// Is makes the error match [ErrAnswerInvalid].
func (e *AnswerError) Is(target error) bool { return target == ErrAnswerInvalid }

// ErrAnswerTooLarge is the answer whose message is over [MaxAnswerMessageBytes].
var ErrAnswerTooLarge = errors.New("agentsheet: the answer is too large")

// ErrWords is a word of the interface that is empty, too long or over one line.
var ErrWords = errors.New("agentsheet: the words of the answer are not one short line")

func trimmed(s string) string { return strings.TrimSpace(s) }

func answered(q Block, a Answer) bool {
	if q.Type == TypeText {
		return trimmed(a.Text) != ""
	}
	return len(a.Picked) > 0 || (a.Other != nil && trimmed(*a.Other) != "")
}

// Normalize checks the answers against the window as the client's own check does (the mirror of `sheetProblems`) and returns them in
// the order of the questions, one per question, the unanswered optional ones absent; the chosen options of a multiple choice come in
// the order of the options. A secret question takes no answer here ([AnswerSecretNotHere]) and is never counted as required. The error is an
// [*AnswerError] with every problem.
func (s Sheet) Normalize(in []Answer) ([]Answer, error) {
	var problems []AnswerProblem
	byID := map[string]Answer{}
	for _, a := range in {
		if _, ok := s.question(a.ID); !ok {
			problems = append(problems, AnswerProblem{QuestionID: a.ID, Code: AnswerUnknownQuestion})
			continue
		}
		if _, dup := byID[a.ID]; dup {
			problems = append(problems, AnswerProblem{QuestionID: a.ID, Code: AnswerDuplicate})
			continue
		}
		byID[a.ID] = a
	}
	for _, a := range in {
		if q, ok := s.question(a.ID); ok && q.Type == TypeSecret {
			problems = append(problems, AnswerProblem{QuestionID: a.ID, Code: AnswerSecretNotHere})
		}
	}
	var out []Answer
	for _, q := range s.Questions() {
		if q.Type == TypeSecret {
			continue
		}
		a := byID[q.ID]
		a.ID = q.ID
		bad := func(code AnswerCode) { problems = append(problems, AnswerProblem{QuestionID: q.ID, Code: code}) }
		before := len(problems)
		if q.Type == TypeText {
			if len(a.Picked) > 0 || a.Other != nil {
				bad(AnswerNotAllowed)
			}
			if !storable(a.Text) {
				bad(AnswerNotText)
			} else if utf8.RuneCountInString(a.Text) > MaxAnswerRunes {
				bad(AnswerTooLong)
			}
		} else {
			if a.Text != "" {
				bad(AnswerNotAllowed)
			}
			a.Picked = s.normalizePicked(q, a.Picked, bad)
			if a.Other != nil {
				switch {
				case !q.Other || (q.Type == TypeSingle && len(a.Picked) > 0):
					bad(AnswerOtherNotAllowed)
				case !storable(*a.Other):
					bad(AnswerNotText)
				case trimmed(*a.Other) == "":
					bad(AnswerOtherEmpty)
				case utf8.RuneCountInString(*a.Other) > MaxAnswerRunes:
					bad(AnswerTooLong)
				}
			}
		}
		if len(problems) == before && q.Required && !answered(q, a) {
			bad(AnswerRequired)
		}
		if len(problems) == before && answered(q, a) {
			out = append(out, a)
		}
	}
	if len(problems) > 0 {
		return nil, &AnswerError{Problems: problems}
	}
	return out, nil
}

func (s Sheet) question(id string) (Block, bool) {
	for _, b := range s.Blocks {
		if b.Kind == KindQuestion && b.ID == id {
			return b, true
		}
	}
	return Block{}, false
}

// normalizePicked checks the chosen labels and puts them in the order of the options.
func (s Sheet) normalizePicked(q Block, picked []string, bad func(AnswerCode)) []string {
	if len(picked) == 0 {
		return nil
	}
	if q.Type == TypeSingle && len(picked) > 1 {
		bad(AnswerTooManyPicked)
		return nil
	}
	chosen := map[string]bool{}
	for _, label := range picked {
		if !slices.ContainsFunc(q.Options, func(o Option) bool { return o.Label == label }) {
			bad(AnswerUnknownOption)
			return nil
		}
		if chosen[label] {
			bad(AnswerTooManyPicked)
			return nil
		}
		chosen[label] = true
	}
	ordered := make([]string, 0, len(picked))
	for _, o := range q.Options {
		if chosen[o.Label] {
			ordered = append(ordered, o.Label)
		}
	}
	return ordered
}

// normalizeLineEndings turns every line ending the markdown knows (CRLF, CR) into LF, so a lone carriage return cannot start a line
// of its own inside a table row.
func normalizeLineEndings(text string) string {
	return strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
}

// jsSpace is what a JavaScript regular expression's \s matches: the client's escaping stops at the same leading space.
func jsSpace(r rune) bool {
	switch {
	case r >= 0x09 && r <= 0x0d, r == ' ', r == 0xa0, r == 0x1680, r >= 0x2000 && r <= 0x200a, r == 0x2028, r == 0x2029, r == 0x202f, r == 0x205f, r == 0x3000, r == 0xfeff:
		return true
	}
	return false
}

const inlineSpecial = "\\`*_[]<>|~&"

// EscapeMarkdownText is the person's own words, safe inside a paragraph of markdown: punctuation that would format is escaped, and a
// line that would start a heading, a quote or a list is escaped at its start. Every escape is a backslash before ASCII punctuation,
// which CommonMark reads as the literal character. It is the mirror of `escapeMarkdownText` of the client.
func EscapeMarkdownText(text string) string {
	var b strings.Builder
	text = normalizeLineEndings(text)
	runes := []rune(text)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		switch {
		case r < utf8.RuneSelf && strings.ContainsRune(inlineSpecial, r):
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == '+':
			j := i
			for j < len(runes) && runes[j] == '+' {
				j++
			}
			if j-i >= 2 {
				// A run of plus signs is underline in the dialect: every plus of it is escaped; a single plus is plain text.
				for ; i < j; i++ {
					b.WriteString("\\+")
				}
				i--
			} else {
				b.WriteRune(r)
			}
		default:
			b.WriteRune(r)
		}
	}
	lines := strings.Split(b.String(), "\n")
	for i, line := range lines {
		lines[i] = escapeLineStart(line)
	}
	return strings.Join(lines, "\n")
}

// escapeLineStart escapes the mark that would start a block when it stands at the start of a line: a heading, a quote, a list, a
// rule, a numbered item. A numbered item is escaped at its dot or bracket, since a backslash before a digit would stay in the text.
func escapeLineStart(line string) string {
	runes := []rune(line)
	i := 0
	for i < len(runes) && jsSpace(runes[i]) {
		i++
	}
	if i == len(runes) {
		return line
	}
	switch runes[i] {
	case '#', '>', '+', '=', '-':
		return string(runes[:i]) + "\\" + string(runes[i:])
	}
	j := i
	for j < len(runes) && runes[j] >= '0' && runes[j] <= '9' {
		j++
	}
	if j > i && j < len(runes) && (runes[j] == '.' || runes[j] == ')') {
		return string(runes[:j]) + "\\" + string(runes[j:])
	}
	return line
}

// answerWords is the answer in words: the chosen labels, then the own words; ("", "") when nothing was answered.
func answerWords(q Block, a Answer, w Words) (text, own string) {
	if q.Type == TypeText {
		own = normalizeLineEndings(trimmed(a.Text))
		return own, own
	}
	if a.Other != nil {
		own = normalizeLineEndings(trimmed(*a.Other))
	}
	parts := make([]string, 0, len(a.Picked)+1)
	for _, label := range a.Picked {
		parts = append(parts, normalizeLineEndings(label))
	}
	if own != "" {
		if len(a.Picked) > 0 {
			parts = append(parts, w.Other+": "+own)
		} else {
			parts = append(parts, own)
		}
	}
	return strings.Join(parts, ", "), own
}

const (
	hardBreak  = "\\\n"
	answerDash = " — "
)

func checkWord(word string) error {
	if trimmed(word) != word || word == "" || utf8.RuneCountInString(word) > MaxWordRunes || strings.ContainsAny(word, "\n\r") || !utf8.ValidString(word) || !storable(word) {
		return ErrWords
	}
	return nil
}

// Compose builds the message the person sends when the window sheetID is answered (spec 09 `4.3 item 4, `10.3): the readable markdown —
// a paragraph per question, its short name in bold, a dash and the answer (`**Period** — Quarter`), never a table — and the structured
// payload by question id, in a closing block of the same text, which the agent reads in its history. The person's words are escaped,
// so nothing they wrote formats the message; the labels of the options are the agent's words and are escaped the same way. A secret
// question is left out of the message entirely: its value is never composed into text or payload. The
// answers are checked first ([Sheet.Normalize]): a refusal names every problem; a message over [MaxAnswerMessageBytes] is
// [ErrAnswerTooLarge].
func (s Sheet) Compose(sheetID string, in []Answer, w Words) (Message, error) {
	if err := errors.Join(checkWord(w.Other), checkWord(w.Skipped)); err != nil {
		return Message{}, ErrWords
	}
	ordered, err := s.Normalize(in)
	if err != nil {
		return Message{}, err
	}
	byID := map[string]Answer{}
	for _, a := range ordered {
		byID[a.ID] = a
	}
	var lines []string
	var payload bytes.Buffer
	payload.WriteString("{\"sheetId\":")
	id := marshal(sheetID)
	payload.Write(id)
	payload.WriteString(",\"answers\":{")
	first := true
	for _, q := range s.Questions() {
		if q.Type == TypeSecret {
			continue
		}
		a, has := byID[q.ID]
		answer := "*" + EscapeMarkdownText(w.Skipped) + "*"
		if has {
			text, own := answerWords(q, a, w)
			answer = strings.Join(strings.Split(EscapeMarkdownText(text), "\n"), hardBreak)
			if !first {
				payload.WriteByte(',')
			}
			first = false
			key := marshal(q.ID)
			payload.Write(key)
			payload.WriteByte(':')
			payload.Write(payloadOf(q, a, own))
		}
		lines = append(lines, "**"+EscapeMarkdownText(q.Header)+"**"+answerDash+answer)
	}
	payload.WriteString("}}")
	markdown := strings.Join(lines, "\n\n")
	text := markdown + fenceOpen + payload.String() + fenceClose
	if len(text) > MaxAnswerMessageBytes {
		return Message{}, ErrAnswerTooLarge
	}
	return Message{Markdown: markdown, Payload: payload.Bytes(), Text: text}, nil
}

func payloadOf(q Block, a Answer, own string) []byte {
	if q.Type == TypeText {
		return marshal(struct {
			Text string `json:"text"`
		}{Text: own})
	}
	picked := a.Picked
	if picked == nil {
		picked = []string{}
	}
	return marshal(struct {
		Picked []string `json:"picked"`
		Other  string   `json:"other,omitempty"`
	}{Picked: picked, Other: own})
}

// StoredAnswers is what the structured block of a message holds, read back: the window it answers and the answers by question id.
type StoredAnswers struct {
	// SheetID is the window the message answers.
	SheetID string
	// Answers are the answers in no particular order; [Sheet.Normalize] puts them in the order of the questions and checks them.
	Answers []Answer
}

// Split separates the structured block from the end of the text of a message of the person: the readable part and the answers it
// carries. ok is false for a text without a well-formed block (the closing block must be the very end of the text, hold one line of
// JSON and name its window), which is then an ordinary text.
func Split(text string) (readable string, stored StoredAnswers, ok bool) {
	at := strings.LastIndex(text, fenceOpen)
	if at < 0 || !strings.HasSuffix(text, fenceClose) {
		return text, StoredAnswers{}, false
	}
	body := text[at+len(fenceOpen) : len(text)-len(fenceClose)]
	if body == "" || strings.ContainsAny(body, "\n\r") {
		return text, StoredAnswers{}, false
	}
	var raw struct {
		SheetID *string                    `json:"sheetId"`
		Answers map[string]json.RawMessage `json:"answers"`
	}
	dec := json.NewDecoder(strings.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&raw); err != nil || raw.SheetID == nil || *raw.SheetID == "" || raw.Answers == nil {
		return text, StoredAnswers{}, false
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return text, StoredAnswers{}, false
	}
	stored.SheetID = *raw.SheetID
	for id, value := range raw.Answers {
		var one struct {
			Picked []string `json:"picked"`
			Other  *string  `json:"other"`
			Text   *string  `json:"text"`
		}
		d := json.NewDecoder(bytes.NewReader(value))
		d.DisallowUnknownFields()
		if err := d.Decode(&one); err != nil {
			return text, StoredAnswers{}, false
		}
		a := Answer{ID: id, Picked: one.Picked, Other: one.Other}
		if one.Text != nil {
			a.Text = *one.Text
		}
		stored.Answers = append(stored.Answers, a)
	}
	slices.SortFunc(stored.Answers, func(x, y Answer) int { return strings.Compare(x.ID, y.ID) })
	return text[:at], stored, true
}

// marshal encodes v as one line of JSON without the HTML escapes of `json.Marshal` (the agent reads this text, and `<` stays `<`). The
// values are strings, booleans and lists of them, which the encoder cannot refuse.
func marshal(v any) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
}
