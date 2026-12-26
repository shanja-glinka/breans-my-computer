package work

import (
	"cmp"
	"fmt"
	"path"
	"slices"
	"strings"
)

const maxStackNames = 10

// maxStackRuns bounds the number of runners one folder reports.
const maxStackRuns = 10

// maxStackMissing bounds the number of missing programs one folder reports.
const maxStackMissing = 6

// ProjectStack describes a project in closed-list words for technologies, supported runners and what the computer lacks.
type ProjectStack struct {
	Names []string
	Runs  []string
	// Missing names the programs the project needs and the computer does not have, bubblewrap among them, or guard when the
	// computer cannot keep the code of the project away from the files of the owner. A program that does not report it sends none.
	Missing []string
}

// normalizeProjectStack drops unrecognized and duplicate words and bounds the lists. Nil denotes an unknown stack.
func normalizeProjectStack(stack *ProjectStack) *ProjectStack {
	if stack == nil {
		return nil
	}
	return &ProjectStack{
		Names:   stackWords(stack.Names, []string{"node", "go", "python", "django", "php", "laravel", "ruby", "rails", "rust", "java", "kotlin", "dotnet", "swift", "make", "just", "task", "static"}, maxStackNames),
		Runs:    stackWords(stack.Runs, []string{"npm", "pnpm", "yarn", "go", "python", "php", "make", "just", "task", "scripts", "bun", "cargo", "gradle", "maven", "dotnet", "ruby"}, maxStackRuns),
		Missing: stackWords(stack.Missing, []string{"node", "pnpm", "yarn", "go", "uv", "python", "poetry", "php", "composer", "make", "just", "task", "bubblewrap", "guard", "bun", "cargo", "java", "gradle", "maven", "dotnet", "ruby"}, maxStackMissing),
	}
}

func stackWords(words, allowed []string, limit int) []string {
	out := make([]string, 0, min(len(words), limit))
	for _, word := range words {
		if slices.Contains(allowed, word) && !slices.Contains(out, word) {
			out = append(out, word)
			if len(out) == limit {
				break
			}
		}
	}
	return out
}

// description gives the team and its assistant the same bounded description of which parts can run and what the computer lacks.
func (s *ProjectStack) description() string {
	stack := normalizeProjectStack(s)
	if stack == nil {
		return ""
	}
	names := stack.Names
	if len(names) == 0 {
		names = stack.Runs
	}
	var text string
	switch {
	case len(names) == 0:
		text = "Project stack unrecognized. Read and edit files, and report which checks could be run."
	case len(stack.Runs) == 0:
		text = "Project stack: " + strings.Join(names, ", ") + ". This computer cannot run its checks or site through the built-in project tools. Skip project_run and project_look for these parts, verify by reading, and tell the owner what was left unrun."
	default:
		text = "Project stack: " + strings.Join(names, ", ") + ". Built-in project tools can run only the parts that use " + strings.Join(stack.Runs, ", ") + ". Verify the remaining parts by reading and tell the owner what was left unrun."
	}
	if len(stack.Missing) > 0 {
		missing := slices.Clone(stack.Missing)
		if i := slices.Index(missing, "guard"); i >= 0 {
			missing[i] = "a working guard that keeps the project's code away from the owner's files"
		}
		text += " Missing on this computer: " + strings.Join(missing, ", ") + ". Do not try to run what needs it, and tell the owner that it is missing."
	}
	return text
}

// RunFact records a project command or page observation from the computer's journal.
type RunFact struct {
	Kind, Name, Dir                  string
	AttemptID, ParticipantID, ItemID string
	Tree, Reason                     string
	ExitCode                         int
	TimedOut, ByChecker              bool
	AtMs                             int64
	Page                             *RunPage
}

// RunPage records what the computer saw on the page, without the URL or browser logs.
type RunPage struct {
	Title, Text                       string
	Width, ConsoleErrors, FailedSteps int
}

const (
	titleRunFacts    = "What the computer ran for this work"
	maxRunFactsBytes = 2 << 10
	maxRunFactsLines = 12
	maxRunPageBytes  = 1200
)

func (s State) showsRunFacts(it Item) bool {
	if it.AssigneeID == s.cooperator() && it.AssigneeID != "" {
		return it.internalPart() || s.Project.group(it.ID) >= 0 || s.Project.organizer(it.ID) ||
			it.Kind == ItemKindCoordination && len(s.awaitingAcceptance(it.AssigneeID)) > 0
	}
	if it.AssigneeID != s.Work.RepresentativeID || it.AssigneeID == "" {
		return false
	}
	return isHumanRoot(it) || len(s.awaitingAcceptance(it.AssigneeID)) > 0
}

// assignmentRuns limits the computer's work-wide journal to the assignment
// being judged. A coordination turn can cover several pending packets. Older
// journals without item ids are ambiguous as soon as a second root exists.
func (s State) assignmentRuns(ii int, facts []RunFact) []RunFact {
	if facts == nil {
		return nil
	}
	it := s.Items[ii]
	roots := map[int]bool{s.assignmentRoot(ii): true}
	if it.Kind == ItemKindCoordination || it.AssigneeID == s.Work.RepresentativeID && !isHumanRoot(it) {
		for _, part := range s.awaitingAcceptance(it.AssigneeID) {
			roots[s.assignmentRoot(part)] = true
		}
	}
	unlinked := s.Project == nil && len(roots) == 1
	for i, candidate := range s.Items {
		if isHumanRoot(candidate) && !roots[i] {
			unlinked = false
			break
		}
	}
	out := make([]RunFact, 0, len(facts))
	for _, fact := range facts {
		if fact.AttemptID != "" {
			if ai := s.attemptIndex(fact.AttemptID); ai >= 0 {
				attempt := s.Attempts[ai]
				if fact.ItemID != "" && fact.ItemID != attempt.ItemID {
					continue
				}
				fact.ItemID = attempt.ItemID
			}
		}
		if fact.ItemID == "" {
			if !unlinked {
				continue
			}
		} else if i := s.itemIndex(fact.ItemID); i < 0 || !roots[s.assignmentRoot(i)] {
			continue
		}
		out = append(out, fact)
	}
	return out
}

func (c *contextBuilder) runFactsSection(facts []RunFact) {
	if facts == nil {
		return
	}
	slices.SortStableFunc(facts, func(a, b RunFact) int {
		if (a.ItemID == "") != (b.ItemID == "") {
			if a.ItemID == "" {
				return 1
			}
			return -1
		}
		if a.ItemID != "" && a.AtMs != b.AtMs {
			return cmp.Compare(b.AtMs, a.AtMs)
		}
		if a.ByChecker != b.ByChecker {
			if a.ByChecker {
				return -1
			}
			return 1
		}
		return cmp.Compare(b.AtMs, a.AtMs)
	})
	var out strings.Builder
	fmt.Fprintf(&out, "## %s\n", titleRunFacts)
	if len(facts) > 0 {
		out.WriteString("Past runs only. Read-only access alone cannot prove independent review. Match the exact tree and current conditions before citing a check.\n")
	}
	limit := min(maxRunFactsBytes, c.room()-1)
	lines := 0
	for _, fact := range facts {
		if fact.Kind != "run" && fact.Kind != "check" && fact.Kind != "look" {
			continue
		}
		source := "write access"
		if fact.ByChecker {
			source = "read-only"
		}
		name := oneLine(fact.Name, 96)
		if strings.ContainsAny(name, "/\\") {
			name = ""
		}
		place := ""
		if dir := path.Clean(fact.Dir); fact.Dir != "" && dir != "." && !path.IsAbs(dir) && !strings.HasPrefix(dir, "..") && !strings.Contains(dir, "\\") {
			place = " in " + frameToken(oneLine(dir, 96))
		}
		line := fmt.Sprintf("- %s %s%s | %s %s | item %s | at %d ms", fact.Kind, frameToken(name), place, source, frameToken(oneLine(fact.ParticipantID, 96)), frameToken(oneLine(fact.ItemID, 96)), fact.AtMs)
		if fact.AttemptID != "" {
			line += " | attempt " + frameToken(oneLine(fact.AttemptID, 96))
		}
		if projectCommitID(fact.Tree) {
			line += " | tree " + fact.Tree
		} else {
			line += " | tree unknown"
		}
		switch {
		case fact.TimedOut:
			line += " | timed out"
		case fact.Reason != "":
			line += " | " + runReason(fact.Reason)
		default:
			line += fmt.Sprintf(" | exit %d", fact.ExitCode)
		}
		if page := fact.Page; page != nil {
			line += fmt.Sprintf(" | page %s, %d px, %d console errors, %d failed steps", frameToken(oneLine(page.Title, 96)), page.Width, page.ConsoleErrors, page.FailedSteps)
		}
		if out.Len()+len(line)+1 > limit || lines >= maxRunFactsLines {
			break
		}
		out.WriteString(line + "\n")
		lines++
		if fact.Page != nil && fact.Page.Text != "" && lines+2 <= maxRunFactsLines {
			room := min(maxRunPageBytes, limit-out.Len()-128)
			if room > 0 {
				text := strings.Join(strings.Fields(fact.Page.Text), " ")
				page, _ := frame(oneLine(fact.AttemptID, 96), "page-observation", oneLine(fact.ParticipantID, 96), "computer", text, room)
				if !strings.HasSuffix(page, "\n") {
					page += "\n" // a cut text ends without one
				}
				if out.Len()+len(page) <= limit && lines+strings.Count(page, "\n") <= maxRunFactsLines {
					out.WriteString(page)
					lines += strings.Count(page, "\n")
				}
			}
		}
	}
	if lines == 0 {
		out.WriteString("No matching run in the available journal.\n")
	}
	if out.Len() > limit {
		c.omitted = append(c.omitted, titleRunFacts)
		return
	}
	c.out.WriteString(out.String())
	c.out.WriteString("\n")
}

// runReason keeps journal codes in the prompt without exposing diagnostic text or paths.
func runReason(reason string) string {
	if len(reason) > 48 || strings.ContainsFunc(reason, func(r rune) bool {
		return r != '_' && (r < 'a' || r > 'z')
	}) {
		return "run failed"
	}
	return reason
}
