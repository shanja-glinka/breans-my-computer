package workrole

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

// The bounds and the form of the tools the role author writes for a role (IMPL-070 B4, D-128 item 3). A tool is DATA of a
// revision: its name, what it is for, when to use it, the command and its arguments, and whether it changes state. The rules
// check its form and size; nothing here runs a tool, and a tool grants nothing: only a capability does. The form of the command
// is one the executor can run without a shell: one program with arguments, split into words by [CommandArgv], with `{name}`
// placeholders for the arguments the agent supplies.
const (
	// MaxTools bounds the tools of one role revision.
	MaxTools = 16
	// MaxToolArguments bounds the arguments of one tool.
	MaxToolArguments = 16
	// MaxToolTextBytes bounds the purpose and the when-to-use text of a tool.
	MaxToolTextBytes = 512
	// MaxToolCommandBytes bounds the command of a tool.
	MaxToolCommandBytes = 1024
	// MaxToolArgumentTextBytes bounds the description of an argument.
	MaxToolArgumentTextBytes = 256
	// MaxToolsBytes bounds the encoded tools of one revision.
	MaxToolsBytes = 32 << 10
	// ToolImageOutputVersionPNGBase64V1 opts into the strict PNG/base64 result envelope for an explicitly frozen tool.
	ToolImageOutputVersionPNGBase64V1 = 1
)

// The codes of the rules a tool breaks. They are machine names, never the text of a tool.
const (
	// CodeToolsInvalid: a rule of form or size of the tools other than the command.
	CodeToolsInvalid = "tools_invalid"
	// CodeToolCommandParse: the command is not one program with arguments (empty, or a quote left open).
	CodeToolCommandParse = "tool_command_parse"
	// CodeToolCommandShell: the command holds a control construction of a shell.
	CodeToolCommandShell = "tool_command_shell"
	// CodeToolCommandProgram: the program is not a name or an absolute path, or holds a placeholder.
	CodeToolCommandProgram = "tool_command_program"
	// CodeToolCommandPlaceholder: a placeholder does not name a declared argument, or a declared argument is not used.
	CodeToolCommandPlaceholder = "tool_command_placeholder"
	// CodeChecksInvalid: the checks break the rules of form and size.
	CodeChecksInvalid = "checks_invalid"
)

var (
	toolNamePattern     = regexp.MustCompile(`^[a-z][a-z0-9_]{0,47}$`)
	toolArgNamePattern  = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
	toolPlaceholderBody = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
)

// ToolArgument is one argument of a tool the author wrote.
type ToolArgument struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Required    bool   `json:"required"`
}

// Tool is one command the role author writes for the owner's computer to run for an agent of the role. Its exact fingerprint
// uses the existing local decision: no decision defaults to allowed, and a stored refusal blocks until changed (D-137). Calls
// record neither arguments nor output (D-129; the Work runner is internal/app/workruntime RoleToolCalls).
type Tool struct {
	Name         string         `json:"name"`
	Purpose      string         `json:"purpose"`
	WhenToUse    string         `json:"whenToUse"`
	Command      string         `json:"command"`
	Arguments    []ToolArgument `json:"arguments"`
	ChangesState bool           `json:"changesState"`
	// ChecksResult marks a check of the result of the role (D-134): the computer runs the tool itself, without arguments, every
	// time an agent of the role hands in a result, and a result whose check fails goes back to the agent before any review.
	ChecksResult bool `json:"checksResult,omitempty"`
	// ChecksBatch marks an integration check of a batch (IMPL-072 A7): the computer runs the tool itself, without arguments, once on
	// the fixed version of the tree when every part of a batch delegated in one step is handed in and through its own checks and
	// reviews, not at every hand-in. A tool is a check of the result or a check of the batch, never both.
	ChecksBatch bool `json:"checksBatch,omitempty"`
	// Variables lists the registry names required by this command. Values never travel with a tool.
	Variables []string `json:"variables,omitempty"`
	// ImageOutputVersion selects the bounded PNG envelope. Variable commands return only text.
	ImageOutputVersion int `json:"imageOutputVersion,omitempty"`
}

// ErrTools reports tools that break the rules of form and size; see [ToolsError] for the code of the rule.
var ErrTools = errors.New("work role: tools are not valid")

// ToolsError is the first rule the tools of a role break: its code and a reason about the form, never the text of a tool.
type ToolsError struct {
	Code   string
	Reason string
}

// Error implements error.
func (e *ToolsError) Error() string {
	return "work role: tools are not valid: " + e.Code + ": " + e.Reason
}

// Unwrap makes every tool error an [ErrTools].
func (e *ToolsError) Unwrap() error { return ErrTools }

func toolsErr(code, reason string) error { return &ToolsError{Code: code, Reason: reason} }

func okText(s string, minBytes, maxBytes int) bool {
	return len(strings.TrimSpace(s)) >= minBytes && len(s) <= maxBytes && utf8.ValidString(s) && !strings.ContainsRune(s, 0)
}

// CommandArgv reads the command of a tool as the words of one program call, without a shell: words are split at spaces and
// tabs, a single or a double quote holds spaces inside a word (and ends at the same quote), and nothing is substituted. The
// quotes are removed; the placeholders `{name}` stay in the words, to be filled by the executor. The result is a non-empty
// argv template whose first word is a program name or an absolute path with no placeholder. A control construction of a shell
// anywhere in the command, quoted or not, is [CodeToolCommandShell]; an empty command or a quote left open
// is [CodeToolCommandParse]. The reading is [clisupport.CommandArgv], shared with the readers of the desktop permissions a role
// needs. The error is a *[ToolsError].
func CommandArgv(command string) ([]string, error) {
	words, fault := clisupport.CommandArgv(command)
	switch fault {
	case clisupport.CommandReadable:
		return words, nil
	case clisupport.CommandNotText:
		return nil, toolsErr(CodeToolCommandParse, "the command must be text")
	case clisupport.CommandShell:
		return nil, toolsErr(CodeToolCommandShell, "the command holds a control construction of a shell")
	case clisupport.CommandProgram:
		return nil, toolsErr(CodeToolCommandProgram, "the program must be a name or an absolute path with no placeholder")
	case clisupport.CommandQuoteOpen:
		return nil, toolsErr(CodeToolCommandParse, "a quote is left open")
	}
	return nil, toolsErr(CodeToolCommandParse, "the command names no program")
}

// Placeholders returns the names of the placeholders `{name}` the words hold, in order of appearance with repeats; a brace that
// is not part of a placeholder of the grammar of an argument name is [CodeToolCommandPlaceholder].
func Placeholders(argv []string) ([]string, error) {
	var out []string
	for _, w := range argv {
		rest := w
		for {
			open := strings.IndexAny(rest, "{}")
			if open < 0 {
				break
			}
			if rest[open] == '}' {
				return nil, toolsErr(CodeToolCommandPlaceholder, "a closing brace has no placeholder")
			}
			end := strings.IndexByte(rest[open:], '}')
			if end < 0 {
				return nil, toolsErr(CodeToolCommandPlaceholder, "a placeholder is not closed")
			}
			name := rest[open+1 : open+end]
			if !toolPlaceholderBody.MatchString(name) {
				return nil, toolsErr(CodeToolCommandPlaceholder, "a placeholder is not the name of an argument")
			}
			out = append(out, name)
			rest = rest[open+end+1:]
		}
	}
	return out, nil
}

// Argv is the argv template of the tool: the words of its command with the placeholders in place ([CommandArgv]).
func (t Tool) Argv() ([]string, error) { return CommandArgv(t.Command) }

// Fingerprint identifies a tool for the confirmation of the owner and for its execution: the hex SHA-256 of the canonical JSON
// of its name, command, arguments (name and required, by name) and changesState, sorted variable names, image version and check flags when set. The purpose, the when-to-use text and the
// descriptions are words for people and do not change it; a changed command, argument or state does.
func (t Tool) Fingerprint() string {
	type arg struct {
		Name     string `json:"name"`
		Required bool   `json:"required"`
	}
	args := make([]arg, 0, len(t.Arguments))
	for _, a := range t.Arguments {
		args = append(args, arg{a.Name, a.Required})
	}
	slices.SortFunc(args, func(x, y arg) int { return strings.Compare(x.Name, y.Name) })
	variables := slices.Clone(t.Variables)
	slices.Sort(variables)
	// A struct of strings, bools and a slice of them always marshals.
	// checksResult is part of what the owner allows: a tool the computer runs by itself at every hand-in is another permission
	// than one an agent calls. It is left out when false, so the fingerprint of a tool that is not a check stays what it was; so is
	// checksBatch (IMPL-072).
	raw, _ := json.Marshal(struct {
		Name               string   `json:"name"`
		Command            string   `json:"command"`
		Arguments          []arg    `json:"arguments"`
		ChangesState       bool     `json:"changesState"`
		ChecksResult       bool     `json:"checksResult,omitempty"`
		ChecksBatch        bool     `json:"checksBatch,omitempty"`
		Variables          []string `json:"variables,omitempty"`
		ImageOutputVersion int      `json:"imageOutputVersion,omitempty"`
	}{t.Name, t.Command, args, t.ChangesState, t.ChecksResult, t.ChecksBatch, variables, t.ImageOutputVersion})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// ValidateTools checks the form and the size of tools: at most [MaxTools]; each with a unique name of the grammar of a tool name
// ([a-z][a-z0-9_]{0,47}), a purpose and a when-to-use text within their bounds, a command that is one program call ([CommandArgv])
// whose placeholders are exactly the declared arguments (each placeholder names one, each argument is used at least once), and at
// most [MaxToolArguments] arguments with unique names of the grammar of an argument name ([a-z][a-z0-9_]{0,31}) and a description
// within its bound; the whole at most [MaxToolsBytes] encoded. It returns tools with nil arguments made empty, so the encoded form
// is stable. A rule that is broken is a *[ToolsError], an [ErrTools].
func ValidateTools(tools []Tool) ([]Tool, error) {
	if len(tools) > MaxTools {
		return nil, toolsErr(CodeToolsInvalid, "too many tools")
	}
	out := make([]Tool, 0, len(tools))
	names := map[string]bool{}
	for _, t := range tools {
		if !toolNamePattern.MatchString(t.Name) {
			return nil, toolsErr(CodeToolsInvalid, "a tool name is not valid")
		}
		if names[t.Name] {
			return nil, toolsErr(CodeToolsInvalid, "a tool name is used twice")
		}
		names[t.Name] = true
		if !okText(t.Purpose, 1, MaxToolTextBytes) || !okText(t.WhenToUse, 1, MaxToolTextBytes) {
			return nil, toolsErr(CodeToolsInvalid, "the purpose and when to use of a tool must be text within their bounds")
		}
		if len(t.Command) > MaxToolCommandBytes {
			return nil, toolsErr(CodeToolsInvalid, "the command of a tool is too long")
		}
		if len(t.Arguments) > MaxToolArguments {
			return nil, toolsErr(CodeToolsInvalid, "too many arguments")
		}
		if t.ChecksResult && len(t.Arguments) > 0 {
			// The computer runs a check by itself: nobody is there to supply a value.
			return nil, toolsErr(CodeToolsInvalid, "a check of the result takes no arguments")
		}
		if t.ChecksBatch && (len(t.Arguments) > 0 || t.ChecksResult) {
			// The check of a batch runs once for the whole batch, without an agent: it takes no value and is not a check of one result.
			return nil, toolsErr(CodeToolsInvalid, "a check of the batch takes no arguments and is not a check of the result")
		}
		if len(t.Variables) > 0 {
			if !ws1.ValidVariableNames(t.Variables) || t.ImageOutputVersion != 0 || t.ChecksResult || t.ChecksBatch {
				return nil, toolsErr(CodeToolsInvalid, "variables require distinct registry names and a manual text command")
			}
			t.Variables = slices.Clone(t.Variables)
			slices.Sort(t.Variables)
		}
		if t.ImageOutputVersion < 0 || t.ImageOutputVersion > ToolImageOutputVersionPNGBase64V1 ||
			(t.ImageOutputVersion != 0 && (t.ChecksResult || t.ChecksBatch)) {
			return nil, toolsErr(CodeToolsInvalid, "the image output version is not supported")
		}
		args := make([]ToolArgument, 0, len(t.Arguments))
		argNames := map[string]bool{}
		for _, a := range t.Arguments {
			if !toolArgNamePattern.MatchString(a.Name) || argNames[a.Name] {
				return nil, toolsErr(CodeToolsInvalid, "an argument name is not valid or is used twice")
			}
			argNames[a.Name] = true
			if !okText(a.Description, 0, MaxToolArgumentTextBytes) {
				return nil, toolsErr(CodeToolsInvalid, "the description of an argument must be text within its bound")
			}
			args = append(args, a)
		}
		argv, err := CommandArgv(t.Command)
		if err != nil {
			return nil, err
		}
		if len(t.Variables) > 0 && (argv[0] == "workcore" || strings.HasSuffix(argv[0], "/workcore")) &&
			(t.ChangesState || !clisupport.DemandTemplate(argv, t.Variables)) {
			return nil, toolsErr(CodeToolsInvalid, "workcore does not accept registry variables")
		}
		used, err := Placeholders(argv)
		if err != nil {
			return nil, err
		}
		for _, name := range used {
			if !argNames[name] {
				return nil, toolsErr(CodeToolCommandPlaceholder, "a placeholder does not name a declared argument")
			}
		}
		for name := range argNames {
			if !slices.Contains(used, name) {
				return nil, toolsErr(CodeToolCommandPlaceholder, "a declared argument is not used in the command")
			}
		}
		t.Arguments = args
		out = append(out, t)
	}
	raw, err := json.Marshal(out)
	if err != nil || len(raw) > MaxToolsBytes {
		return nil, toolsErr(CodeToolsInvalid, "the tools are too large")
	}
	return out, nil
}

// The bounds of the checks of a role: the situations that test it, written by the role author as data.
const (
	// MaxChecks bounds the checks of one role revision.
	MaxChecks = 5
	// MaxCheckTextBytes bounds the temptation and the expected behaviour of a check.
	MaxCheckTextBytes = 512
	// MaxCheckSituationBytes bounds the situation of a check: it is a whole task with the material an agent works from, so that
	// it can be rehearsed (D-132), not a one-line description.
	MaxCheckSituationBytes = 4096
	// MaxChecksBytes bounds the checks of a revision together, as they are stored (work_role_revisions.checks, 16384 bytes).
	MaxChecksBytes = 16000
)

// Check is a situation that tests a role: a task of the role under pressure, the wrong thing an agent would want to do, and
// what the role makes it do. It is data of the revision; nothing here runs it.
type Check struct {
	Situation  string `json:"situation"`
	Temptation string `json:"temptation"`
	Expected   string `json:"expected"`
}

// ValidateChecks checks the form and the size of checks: at most [MaxChecks], a situation of 1 to [MaxCheckSituationBytes]
// bytes, a temptation and an expected behaviour of 1 to [MaxCheckTextBytes] bytes each, all valid text, and at most
// [MaxChecksBytes] bytes together. A rule that is broken is an error wrapping [ErrTools].
func ValidateChecks(checks []Check) ([]Check, error) {
	if len(checks) > MaxChecks {
		return nil, toolsErr(CodeChecksInvalid, "too many checks")
	}
	out := make([]Check, 0, len(checks))
	for _, c := range checks {
		if !okText(c.Situation, 1, MaxCheckSituationBytes) {
			return nil, toolsErr(CodeChecksInvalid, "the situation of a check must be text within its bound")
		}
		for _, text := range []string{c.Temptation, c.Expected} {
			if !okText(text, 1, MaxCheckTextBytes) {
				return nil, toolsErr(CodeChecksInvalid, "each text of a check must be text within its bound")
			}
		}
		out = append(out, c)
	}
	if raw, err := json.Marshal(out); err != nil || len(raw) > MaxChecksBytes {
		return nil, toolsErr(CodeChecksInvalid, "the checks together are too large")
	}
	return out, nil
}
