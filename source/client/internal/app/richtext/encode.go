package richtext

import (
	"bytes"
	"encoding/json"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/conversation"
)

// Encoded is the GraphQL form of a checked tree: the dialect and policy that built it, the blocks as one JSON array of
// the domain node shape (`k`, `t`, `h`, `l`, `n`, `a`, `c`, `ch`) and the warnings for the author. It is the value of
// both `ConversationMessageContent` (Messenger) and `WorkTextContent` (Core), so the client reads one shape.
type Encoded struct {
	// Dialect is the Breans dialect name of the tree.
	Dialect string
	// Policy is the version of the parser and allowlist that built the tree.
	Policy int
	// Tree is the JSON array of the blocks; never empty text, `[]` for no block.
	Tree string
	// Warnings is never nil.
	Warnings []string
}

// Encode is the checked tree as one JSON value of the domain node shape; only domain node kinds exist, so a renderer
// receives nothing else. A nil tree, or one that cannot be encoded, is not shown (false) rather than half.
func Encode(c *conversation.Content) (Encoded, bool) {
	if c == nil {
		return Encoded{}, false
	}
	blocks := c.Blocks
	if blocks == nil {
		blocks = []conversation.Node{}
	}
	// The tree is a value of a GraphQL string that a client reads with JSON.parse, never markup that is put into a page, so "<", ">" and
	// "&" are written as they are: json.Marshal writes each as six bytes (\u003c), and a tree of a table or of code would grow by their count
	// (F11 of the debt of IMPL-078). U+2028 and U+2029 stay escaped, as the encoder always does, so the text is also a script literal.
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(blocks); err != nil {
		return Encoded{}, false
	}
	tree := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	warnings := c.Warnings
	if warnings == nil {
		warnings = []string{}
	}
	return Encoded{Dialect: c.Dialect, Policy: c.Policy, Tree: string(tree), Warnings: warnings}, true
}

// Markdown parses a source as BreansMarkdown v1 for display. A source the parser refuses (too complex, too long, not
// UTF-8) has no tree: false, and the caller shows the source as plain text.
func Markdown(source string) (Encoded, bool) {
	c, err := Parse(conversation.FormatMarkdown, source)
	if err != nil {
		return Encoded{}, false
	}
	return Encode(c)
}
