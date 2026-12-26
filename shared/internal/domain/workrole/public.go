package workrole

import (
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/facts"
)

// Public roles (IMPL-071, step Z8). A role of a person is private until its owner publishes ONE saved revision of it with a
// description of what it does, when to use it and how it works. The access to a role revision is four separate questions and
// each has its own answer here; none of them is [KeyVisibleTo], which stays "a built-in role, or the own role of the owner" and is
// what [Revision.Own] is built on, so a foreign public role is never taken for an own one:
//
//   - Own: the owner of the role. Reads and changes every revision of it.
//   - PublicRead: the published revision of a public role that is neither archived nor hidden by an administrator. It is the
//     one revision a person who is not the owner reads, shown in the catalogue and copied.
//   - PinNew: whether a pool may take the revision as a NEW pin: the latest revision of a built-in role or of an own role that is
//     not archived, or a revision that passes PublicRead.
//   - PinnedRead: whether a revision a team already pins may still be read: through a pin of an assembly of the reader, or of the
//     confirmed team revision of a public pool that is not hidden. Taking a role back from the public (unpublish, archive) never
//     breaks a pin; hiding by an administrator stops every public basis, and leaves the assemblies of the people who pinned it.

// The visibility of a role.
const (
	// VisibilityPrivate: only its owner reads the role.
	VisibilityPrivate = "private"
	// VisibilityPublic: the published revision of the role is read by everyone, until it is archived or hidden.
	VisibilityPublic = "public"
)

// MaxDescriptionBytes bounds the description of a role.
const MaxDescriptionBytes = 2 << 10

// MaxPublicSearchBytes bounds the words a catalogue of roles is searched by.
const MaxPublicSearchBytes = 128

// The errors of the publication of a role. A role the actor may not use is [ErrRoleNotFound], told apart from an unknown one
// by nobody.
var (
	// ErrRoleNotFound reports a role that does not exist or that the actor may not use in this way.
	ErrRoleNotFound = errors.New("work role: not found")
	// ErrNotPublished reports a role that is not public (or is hidden by an administrator) where a public role was asked.
	ErrNotPublished = errors.New("work role: not published")
	// ErrRevisionNotOfRole reports a revision that is not a revision of the role it was named for.
	ErrRevisionNotOfRole = errors.New("work role: the revision belongs to another role")
	// ErrArchived reports a role that is archived where an active one was asked.
	ErrArchived = errors.New("work role: archived")
	// ErrCopyConflict reports a request key of a copy that already names a copy of another role.
	ErrCopyConflict = errors.New("work role: the request key already names a copy of another role")
)

// ValidDescription checks the description a role is published with and returns it trimmed: 1 to [MaxDescriptionBytes] bytes of
// valid text without NUL.
func ValidDescription(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > MaxDescriptionBytes || !utf8.ValidString(s) || strings.ContainsRune(s, 0) {
		return "", invalid("description", "must be 1 to 2048 bytes of text")
	}
	return s, nil
}

// State is what the answers of this file are built on: the facts of one role, as the database holds them.
type State struct {
	RoleID string
	Key    string
	// Builtin is a role of the installed catalogue (owner scope template): open to everyone by its scope.
	Builtin bool
	// OwnerID is the owner of an own role, "" for a built-in role.
	OwnerID string
	// Public is the visibility of the role; PublishedRevisionID is the revision it publishes, "" while it is private.
	Public              bool
	PublishedRevisionID string
	// Hidden is set while an administrator withholds the role; Archived while its owner has put it in the archive.
	Hidden   bool
	Archived bool
}

// Own reports whether the person is the owner of the role.
func (s State) Own(userID string) bool { return !s.Builtin && userID != "" && s.OwnerID == userID }

// PublicRead reports whether the revision is the one a person who is not the owner may read: the published revision of a
// public role that is neither archived nor hidden. Every revision of a built-in role is read by everyone.
func (s State) PublicRead(revisionID string) bool {
	if s.Builtin {
		return revisionID != ""
	}
	return s.Public && s.PublishedRevisionID != "" && s.PublishedRevisionID == revisionID && !s.Hidden && !s.Archived
}

// PinNew reports whether the person may pin the revision in a pool anew, given whether it is the latest revision of the role:
// the latest revision of a built-in role or of an own role that is not archived, or a revision that passes [State.PublicRead].
func (s State) PinNew(userID, revisionID string, latest bool) bool {
	if s.Builtin {
		return latest
	}
	if s.PublicRead(revisionID) {
		return true
	}
	return s.Own(userID) && !s.Archived && latest
}

// PinnedRead reports whether a revision the role has in a team may still be read, given whether the team is an assembly of the
// reader (ownAssembly) and whether it is the confirmed team revision of a public pool that is not hidden (publicTeam). A role
// hidden by an administrator is read by no public basis.
func (s State) PinnedRead(ownAssembly, publicTeam bool) bool {
	return ownAssembly || (publicTeam && !s.Hidden)
}

// The codes of the reasons a role cannot be in the team of a public pool; they are machine names.
const (
	// CodeRoleUnknown: the revision a pin names is not a revision of any role.
	CodeRoleUnknown = "role_unknown"
	// CodeRolePrivate: the role is not public.
	CodeRolePrivate = "role_private"
	// CodeRoleRevisionNotPublished: the role is public but the pin is not its published revision.
	CodeRoleRevisionNotPublished = "role_revision_not_published"
	// CodeRoleArchived: the role is in the archive of its owner.
	CodeRoleArchived = "role_archived"
	// CodeRoleHidden: an administrator withholds the role.
	CodeRoleHidden = "role_hidden"
)

// TeamPin is one role revision a participant of a team holds.
type TeamPin struct {
	AgentID    string
	Key        string
	RevisionID string
}

// PublicTeamIssue is one role that stops a team from being the team of a public pool: why, and which role.
type PublicTeamIssue struct {
	Code string
	Key  string
}

// PublicTeamError reports the roles of a team a public pool cannot hold, all of them, so one answer tells the owner what to
// publish. The text carries the codes and the keys only, never a name or an instruction.
type PublicTeamError struct{ Roles []PublicTeamIssue }

// Error implements error.
func (e *PublicTeamError) Error() string {
	parts := make([]string, 0, len(e.Roles))
	for _, r := range e.Roles {
		parts = append(parts, r.Code+":"+r.Key)
	}
	return "the team of a public pool holds roles that are not public: " + strings.Join(parts, ", ")
}

// CheckPublicTeam judges the pins of a team a public pool would hold. A built-in role passes; a pin carried unchanged from the
// confirmed team revision (the same participant, role and revision) passes whatever the role is now, so unpublishing a role does not
// make the pool impossible to edit; every other pin must pass [State.PublicRead], an own role in the archive or hidden included
// (an archived own role takes no new pin anywhere). states are the facts of the roles by the revision id a pin names; a revision
// that has none is unknown. The result is nil, or the *[PublicTeamError] naming every role that stops the team, once each.
func CheckPublicTeam(pins, carried []TeamPin, states map[string]State) *PublicTeamError {
	var issues []PublicTeamIssue
	seen := map[PublicTeamIssue]bool{}
	for _, p := range pins {
		st, ok := states[p.RevisionID]
		issue := PublicTeamIssue{Key: p.Key}
		switch {
		case ok && st.Builtin:
			continue
		case slices.Contains(carried, p):
			continue
		case !ok:
			issue.Code = CodeRoleUnknown
		case st.Hidden:
			issue.Code = CodeRoleHidden
		case st.Archived:
			issue.Code = CodeRoleArchived
		case !st.Public:
			issue.Code = CodeRolePrivate
		case !st.PublicRead(p.RevisionID):
			issue.Code = CodeRoleRevisionNotPublished
		default:
			continue
		}
		if !seen[issue] {
			seen[issue] = true
			issues = append(issues, issue)
		}
	}
	if len(issues) == 0 {
		return nil
	}
	return &PublicTeamError{Roles: issues}
}

// PublicTool is a tool as the public projection of a role shows it: exactly what the owner's computer would run.
type PublicTool = Tool

// PublicSkill is a skill pinned by the published revision of a role as everyone reads it: its name, when to use it, its text and
// its tools with the program, the arguments and the paths. The identifiers of the skill and of its revision, and its key, are not
// part of it: they belong to the library of the author.
type PublicSkill struct {
	Name      string
	WhenToUse string
	Body      string
	Tools     []Tool
}

// PublicProjection is the whole content a person who is not the owner reads of a public role, and nothing else. The publication
// dialog shows the author exactly this before it is confirmed, and the card shows the reader the same before the role is used
// (D-137: a tool is not forbidden unless the owner of the computer refuses it). The capabilities of the revision, the identifiers
// of its skills and the owner of the role are not in it; the author is only a display name.
type PublicProjection struct {
	Facts  []facts.Fact
	RoleID string
	// Key is the key the role has when a pool pins it.
	Key         string
	RevisionID  string
	Revision    int
	Name        string
	Description string
	Workspace   string
	// Instructions is the text of the role as written.
	Instructions string
	Skills       []PublicSkill
	Tools        []Tool
	Checks       []Check
	// Builtin is true for a role of the installed catalogue; its author is the product.
	Builtin bool
	// Author is the display name of the author, "" for a built-in role.
	Author      string
	PublishedAt time.Time
}

// Project builds the public projection of a revision with the description and the author of its role.
func Project(rev Revision, description, author string, builtin bool, publishedAt time.Time) PublicProjection {
	skills := make([]PublicSkill, 0, len(rev.Skills))
	for _, s := range rev.Skills {
		skills = append(skills, PublicSkill{Name: s.Name, WhenToUse: s.Description, Body: s.Body, Tools: slices.Clone(s.Tools)})
	}
	return PublicProjection{
		Facts:  facts.Public(rev.Facts),
		RoleID: rev.RoleID, Key: rev.Key, RevisionID: rev.ID, Revision: rev.Revision, Name: rev.Name, Description: description, Workspace: rev.Workspace,
		Instructions: rev.Instructions, Skills: skills, Tools: slices.Clone(rev.Tools), Checks: slices.Clone(rev.Checks), Builtin: builtin,
		Author: author, PublishedAt: publishedAt,
	}
}
