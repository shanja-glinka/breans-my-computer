package thread

import "github.com/shanja-glinka/agent-threads/services/main/internal/domain/user"

// Access is the single owner of the discussion access rules of IMPL-005 and
// IMPL-006: only approved users take part; a public thread may be read and
// answered by any approved user; a private thread only by its participants;
// only the author changes visibility; the author or an administrator
// changes which agents take part. An information thread (D-67) is the one
// exception to admission: guests and people not (yet) admitted read it, and
// nobody writes to or manages it through the API. Every scenario asks Access
// and never re-implements the checks.
type Access struct{}

// AuthorizeActor checks that the person may use the discussion slice at all.
// It returns [user.ErrSignInRequired] for a guest and [user.ErrNotApproved]
// for pending or blocked users.
func (Access) AuthorizeActor(actor user.User) error {
	if actor.IsGuest() {
		return user.ErrSignInRequired
	}
	if !actor.IsApproved() {
		return user.ErrNotApproved
	}
	return nil
}

// CanRead reports whether a user who is (or is not) a participant may read
// the thread. Posting a reply follows the same rule.
func (Access) CanRead(t Thread, participant bool) bool {
	return t.DeletedAt == nil && (t.IsPublic() || participant)
}

// CanReadWithoutAdmission reports whether t is readable by anyone at all,
// a guest without a session and a pending or blocked person included: only
// a live information thread is (D-67).
func (Access) CanReadWithoutAdmission(t Thread) bool {
	return t.DeletedAt == nil && t.IsInfo()
}

// AuthorizeNotificationPreference checks that actor may store a personal
// notification preference (mute) for the readable thread t. It returns
// [ErrInfoReadOnly] for an information thread, whose news reach people by
// channel subscription instead (D-68), and otherwise the admission outcome
// of [Access.AuthorizeActor].
func (p Access) AuthorizeNotificationPreference(t Thread, actor user.User) error {
	if t.IsInfo() {
		return ErrInfoReadOnly
	}
	return p.AuthorizeActor(actor)
}

// AuthorizeSubscription checks that actor may subscribe to or unsubscribe
// from an information channel (D-68): any signed-in person but a blocked
// one. It returns [user.ErrSignInRequired] for a guest and
// [user.ErrNotApproved] for a blocked person.
func (Access) AuthorizeSubscription(actor user.User) error {
	if actor.IsGuest() {
		return user.ErrSignInRequired
	}
	if actor.Status == user.StatusBlocked {
		return user.ErrNotApproved
	}
	return nil
}

// AuthorizeVisibilityChange checks that actorID may change the visibility of
// t. It returns [ErrInfoReadOnly] for an information thread and
// [ErrNotAuthor] for everyone but the author.
func (Access) AuthorizeVisibilityChange(t Thread, actorID string) error {
	if t.IsInfo() {
		return ErrInfoReadOnly
	}
	if !t.IsAuthor(actorID) {
		return ErrNotAuthor
	}
	return nil
}

// AuthorizeCompositionChange checks that actor may change which agents take
// part in t (D-39): the author of the thread or an administrator. It
// returns [ErrInfoReadOnly] for an information thread, in which agents never
// take part, and [ErrNotAuthor] for everyone else.
func (Access) AuthorizeCompositionChange(t Thread, actor user.User) error {
	if t.IsInfo() {
		return ErrInfoReadOnly
	}
	return authorOrAdmin(t, actor)
}

// AuthorizeTitleRetry checks that actor may ask the ambient to name t
// again (D-43): the author of the thread or an administrator, and only
// while naming has failed. It returns [ErrInfoReadOnly] for an information
// thread, which the ambient never names, [ErrNotAuthor] for everyone else
// and [ErrTitleNotFailed] when the thread is pending or already named.
func (Access) AuthorizeTitleRetry(t Thread, actor user.User) error {
	if t.IsInfo() {
		return ErrInfoReadOnly
	}
	if err := authorOrAdmin(t, actor); err != nil {
		return err
	}
	if t.TitleState != TitleFailed {
		return ErrTitleNotFailed
	}
	return nil
}

// authorOrAdmin is the shared rule of the operations an author or an
// administrator may perform on a thread.
func authorOrAdmin(t Thread, actor user.User) error {
	if !t.IsAuthor(actor.ID) && !actor.IsAdmin() {
		return ErrNotAuthor
	}
	return nil
}

// AuthorizeAdmission requires the author to admit people to a private thread after the caller has checked management access.
func (Access) AuthorizeAdmission(t Thread, actorID string) error {
	if t.Visibility == VisibilityPrivate && !t.IsAuthor(actorID) {
		return ErrNotAuthor
	}
	return nil
}

// AuthorizeMessageChange requires current thread readability at the caller and
// own human authorship. Administrators gain no right over someone else's words.
func (p Access) AuthorizeMessageChange(t Thread, m Message, actor user.User) error {
	if err := p.AuthorizeActor(actor); err != nil {
		return err
	}
	if t.IsInfo() {
		return ErrInfoReadOnly
	}
	if t.DeletedAt != nil || m.ThreadID != t.ID {
		return ErrNotFound
	}
	if m.AuthorKind != AuthorHuman || m.AuthorID != actor.ID {
		return ErrMessageNotAuthor
	}
	if m.DeletedAt != nil {
		return ErrMessageDeleted
	}
	return nil
}
