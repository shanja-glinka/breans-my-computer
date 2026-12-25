package fakecli

import (
	"encoding/json"
	"strings"
	"unicode"
	"unicode/utf8"
)

// titleMaxLength is the longest title the naming schema of Core accepts
// (thread.MaxTitleLength, D-43).
const titleMaxLength = 80

// titleOutput is the answer of a naming run.
type titleOutput struct {
	Title string `json:"title"`
}

// isTitleSchema recognises the naming schema of Core (D-43): a title
// property and no position property, unlike the output pair.
func isTitleSchema(props map[string]json.RawMessage) bool {
	return has(props, "title") && !has(props, "position")
}

// buildTitle derives a title from the first sentence of the user prompt,
// the sentence end kept, cut to [titleMaxLength] with an ellipsis, so that
// Playwright sees a name without a model (buildTitle of the TypeScript fake
// and fakeTitle of the E2E support code).
func buildTitle(userPrompt string) titleOutput {
	title := cutText(firstSentence(withoutMarkers(userPrompt)), titleMaxLength)
	if title == "" {
		title = "(без названия)"
	}
	return titleOutput{Title: title}
}

// firstSentence returns text up to the first space that follows one of
// . ! ? …, the punctuation kept; text has its whitespace collapsed.
func firstSentence(text string) string {
	prev := rune(-1)
	for i, r := range text {
		if unicode.IsSpace(r) && strings.ContainsRune(".!?…", prev) {
			return text[:i]
		}
		prev = r
	}
	return text
}

// cutText keeps text within limit characters, cutting it to limit-1
// characters with trailing spaces removed and an ellipsis added.
func cutText(text string, limit int) string {
	if utf8.RuneCountInString(text) <= limit {
		return text
	}
	return strings.TrimRightFunc(string([]rune(text)[:limit-1]), unicode.IsSpace) + "…"
}
