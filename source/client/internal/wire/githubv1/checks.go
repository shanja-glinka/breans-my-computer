package githubv1

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// ErrBindingChanged means a successful identity lookup contradicted the saved grant.
var ErrBindingChanged = errors.New("github observation binding changed")

// Checks identifies the selected branch head and last push run per workflow.
// Incomplete results cannot support an automatic finding or a claim of success.
type Checks struct {
	Repository   string  `json:"repository"`
	RepositoryID int64   `json:"repositoryId"`
	Branch       string  `json:"branch"`
	Head         string  `json:"head"`
	Complete     bool    `json:"complete"`
	Runs         []Check `json:"runs"`
}

// Check contains no job logs, actor, commit message or caller-provided link.
type Check struct {
	Workflow   int64     `json:"workflowId"`
	Run        int64     `json:"runId"`
	Number     int       `json:"number"`
	Attempt    int       `json:"attempt"`
	Status     string    `json:"status"`
	Conclusion string    `json:"conclusion,omitempty"`
	Updated    time.Time `json:"updated"`
	Link       string    `json:"link"`
}

var (
	branch = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._/-]{0,127}$`)
	digest = regexp.MustCompile(`^[a-f0-9]{40}$`)
)

// ValidBranch restricts connector branch lookups to plain, bounded Git ref components.
func ValidBranch(ref string) bool {
	if !branch.MatchString(ref) || strings.Contains(ref, "..") || strings.HasSuffix(ref, ".") {
		return false
	}
	for part := range strings.SplitSeq(ref, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}

// ValidRepository permits two named path components without path aliases.
func ValidRepository(owner, repo string) bool {
	return name.MatchString(owner) && name.MatchString(repo) && safePath(owner) && safePath(repo)
}

// ValidHead accepts a full GitHub commit object ID.
func ValidHead(head string) bool { return digest.MatchString(head) }

// RunLink constructs the public web address of the specified run from validated identifiers.
func RunLink(repository string, run int64) string {
	return fmt.Sprintf("https://github.com/%s/actions/runs/%d", repository, run)
}
