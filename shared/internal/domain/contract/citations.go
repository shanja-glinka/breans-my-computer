package contract

import (
	"net/url"
	"regexp"
	"slices"
	"strings"
)

var (
	// citationGroupRe is a parenthesised run of markdown links a web search
	// leaves after a sentence: «… treatment. ([nimh.nih.gov](https://…))».
	citationGroupRe = regexp.MustCompile(`\s*\(\s*\[[^\]\n]+\]\(https?://[^)\s]+\)(?:\s*[,;]\s*\[[^\]\n]+\]\(https?://[^)\s]+\))*\s*\)`)
	// inlineLinkRe is one markdown link inside a sentence.
	inlineLinkRe = regexp.MustCompile(`\[([^\]\n]+)\]\((https?://[^)\s]+)\)`)
)

// LiftCitations moves the footnotes a web search pastes after a sentence
// ("… ([site](https://…))") out of the reply text and into its sources (D-91,
// clarified 19.10.2026). A link inside a sentence is the agent's own link for
// the reader and stays, only without utm_* tracking parameters; the client
// renders it as a native link. Each footnote address joins sources once.
// Text without links is returned unchanged.
func LiftCitations(text string, sources []string) (reply string, withSources []string) {
	if !strings.Contains(text, "](http") {
		return text, sources
	}
	out := slices.Clone(sources)
	add := func(raw string) {
		if clean := withoutTracking(raw); !slices.Contains(out, clean) {
			out = append(out, clean)
		}
	}
	text = citationGroupRe.ReplaceAllStringFunc(text, func(group string) string {
		for _, m := range inlineLinkRe.FindAllStringSubmatch(group, -1) {
			add(m[2])
		}
		return ""
	})
	text = inlineLinkRe.ReplaceAllStringFunc(text, func(link string) string {
		m := inlineLinkRe.FindStringSubmatch(link)
		return "[" + m[1] + "](" + withoutTracking(m[2]) + ")"
	})
	return strings.TrimSpace(text), out
}

// withoutTracking drops utm_* query parameters; an address that does not
// parse is kept as written.
func withoutTracking(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	q := u.Query()
	for key := range q {
		if strings.HasPrefix(strings.ToLower(key), "utm_") {
			q.Del(key)
		}
	}
	u.RawQuery = q.Encode()
	return u.String()
}
