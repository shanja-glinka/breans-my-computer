package clisupport

import (
	"path"
	"strings"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/attachment"
)

const (
	// DemandKey names the owner's Search API credential in the computer registry.
	DemandKey = "YANDEX_SEARCH_API_KEY"
	// DemandFolder names the optional Yandex Cloud folder in the same registry.
	DemandFolder = "YANDEX_FOLDER_ID"
)

// DemandOperation reports a read-only operation of the Wordstat client.
func DemandOperation(name string) bool {
	return name == "top" || name == "trend" || name == "regions"
}

// DemandVariables reports the two declared registry names in either order.
// The folder may be absent on the computer, but its possible use is visible.
func DemandVariables(names []string) bool {
	return len(names) == 2 && (names[0] == DemandKey && names[1] == DemandFolder || names[0] == DemandFolder && names[1] == DemandKey)
}

// DemandTemplate recognizes only the three fixed commands of the demand skill.
// The executable, operation, argument positions and registry names are all fixed.
func DemandTemplate(argv, names []string) bool {
	if !DemandVariables(names) {
		return false
	}
	if len(argv) < 4 || argv[0] != "workcore" || argv[1] != "demand" || argv[3] != "{phrase}" {
		return false
	}
	if argv[2] == "regions" {
		return len(argv) == 4
	}
	return len(argv) == 6 && argv[4] == "{region}" &&
		(argv[2] == "top" && argv[5] == "{count}" || argv[2] == "trend" && argv[5] == "{period}")
}

// CommandFault names the first rule a stored command of a tool breaks when it is read as one program call.
type CommandFault string

// The faults of [CommandArgv]; the empty value is a command that reads.
const (
	// CommandReadable is the absence of a fault.
	CommandReadable CommandFault = ""
	// CommandNotText: the command is not valid UTF-8 text, or holds a NUL.
	CommandNotText CommandFault = "text"
	// CommandShell: the command holds a control construction of a shell, quoted or not.
	CommandShell CommandFault = "shell"
	// CommandQuoteOpen: the command leaves a quote open.
	CommandQuoteOpen CommandFault = "quote_open"
	// CommandNoProgram: the command is empty or names no program.
	CommandNoProgram CommandFault = "no_program"
	// CommandProgram: the program is not a name or an absolute path, or holds a placeholder.
	CommandProgram CommandFault = "program"
)

// shellConstructs are the control constructions of a shell no command holds, quoted or not: a command is run as a program with
// arguments, so none of them could mean anything but an attempt to reach a shell.
func shellConstructs() []string {
	return []string{"&&", "||", ";", "|", ">", "<", "`", "$(", "\n", "\r"}
}

// CommandArgv reads the command of a tool as the words of one program call, without a shell: words are split at spaces and tabs, a
// single or a double quote holds spaces inside a word (and ends at the same quote), and nothing is substituted. The quotes are
// removed; the placeholders `{name}` stay in the words. It is the one reading of a command: the executor of a role tool, the form
// check of a role and the desktop permissions a role needs all take their words from here, so none of them can disagree about
// which program a command runs. A command that cannot be read returns its fault and no words.
func CommandArgv(command string) ([]string, CommandFault) {
	if !utf8.ValidString(command) || strings.ContainsRune(command, 0) {
		return nil, CommandNotText
	}
	for _, c := range shellConstructs() {
		if strings.Contains(command, c) {
			return nil, CommandShell
		}
	}
	var (
		words  []string
		cur    strings.Builder
		inWord bool
		quote  rune
	)
	flush := func() {
		if inWord {
			words = append(words, cur.String())
			cur.Reset()
			inWord = false
		}
	}
	for _, r := range command {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote, inWord = r, true
		case r == ' ' || r == '\t':
			flush()
		default:
			cur.WriteRune(r)
			inWord = true
		}
	}
	if quote != 0 {
		return nil, CommandQuoteOpen
	}
	flush()
	if len(words) == 0 || words[0] == "" {
		return nil, CommandNoProgram
	}
	prog := words[0]
	if strings.ContainsAny(prog, "{}") || (strings.Contains(prog, "/") && !strings.HasPrefix(prog, "/")) {
		return nil, CommandProgram
	}
	return words, CommandReadable
}

// UsesDesktop reports whether the words call the tool directly, through the owner launcher, or through a shipped managed role command.
func UsesDesktop(argv []string) bool {
	if len(argv) == 0 {
		return false
	}
	program := path.Base(argv[0])
	if program == DesktopTool || (program == "breans" && len(argv) >= 3 && argv[1] == "desktop" &&
		(argv[2] == "run" || argv[2] == "search-input")) {
		return true
	}
	_, accepted := MatchManagedDesktopRole(argv)
	return accepted || attachment.IsDesktopSelectionCommand(argv)
}

// IsBreansDesktopCommand reports whether argv is a command of the desktop helper of Breans: the signed wrapper of a product role, an
// observation, or the input of a search field. Such a command keeps the desktop scope of a protected turn; any other command of a role is
// its author's own.
func IsBreansDesktopCommand(argv []string) bool {
	if _, signed := MatchManagedDesktopRole(argv); signed || IsDesktopObservationCommand(argv) {
		return true
	}
	return len(argv) == 5 && argv[0] == "breans" && argv[1] == "desktop" && argv[2] == "search-input"
}

// IsDesktopObservationCommand accepts the exact argument-free Desktop observations available in protected roles.
func IsDesktopObservationCommand(argv []string) bool {
	if len(argv) != 2 || argv[0] != DesktopTool {
		return false
	}
	switch argv[1] {
	case "list-apps", "list-windows", "snapshot":
		return true
	default:
		return false
	}
}
