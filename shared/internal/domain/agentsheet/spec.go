package agentsheet

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"
)

// The limits of a window (spec 09 `4.2). They are the values of `proposedSheetLimits` of the client mirror; the server is the
// authority, so a change is made here and in the mirror together.
const (
	// MaxButtonRunes bounds the words of the button in the message.
	MaxButtonRunes = 32
	// MaxTitleRunes bounds the title of the window.
	MaxTitleRunes = 60
	// MaxIntroRunes bounds the opening text (markdown).
	MaxIntroRunes = 2000
	// MaxBlocks bounds the blocks of the window: markdown and questions together.
	MaxBlocks = 24
	// MaxQuestions bounds the questions of one window.
	MaxQuestions = 10
	// MaxHeaderRunes bounds the short name of a question.
	MaxHeaderRunes = 12
	// MaxQuestionRunes bounds the question itself.
	MaxQuestionRunes = 300
	// MinOptions is the least options of a single or multiple choice.
	MinOptions = 2
	// MaxOptions is the most options of a single or multiple choice.
	MaxOptions = 8
	// MaxOptionLabelRunes bounds the label of an option.
	MaxOptionLabelRunes = 48
	// MaxOptionDescriptionRunes bounds the line under the label of an option.
	MaxOptionDescriptionRunes = 200
	// MaxPlaceholderRunes bounds the hint inside an empty text field.
	MaxPlaceholderRunes = 80
	// MaxSubmitRunes bounds the words of the send button.
	MaxSubmitRunes = 24
	// MaxMarkdownRunes bounds one markdown block.
	MaxMarkdownRunes = 4000
	// MaxIDRunes bounds the id of a question: latin letters, digits, "_" and "-".
	MaxIDRunes = 32
	// MaxLoginIDRunes bounds the handle of a login block: latin letters, digits, "_" and "-", as the id of a question.
	MaxLoginIDRunes = 64
	// MaxLoginBlocks bounds the login blocks of one chat window: one login is shown at a time.
	MaxLoginBlocks = 1
	// MaxSecretQuestions bounds the secret questions of one chat window: one secret field per login.
	MaxSecretQuestions = 1
	// MaxAnswerRunes bounds a text answer, and the own words of «Other».
	MaxAnswerRunes = 2000
	// MaxSpecBytes bounds the whole specification as the agent sent it, UTF-8 bytes of its JSON. It is the bound of the source alone: the
	// forms the product derives from it (the canonical form, the text of a store) have their own bounds below and are never judged by this one.
	MaxSpecBytes = 16 << 10
	// MaxCanonicalBytes bounds the canonical form of a window ([Sheet.Canonical]): the form the computer stores, the core keeps and Core
	// reads again. It is above [MaxSpecBytes] because the canonical form writes the flags a source may leave out and escapes what the
	// encoder escapes, so a source of exactly [MaxSpecBytes] bytes is longer in it. A window whose canonical form is longer is refused when
	// the action is taken ([Sheet.CanonicalChecked]), so every canonical form that is stored fits.
	MaxCanonicalBytes = 20 << 10
	// MaxStoredBytes bounds the text of a window as a store reads it back ([ReadStored]): jsonb writes its text with a space after every colon
	// and comma, so the text of a canonical window ([MaxCanonicalBytes]) is at most half as long again, which is within this bound and the
	// check of the column of the projection.
	MaxStoredBytes = 32 << 10
)

// Question types.
const (
	// TypeSingle is the choice of one option.
	TypeSingle = "single"
	// TypeMulti is the choice of several options.
	TypeMulti = "multi"
	// TypeText is the person's own words.
	TypeText = "text"
	// TypeSecret is a value the person types that is never part of a message: its only valid place is a chat window with a login
	// block ([CheckChat]). The Work window refuses it.
	TypeSecret = "secret"
)

// Block kinds.
const (
	// KindMarkdown is a block of markdown between the questions.
	KindMarkdown = "markdown"
	// KindQuestion is a question.
	KindQuestion = "question"
	// KindQRLogin is the login block of a chat window: the QR of a login the computer runs, drawn by the client from its live value.
	// It has no text and no question; only [CheckChat] takes it, the Work window refuses it.
	KindQRLogin = "qr_login"
)

// ProblemCode says why a specification was refused; the agent receives the code and the path and corrects its window. The words
// are those of the client mirror.
type ProblemCode string

// The codes of a refusal.
const (
	CodeNotObject        ProblemCode = "not_object"
	CodeTooLarge         ProblemCode = "too_large"
	CodeMissing          ProblemCode = "missing"
	CodeNotText          ProblemCode = "not_text"
	CodeTooLong          ProblemCode = "too_long"
	CodeTooManyBlocks    ProblemCode = "too_many_blocks"
	CodeNoQuestions      ProblemCode = "no_questions"
	CodeTooManyQuestions ProblemCode = "too_many_questions"
	CodeUnknownKind      ProblemCode = "unknown_kind"
	CodeUnknownType      ProblemCode = "unknown_type"
	CodeBadID            ProblemCode = "bad_id"
	CodeDuplicateID      ProblemCode = "duplicate_id"
	CodeTooFewOptions    ProblemCode = "too_few_options"
	CodeTooManyOptions   ProblemCode = "too_many_options"
	CodeDuplicateOption  ProblemCode = "duplicate_option"
	CodeOptionsNotAllow  ProblemCode = "options_not_allowed"
	CodeOtherNotAllowed  ProblemCode = "other_not_allowed"
	CodeNotBoolean       ProblemCode = "not_boolean"
	CodeNotJSON          ProblemCode = "not_json"
	CodeTooManyLogins    ProblemCode = "too_many_logins"
	CodeTooManySecrets   ProblemCode = "too_many_secrets"
	CodeSecretNeedsLogin ProblemCode = "secret_needs_login"
)

// Problem is one refusal of [Read]: what is wrong and where, as a JSON path (blocks[2].options[0].label). Limit is the limit that
// was passed, when the code is about one, else 0.
type Problem struct {
	Code  ProblemCode
	Path  string
	Limit int
}

// String is the problem as the agent reads it: the code, the path and the limit.
func (p Problem) String() string {
	at := p.Path
	if at == "" {
		at = "(the whole window)"
	}
	if p.Limit > 0 {
		return fmt.Sprintf("%s at %s (limit %d)", p.Code, at, p.Limit)
	}
	return fmt.Sprintf("%s at %s", p.Code, at)
}

// Describe is the list of refusals as one text for the agent: every problem, so it corrects all of them at once.
func Describe(list []Problem) string {
	parts := make([]string, len(list))
	for i, p := range list {
		parts[i] = p.String()
	}
	return "the sheet is refused: " + strings.Join(parts, "; ")
}

// Option is one option of a choice question.
type Option struct {
	// Label is the words of the option, unique within its question; also what the answer carries.
	Label string
	// Description is one line under the label, "" without one.
	Description string
}

// Block is one block of a window: a markdown block (Kind [KindMarkdown], Text) or a question (Kind [KindQuestion]).
type Block struct {
	// Kind is [KindMarkdown] or [KindQuestion].
	Kind string
	// Text is the markdown source of a markdown block, and the question of a question block.
	Text string
	// ID is the stable id of a question, unique in the window: the key of the answer the agent receives.
	ID string
	// Header is the short name of a question: the tab of a step, the left side of the answer line.
	Header string
	// Type is [TypeSingle], [TypeMulti] or [TypeText] of a question.
	Type string
	// Options are the options of a choice; none for text.
	Options []Option
	// Other says whether a choice also offers «Other» with own words.
	Other bool
	// Required says whether the window may not be sent without the answer.
	Required bool
	// Placeholder is the hint inside the empty text field, "" for the default one.
	Placeholder string
	// LoginID is the handle of the login a login block shows, "" for every other kind.
	LoginID string
}

// Sheet is a checked window of an agent (spec 09 `4.2).
type Sheet struct {
	// Button is the words of the button in the message, "" without one: the field is optional, and the client then opens the window
	// with its own words (spec 09 `4.2).
	Button string
	// Title is the title of the window.
	Title string
	// Intro is the opening markdown, "" without one.
	Intro string
	// Blocks are markdown and questions in order; at least one question.
	Blocks []Block
	// Submit is the words of the send button, "" for the default one.
	Submit string
}

// Questions returns the question blocks of the window, in order.
func (s Sheet) Questions() []Block {
	var out []Block
	for _, b := range s.Blocks {
		if b.Kind == KindQuestion {
			out = append(out, b)
		}
	}
	return out
}

// reader collects the problems of one check.
type reader struct{ problems []Problem }

func (r *reader) add(code ProblemCode, path string, limit int) {
	r.problems = append(r.problems, Problem{Code: code, Path: path, Limit: limit})
}

// storable reports whether a string can be stored in the journal and in jsonb: no NUL. A string with one is not text.
func storable(s string) bool { return !strings.ContainsRune(s, 0) }

// readText reads a text field: trimmed as the server trims (strings.TrimSpace is Go's unicode.IsSpace, the space the client mirror's
// goTrim follows); not present when it is absent and optional. A problem is recorded on the reader.
func (r *reader) readText(m map[string]any, key, path string, limit int, required bool) (string, bool) {
	value, has := m[key]
	if !has || value == nil {
		if required {
			r.add(CodeMissing, path, 0)
		}
		return "", false
	}
	text, ok := value.(string)
	if !ok || !storable(text) {
		r.add(CodeNotText, path, 0)
		return "", false
	}
	text = strings.TrimSpace(text)
	if text == "" {
		if required {
			r.add(CodeMissing, path, 0)
		}
		return "", false
	}
	if utf8.RuneCountInString(text) > limit {
		r.add(CodeTooLong, path, limit)
	}
	return text, true
}

// readFlag reads a flag: the default when the key is absent, the value when it is a boolean, a refusal (and the default) for
// anything else, so "false" is not false.
func (r *reader) readFlag(m map[string]any, key, path string, fallback bool) bool {
	value, has := m[key]
	if !has {
		return fallback
	}
	b, ok := value.(bool)
	if !ok {
		r.add(CodeNotBoolean, path, 0)
		return fallback
	}
	return b
}

func validID(id string) bool {
	if id == "" {
		return false
	}
	for _, c := range id {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '_', c == '-':
		default:
			return false
		}
	}
	return true
}

func (r *reader) readOptions(m map[string]any, path string) []Option {
	value, has := m["options"]
	list, isList := value.([]any)
	if !isList {
		code := CodeNotText
		if !has {
			code = CodeMissing
		}
		r.add(code, path, 0)
		return nil
	}
	if len(list) < MinOptions {
		r.add(CodeTooFewOptions, path, MinOptions)
	}
	if len(list) > MaxOptions {
		r.add(CodeTooManyOptions, path, MaxOptions)
	}
	seen := map[string]bool{}
	var options []Option
	for i, item := range list {
		at := fmt.Sprintf("%s[%d]", path, i)
		rec, isRec := item.(map[string]any)
		if !isRec {
			r.add(CodeNotObject, at, 0)
			continue
		}
		label, hasLabel := r.readText(rec, "label", at+".label", MaxOptionLabelRunes, true)
		description, _ := r.readText(rec, "description", at+".description", MaxOptionDescriptionRunes, false)
		if !hasLabel {
			continue
		}
		if seen[label] {
			r.add(CodeDuplicateOption, at+".label", 0)
		}
		seen[label] = true
		options = append(options, Option{Label: label, Description: description})
	}
	return options
}

func (r *reader) readQuestion(m map[string]any, path string, ids map[string]bool, chat bool) (Block, bool) {
	id, hasID := r.readText(m, "id", path+".id", MaxIDRunes, true)
	if hasID && !validID(id) {
		r.add(CodeBadID, path+".id", 0)
	}
	if hasID && ids[id] {
		r.add(CodeDuplicateID, path+".id", 0)
	}
	if hasID {
		ids[id] = true
	}
	header, hasHeader := r.readText(m, "header", path+".header", MaxHeaderRunes, true)
	text, hasText := r.readText(m, "text", path+".text", MaxQuestionRunes, true)
	typeValue, hasType := m["type"]
	kind, isString := typeValue.(string)
	if !isString || (kind != TypeSingle && kind != TypeMulti && kind != TypeText && (!chat || kind != TypeSecret)) {
		code := CodeUnknownType
		if !hasType {
			code = CodeMissing
		}
		r.add(code, path+".type", 0)
		return Block{}, false
	}
	var options []Option
	other := false
	if kind == TypeText || kind == TypeSecret {
		if _, has := m["options"]; has {
			r.add(CodeOptionsNotAllow, path+".options", 0)
		}
		if value, has := m["other"]; has && value != false {
			r.add(CodeOtherNotAllowed, path+".other", 0)
		}
	} else {
		options = r.readOptions(m, path+".options")
		other = r.readFlag(m, "other", path+".other", false)
	}
	required := r.readFlag(m, "required", path+".required", true)
	placeholder, _ := r.readText(m, "placeholder", path+".placeholder", MaxPlaceholderRunes, false)
	if !hasID || !hasHeader || !hasText {
		return Block{}, false
	}
	return Block{Kind: KindQuestion, Text: text, ID: id, Header: header, Type: kind, Options: options, Other: other, Required: required, Placeholder: placeholder}, true
}

// Check checks a window an agent sent and reads it — the mirror of the client's `checkSheet`. Every problem is collected, with its
// path, so the agent can correct them all at once; nothing is cut or guessed silently. A window that passes comes back trimmed, with
// the defaults filled in (required is true and other false when absent; a flag that is present must be a boolean). sourceBytes is the
// size of the JSON text as the agent sent it; a window over the limit is refused at once, with that one problem, and its blocks are
// not walked.
func Check(value any, sourceBytes int) (Sheet, []Problem) {
	root, ok := value.(map[string]any)
	if !ok {
		return Sheet{}, []Problem{{Code: CodeNotObject}}
	}
	if sourceBytes > MaxSpecBytes {
		return Sheet{}, []Problem{{Code: CodeTooLarge, Limit: MaxSpecBytes}}
	}
	return build(root)
}

// build reads the fields of a window that is an object whose size was judged by the caller.
func build(root map[string]any) (Sheet, []Problem) {
	return buildScope(root, false)
}

// buildScope reads the blocks of a window; chat is true for a window of a personal chat, which also takes a login block and a secret question.
func buildScope(root map[string]any, chat bool) (Sheet, []Problem) {
	r := &reader{}
	button, _ := r.readText(root, "button", "button", MaxButtonRunes, false)
	title, hasTitle := r.readText(root, "title", "title", MaxTitleRunes, true)
	intro, _ := r.readText(root, "intro", "intro", MaxIntroRunes, false)
	submit, _ := r.readText(root, "submit", "submit", MaxSubmitRunes, false)
	var blocks []Block
	logins, secrets := 0, 0
	ids := map[string]bool{}
	list, isList := root["blocks"].([]any)
	if !isList {
		r.add(CodeMissing, "blocks", 0)
	} else {
		if len(list) > MaxBlocks {
			r.add(CodeTooManyBlocks, "blocks", MaxBlocks)
		}
		questions := 0
		for i, item := range list {
			path := fmt.Sprintf("blocks[%d]", i)
			rec, isRec := item.(map[string]any)
			if !isRec {
				r.add(CodeNotObject, path, 0)
				continue
			}
			kind, hasKind := rec["kind"]
			switch {
			case kind == KindMarkdown:
				if text, has := r.readText(rec, "text", path+".text", MaxMarkdownRunes, true); has {
					blocks = append(blocks, Block{Kind: KindMarkdown, Text: text})
				}
			case kind == KindQRLogin && chat:
				logins++
				if login, has := r.readLogin(rec, path); has {
					blocks = append(blocks, login)
				}
			case kind == KindQuestion:
				questions++
				if t, _ := rec["type"].(string); chat && t == TypeSecret {
					secrets++
				}
				if q, has := r.readQuestion(rec, path, ids, chat); has {
					blocks = append(blocks, q)
				}
			default:
				code := CodeUnknownKind
				if !hasKind {
					code = CodeMissing
				}
				r.add(code, path+".kind", 0)
			}
		}
		if questions == 0 && (!chat || logins == 0) {
			r.add(CodeNoQuestions, "blocks", 0)
		}
		if questions > MaxQuestions {
			r.add(CodeTooManyQuestions, "blocks", MaxQuestions)
		}
	}
	if chat {
		if logins > MaxLoginBlocks {
			r.add(CodeTooManyLogins, "blocks", MaxLoginBlocks)
		}
		if secrets > MaxSecretQuestions {
			r.add(CodeTooManySecrets, "blocks", MaxSecretQuestions)
		}
		if secrets > 0 && logins == 0 {
			r.add(CodeSecretNeedsLogin, "blocks", 0)
		}
	}
	if len(r.problems) > 0 || !hasTitle {
		return Sheet{}, r.problems
	}
	return Sheet{Button: button, Title: title, Intro: intro, Blocks: blocks, Submit: submit}, nil
}

// Read reads a window from the JSON text the agent sent: the size of the text itself is measured before it is parsed (the whole
// specification is 16 KiB as sent, whitespace included), and a text over the limit is refused without being read.
func Read(source []byte) (Sheet, []Problem) {
	if len(source) > MaxSpecBytes {
		return Sheet{}, []Problem{{Code: CodeTooLarge, Limit: MaxSpecBytes}}
	}
	value, problems := decode(source)
	if problems != nil {
		return Sheet{}, problems
	}
	return Check(value, len(source))
}

// ReadStored reads a window from a form the product derived and stored: the canonical text the computer wrote, or the text of the jsonb
// column of the projection (with the spaces jsonb adds). Its size is judged against [MaxStoredBytes], not against [MaxSpecBytes], which is
// the bound of what an agent sends: the source limit is applied once, where the source is taken, and never again to a form the product
// itself made longer. Every other rule is that of [Read].
func ReadStored(source []byte) (Sheet, []Problem) {
	if len(source) > MaxStoredBytes {
		return Sheet{}, []Problem{{Code: CodeTooLarge, Limit: MaxStoredBytes}}
	}
	value, problems := decode(source)
	if problems != nil {
		return Sheet{}, problems
	}
	root, ok := value.(map[string]any)
	if !ok {
		return Sheet{}, []Problem{{Code: CodeNotObject}}
	}
	return build(root)
}

// decode parses one JSON value and nothing after it; nil problems when it did.
func decode(source []byte) (any, []Problem) {
	dec := json.NewDecoder(bytes.NewReader(source))
	var value any
	if err := dec.Decode(&value); err != nil {
		return nil, []Problem{{Code: CodeNotJSON}}
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, []Problem{{Code: CodeNotJSON}}
	}
	return value, nil
}

// Canonical is the checked window as JSON: the form the computer stores, Core keeps and reads again through [Read]. A key whose
// value is the default is left out (no button, no intro, no submit, no description, no placeholder); the flags of a question are written.
func (s Sheet) Canonical() []byte {
	out := struct {
		Button string       `json:"button,omitempty"`
		Title  string       `json:"title"`
		Intro  string       `json:"intro,omitempty"`
		Blocks []canonBlock `json:"blocks"`
		Submit string       `json:"submit,omitempty"`
	}{Button: s.Button, Title: s.Title, Intro: s.Intro, Submit: s.Submit, Blocks: make([]canonBlock, 0, len(s.Blocks))}
	for _, b := range s.Blocks {
		out.Blocks = append(out.Blocks, canonBlockOf(b))
	}
	return marshal(out)
}

// CanonicalChecked is [Sheet.Canonical] with its bound: a canonical form over [MaxCanonicalBytes] is not returned but refused with the one
// problem too_large, whose limit is that of the canonical form, so what is stored always fits what reads it back ([ReadStored], the column
// of the projection). A window that passed [Read] is as a rule far inside it; only one the encoder makes much longer (a source full of
// U+2028 or U+2029, which the canonical form escapes) is refused here.
func (s Sheet) CanonicalChecked() ([]byte, []Problem) {
	canonical := s.Canonical()
	if len(canonical) > MaxCanonicalBytes {
		return nil, []Problem{{Code: CodeTooLarge, Limit: MaxCanonicalBytes}}
	}
	return canonical, nil
}

type canonOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

type canonBlock struct {
	Kind        string        `json:"kind"`
	Text        string        `json:"text,omitempty"`
	ID          string        `json:"id,omitempty"`
	Header      string        `json:"header,omitempty"`
	Type        string        `json:"type,omitempty"`
	Options     []canonOption `json:"options,omitempty"`
	Other       *bool         `json:"other,omitempty"`
	Required    *bool         `json:"required,omitempty"`
	Placeholder string        `json:"placeholder,omitempty"`
	LoginID     string        `json:"login_id,omitempty"`
}

func canonBlockOf(b Block) canonBlock {
	if b.Kind == KindQRLogin {
		return canonBlock{Kind: b.Kind, LoginID: b.LoginID}
	}
	if b.Kind == KindMarkdown {
		return canonBlock{Kind: b.Kind, Text: b.Text}
	}
	c := canonBlock{Kind: b.Kind, Text: b.Text, ID: b.ID, Header: b.Header, Type: b.Type, Placeholder: b.Placeholder}
	required := b.Required
	c.Required = &required
	if b.Type == TypeSingle || b.Type == TypeMulti {
		other := b.Other
		c.Other = &other
		for _, o := range b.Options {
			c.Options = append(c.Options, canonOption(o))
		}
	}
	return c
}
