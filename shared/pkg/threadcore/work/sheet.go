package work

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"
)

// maxSummaryQuestionRunes bounds the words of one question in the summary of a window.
const maxSummaryQuestionRunes = 120

// questionAsked is the question as the agent that asked it reads it in its history: its text and, when it opened a window for the
// person (D-183), a short account of the window — the title and the short name and words of each of its questions. The answer that
// follows is the message of the person, whose last block holds the structured answers (spec 09 `4.3 item 4).
func questionAsked(q Question) string {
	if q.Sheet == "" {
		return q.Text
	}
	summary := sheetSummary(q.Sheet)
	if summary == "" {
		return q.Text
	}
	return q.Text + "\n" + summary
}

// sheetSummary reads the title and the questions out of the stored specification of a window; "" when it cannot be read, which the
// history then shows without it.
func sheetSummary(sheet string) string {
	var spec struct {
		Title  string `json:"title"`
		Blocks []struct {
			Kind   string `json:"kind"`
			ID     string `json:"id"`
			Header string `json:"header"`
			Text   string `json:"text"`
		} `json:"blocks"`
	}
	if err := json.Unmarshal([]byte(sheet), &spec); err != nil {
		return ""
	}
	var asked []string
	for _, b := range spec.Blocks {
		if b.Kind != "question" {
			continue
		}
		text := b.Text
		if utf8.RuneCountInString(text) > maxSummaryQuestionRunes {
			text = string([]rune(text)[:maxSummaryQuestionRunes]) + "…"
		}
		asked = append(asked, fmt.Sprintf("%s (%s): %s", b.Header, b.ID, strings.Join(strings.Fields(text), " ")))
	}
	if len(asked) == 0 {
		return ""
	}
	return fmt.Sprintf("[You also opened a window «%s» for the person; its questions: %s. The person answers in the window or in their own words; an answer from the window carries the answers by question id in its last block.]",
		strings.Join(strings.Fields(spec.Title), " "), strings.Join(asked, "; "))
}
