package projectkit

import (
	"regexp"
	"runtime"
	"slices"
	"strings"
)

// The files of make, just and task are read line by line for the names they give: the program itself reads the rest when it runs. A name
// that is missed can still be reached through a script of the project; a name that is wrong only fails.

func makefiles() []string { return []string{"GNUmakefile", "makefile", "Makefile"} }

func justfiles() []string { return []string{"justfile", "Justfile", "JUSTFILE", ".justfile"} }

func taskfiles() []string {
	return []string{
		"Taskfile.yml", "taskfile.yml", "Taskfile.yaml", "taskfile.yaml",
		"Taskfile.dist.yml", "taskfile.dist.yml", "Taskfile.dist.yaml", "taskfile.dist.yaml",
	}
}

var (
	targetName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`)
	taskName   = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.:/-]*$`)
	recipeName = regexp.MustCompile(`^@?([A-Za-z_][A-Za-z0-9_-]*)([\s:].*)$`)
	// ofTarget is a variable of one target: "test: CFLAGS += -g".
	ofTarget = regexp.MustCompile(`^\s*(?:(?:export|override|private|unexport)\s+)*[A-Za-z_][A-Za-z0-9_.-]*\s*[:+?!]*=`)
	inParens = regexp.MustCompile(`\([^)]*\)`)
	hidden   = regexp.MustCompile(`\binternal:\s*true\b`)
)

func adder(out *[]string) func(name string) {
	return func(name string) {
		if !slices.Contains(*out, name) {
			*out = append(*out, name)
		}
	}
}

// makeTargets lists the targets a person calls: no pattern, no special target, and of the ones that look like a file only what is
// declared not to be one.
func makeTargets(text string) []string {
	var found, phony []string
	add := adder(&found)
	define := false
	for line := range strings.Lines(strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\\\n", " ")) {
		if strings.HasPrefix(line, "\t") {
			continue // a line of a recipe
		}
		line, _, _ = strings.Cut(line, "#")
		if words := strings.Fields(line); len(words) > 0 && (words[0] == "define" || words[0] == "endef") {
			define = words[0] == "define"
			continue
		}
		left, right, ok := strings.Cut(line, ":")
		if !ok || define || strings.ContainsAny(left, "=$(%") || strings.HasPrefix(strings.TrimLeft(right, ":"), "=") || ofTarget.MatchString(right) {
			continue
		}
		for name := range strings.FieldsSeq(left) {
			if name == ".PHONY" {
				phony = append(phony, strings.Fields(strings.TrimLeft(right, ":"))...)
			} else if targetName.MatchString(name) {
				add(name)
			}
		}
	}
	return slices.DeleteFunc(found, func(name string) bool { return strings.Contains(name, ".") && !slices.Contains(phony, name) })
}

// justRecipes lists the recipes a person calls without an argument on this system.
func justRecipes(text string) []string {
	var out []string
	add := adder(&out)
	attributes, open := "", ""
	for line := range strings.Lines(text) {
		line = strings.TrimRight(line, " \t\r\n")
		if open != "" {
			if strings.Count(line, open)%2 == 1 {
				open = ""
			}
			continue
		}
		if line == "" || strings.ContainsRune(" \t#", rune(line[0])) {
			continue // a line of a recipe or a comment
		}
		if i := slices.IndexFunc([]string{"'''", `"""`, "```"}, func(q string) bool { return strings.Count(line, q)%2 == 1 }); i >= 0 {
			open = []string{"'''", `"""`, "```"}[i]
			continue
		}
		if line[0] == '[' {
			attributes += line
			continue
		}
		mine := attributes
		attributes = ""
		m := recipeName.FindStringSubmatch(line)
		if len(m) == 0 || strings.HasPrefix(m[1], "_") || !recipeRuns(m[2]) || !forThisSystem(mine) {
			continue
		}
		add(m[1])
	}
	return out
}

// recipeRuns reports the rest of the first line of a recipe that asks for no argument.
func recipeRuns(rest string) bool {
	depth, quote, word := 0, rune(0), ""
	asks := false
	end := func() {
		asks = asks || word != "" && !strings.Contains(word, "=") && !strings.HasPrefix(word, "*")
		word = ""
	}
	for i, r := range rest {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			}
		case strings.ContainsRune("'\"`", r):
			quote = r
		case r == '(':
			depth++
		case r == ')':
			depth--
		case depth > 0:
		case r == ':':
			end()
			return !asks && !strings.HasPrefix(rest[i:], ":=")
		case r == ' ' || r == '\t':
			end()
		default:
			word += string(r)
		}
	}
	return false
}

// forThisSystem reports attributes of a recipe that neither hide it nor leave it to other systems.
func forThisSystem(attributes string) bool {
	words := strings.FieldsFunc(inParens.ReplaceAllString(attributes, ""), func(r rune) bool { return strings.ContainsRune("[], :'\"", r) })
	systems, mine := 0, false
	for _, w := range words {
		switch w {
		case "private":
			return false
		case "linux", "macos", "windows", "unix", "openbsd", "freebsd", "netbsd", "dragonfly":
			systems++
			mine = mine || w == "unix" || w == map[string]string{"darwin": "macos"}[runtime.GOOS] || w == runtime.GOOS
		}
	}
	return systems == 0 || mine
}

// taskNames lists the tasks of a Taskfile but for the internal ones and the patterns.
func taskNames(text string) []string {
	var out []string
	add := adder(&out)
	inTasks, depth, inner, name := false, -1, -1, ""
	flush := func() {
		if name != "" {
			add(name)
		}
		name, inner = "", -1
	}
	for line := range strings.Lines(text) {
		line = strings.TrimRight(line, " \t\r\n")
		body := strings.TrimLeft(line, " ")
		if body == "" || body[0] == '#' {
			continue
		}
		at := len(line) - len(body)
		switch {
		case at == 0:
			flush()
			inTasks, depth = strings.HasPrefix(line, "tasks:"), -1
		case !inTasks:
		case depth < 0 || at == depth:
			flush()
			depth = at
			key, rest, ok := strings.Cut(body+" ", ": ")
			key = strings.Trim(strings.TrimSpace(key), "'\"")
			if ok && taskName.MatchString(key) && !hidden.MatchString(rest) {
				name = key
			}
		case at > depth:
			if inner < 0 {
				inner = at
			}
			if at == inner && strings.HasPrefix(body, "internal:") && hidden.MatchString(body) {
				name = ""
			}
		}
	}
	flush()
	return out
}
