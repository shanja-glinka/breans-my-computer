package fakecli

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Reading of the cycle prompt Core builds (internal/app/cycles/prompt.go),
// ported from prompt-context.ts of the TypeScript fake, so the fake can
// imitate the rules of participation without a model: who the agent is,
// which round it answers in and who was named in the messages of the last
// round of the slice. Real executors read the prompt as text.

// sliceMessage is one message of the history block of the user prompt.
type sliceMessage struct {
	// authorKind is human or agent, as Core labels the line.
	authorKind string
	// author is the display name of the author.
	author string
	// text is the message as the agent sees it.
	text string
}

// promptContext is what the fake reads out of one turn's prompts.
type promptContext struct {
	// agentName is the name the agent participates under; "" when the
	// prompt names none.
	agentName string
	// round is the mutual round; 0 is the initial assessment of a human
	// message.
	round int
	// window is what was said after the agent last spoke and after the last
	// message of a person, oldest first; empty in round 0.
	window []sliceMessage
}

var (
	agentNameRe   = regexp.MustCompile(`take part in the thread as «([^»]+)»`)
	mutualRoundRe = regexp.MustCompile(`This is mutual round\s+(\d+)`)
	historyLineRe = regexp.MustCompile(`^\[(human|agent)\]\s+([^:]+):\s*(.*)$`)
	// quotedRe finds quoted fragments: what the author repeats rather than
	// says.
	quotedRe = regexp.MustCompile(`«[^»]*»|“[^”]*”|"[^"]*"`)
)

// readPromptContext reads the agent (system prompt), the round (system
// prompt) and the reaction window (history block of the user prompt).
func readPromptContext(systemPrompt, userPrompt string) promptContext {
	var c promptContext
	if m := agentNameRe.FindStringSubmatch(systemPrompt); m != nil {
		c.agentName = strings.TrimSpace(m[1])
	}
	if m := mutualRoundRe.FindStringSubmatch(systemPrompt); m != nil {
		if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
			c.round = n
		}
	}
	c.window = reactionWindow(historyOf(userPrompt), c.agentName)
	return c
}

// historyOf collects the history lines of the user prompt in the order Core
// wrote them.
func historyOf(userPrompt string) []sliceMessage {
	var out []sliceMessage
	for line := range strings.SplitSeq(userPrompt, "\n") {
		m := historyLineRe.FindStringSubmatch(strings.TrimSpace(line))
		if m == nil {
			continue
		}
		out = append(out, sliceMessage{authorKind: m[1], author: strings.TrimSpace(m[2]), text: strings.TrimSpace(m[3])})
	}
	return out
}

// reactionWindow keeps what was said after the agent last spoke and after
// the last message of a person: the slice carries the accepted replies of
// every earlier round of the cycle, so this window is the part the agent has
// not answered yet. It is empty in round 0, where the slice ends with the
// person's message.
func reactionWindow(history []sliceMessage, agentName string) []sliceMessage {
	own := strings.ToLower(agentName)
	start := 0
	for i, m := range history {
		if m.authorKind != "agent" || (agentName != "" && strings.ToLower(m.author) == own) {
			start = i + 1
		}
	}
	return history[start:]
}

// namedBy returns the agent who named name in messages, or "". Only agent
// messages are searched: a person addresses agents through Core's own
// addressing, which decides who runs at all. The agent's own messages are
// skipped and quoted fragments are cut out first, so a name an author only
// repeated is not an address. The match is case-insensitive, accepts an
// optional @ and must not continue with a letter or a digit, like
// cycle.Mentions of Core.
func namedBy(messages []sliceMessage, name string) string {
	if name == "" {
		return ""
	}
	for _, m := range messages {
		if m.authorKind != "agent" || strings.EqualFold(m.author, name) {
			continue
		}
		if mentions(quotedRe.ReplaceAllString(m.text, " "), name) {
			return m.author
		}
	}
	return ""
}

// mentions is a whole-word, case-insensitive search of name in text.
func mentions(text, name string) bool {
	lowerText, lowerName := strings.ToLower(text), strings.ToLower(name)
	if lowerName == "" {
		return false
	}
	for from := 0; from <= len(lowerText)-len(lowerName); {
		i := strings.Index(lowerText[from:], lowerName)
		if i < 0 {
			return false
		}
		at := from + i
		before, _ := utf8.DecodeLastRuneInString(lowerText[:at])
		after, _ := utf8.DecodeRuneInString(lowerText[at+len(lowerName):])
		if !isWordRune(before) && !isWordRune(after) {
			return true
		}
		from = at + len(lowerName)
	}
	return false
}

// isWordRune reports whether r continues a word; the boundary value
// utf8.RuneError is not a word character.
func isWordRune(r rune) bool {
	return r != utf8.RuneError && (unicode.IsLetter(r) || unicode.IsNumber(r))
}
