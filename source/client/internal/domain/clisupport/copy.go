package clisupport

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// CopyStatus describes the personal program's CLI selection, without credentials or local paths.
// Version is the requested install version; Reason explains a fallback to the owner's PATH in Russian.
type CopyStatus struct {
	// Executor names the provider CLI.
	Executor string `json:"executor"`
	// Version is the registry version requested by the personal program.
	Version string `json:"version"`
	// Managed reports that the private copy passed integrity verification and was selected.
	Managed bool `json:"managed"`
	// Reason explains a PATH fallback and includes the manual install command.
	Reason string `json:"reason,omitempty"`
}

// ValidCopies accepts at most one bounded report per known executor; an absent list is a legacy host.
// Invalid input drops the whole program report, rather than storing a partial or misleading list.
func ValidCopies(copies []CopyStatus) bool {
	return validCopies(copies, IsRunnable)
}

// ValidCopyHistory validates a report already stored: the same bounds, except that a version only has to be well formed.
// The supported range moves with releases, and a copy that was inside it when reported is history, not a malformed
// report; a reader that needs a runnable copy checks [IsRunnable] itself.
func ValidCopyHistory(copies []CopyStatus) bool {
	return validCopies(copies, func(_, version string) bool { _, ok := parse(version); return ok })
}

func validCopies(copies []CopyStatus, versionOK func(executor, version string) bool) bool {
	if len(copies) > 2 {
		return false
	}
	seen := map[string]bool{}
	for _, c := range copies {
		if Install(c.Executor) == "" || !versionOK(c.Executor, c.Version) || seen[c.Executor] ||
			!utf8.ValidString(c.Reason) || len(c.Reason) > 1024 ||
			strings.IndexFunc(c.Reason, unicode.IsControl) >= 0 ||
			(c.Managed && c.Reason != "") || (!c.Managed && strings.TrimSpace(c.Reason) == "") {
			return false
		}
		seen[c.Executor] = true
	}
	return true
}
