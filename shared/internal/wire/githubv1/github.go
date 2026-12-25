// Package githubv1 describes bounded read-only selections; an agent cannot supply a URL or credentials.
package githubv1

import (
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

const (
	// Path is the signed Messenger-to-Core connector read.
	Path = wire.MachinePathPrefix + "github:read"
	// RouteClass scopes the service assertion to GitHub reads.
	RouteClass = "github-read"
)

// Selection identifies one GitHub read with no execution identity.
type Selection struct {
	// Set by Core for a bound check. Never a model argument.
	RepositoryID int64  `json:"-"`
	Op           string `json:"op"`
	Owner        string `json:"owner,omitempty"`
	Repo         string `json:"repo,omitempty"`
	Path         string `json:"path,omitempty"`
	Ref          string `json:"ref,omitempty"`
	Number       int    `json:"number,omitempty"`
	Page         int    `json:"page,omitempty"`
}

var name = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,100}$`)

func safePath(p string) bool {
	if p == "" {
		return true
	}
	if len(p) > 1024 || !utf8.ValidString(p) || strings.ContainsAny(p, "?#%\\\x00\r\n") {
		return false
	}
	for part := range strings.SplitSeq(p, "/") {
		if part == "" || part == ".." || part == "." {
			return false
		}
	}
	return true
}

// Valid checks the exact argument set and keeps path components below the selected repository.
func (s Selection) Valid() bool {
	if s.RepositoryID < 0 || s.RepositoryID != 0 && s.Op != "checks" || s.Page < 0 || s.Page > 1000 || s.Number < 0 || s.Number > 1<<31-1 {
		return false
	}
	if s.Op == "repos" {
		return s.Owner == "" && s.Repo == "" && s.Number == 0 && s.Ref == "" && s.Path == ""
	}
	if !name.MatchString(s.Owner) || !name.MatchString(s.Repo) || !safePath(s.Owner) || !safePath(s.Repo) {
		return false
	}
	switch s.Op {
	case "checks":
		return s.Number == 0 && s.Path == "" && s.Page == 0 && ValidBranch(s.Ref) && ValidRepository(s.Owner, s.Repo)
	case "issues", "pulls":
		return s.Number == 0 && s.Ref == "" && s.Path == ""
	case "issue", "pull":
		return s.Page == 0 && s.Number > 0 && s.Ref == "" && s.Path == ""
	case "file", "directory":
		return s.Number == 0 && (s.Op == "directory" || s.Path != "" && s.Page == 0) && safePath(s.Path) && safePath(s.Ref)
	}
	return false
}

// Request binds a selection to an admitted conversation turn's owner and actual funding resource.
type Request struct {
	wire.Header
	// BindOnly resolves the current connection without reading GitHub. ExpectedConnection fences background reads across reconnects.
	BindOnly             bool      `json:"bindOnly,omitempty"`
	ExpectedConnection   string    `json:"expectedConnection,omitempty"`
	ExpectedRepositoryID int64     `json:"expectedRepositoryId,omitempty"`
	PublicOnly           bool      `json:"publicOnly,omitempty"`
	OwnerID              string    `json:"ownerId"`
	HostID               string    `json:"hostId"`
	Generation           int64     `json:"generation"`
	Selection            Selection `json:"selection"`
}

// Response contains untrusted text or an opaque binding for the caller, never credentials.
type Response struct {
	wire.Header
	Text           string `json:"text"`
	Connection     string `json:"connection,omitempty"`
	BindingChanged bool   `json:"bindingChanged,omitempty"`
}
