package user

import (
	"fmt"
	"strings"
	"time"
)

// Status is the admission state of a user as decided by an administrator.
// Signing in never changes it; only administrative actions do.
type Status string

// Admission states. A person starts as StatusPending, is admitted with
// StatusApproved and loses participation rights with StatusBlocked.
const (
	StatusPending  Status = "pending"
	StatusApproved Status = "approved"
	StatusBlocked  Status = "blocked"
)

// ParseStatus converts a stored string into a Status and rejects unknown
// values with a [ValidationError].
func ParseStatus(raw string) (Status, error) {
	switch s := Status(raw); s {
	case StatusPending, StatusApproved, StatusBlocked:
		return s, nil
	default:
		return "", newValidationError("status", fmt.Sprintf("unknown value %q", raw))
	}
}

// Role is the authority level of a user. Roles are granted by configuration on
// first sign-in (D-26) or by an administrator; a profile edit never changes it.
type Role string

// Authority levels.
const (
	RoleMember Role = "member"
	RoleAdmin  Role = "admin"
)

// ParseRole converts a stored string into a Role and rejects unknown values
// with a [ValidationError].
func ParseRole(raw string) (Role, error) {
	switch r := Role(raw); r {
	case RoleMember, RoleAdmin:
		return r, nil
	default:
		return "", newValidationError("role", fmt.Sprintf("unknown value %q", raw))
	}
}

// User is a person identified by a stable provider subject. Email and profile
// fields are display data refreshed on each sign-in; identity is GoogleSubject
// (Google's sub, or "dev:<email>" for the development bypass). AvatarURL is
// the picture the provider supplied; AvatarMediaID is the uploaded profile
// picture (IMPL-008), which takes precedence when set and survives sign-ins.
// Version starts at 1 and grows by one on every stored change; realtime
// events carry it as an informational counter for diagnostics and future
// ordering. IsSystem marks the publisher account of information threads
// (D-67): it never signs in, is never listed or shown as a person and never
// receives notices.
//
// The zero User (empty ID) is a guest: a reader without a session, admitted
// only to information threads.
type User struct {
	ID            string
	GoogleSubject string
	Email         string
	DisplayName   string
	AvatarURL     string
	AvatarMediaID string
	Status        Status
	Role          Role
	Version       int64
	IsSystem      bool
	// PasscodeSet reports that the user has a passcode for private chats (D-154); filled for the current user only.
	PasscodeSet bool
	// PrivateUntil is when the private-chat unlock of the current sign-in session ends, in unix seconds; 0 is locked
	// (D-154). It belongs to the session, not to the user, and is filled for the current user only.
	PrivateUntil int64
	// TermsVersion is the version of the rules and terms the person accepted (D-171); empty before any consent.
	TermsVersion string
	// TermsAcceptedAt is when the person accepted TermsVersion; zero before any consent.
	TermsAcceptedAt time.Time
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// CurrentTermsVersion names the rules and terms a person accepts to register (D-171): the user agreement and the
// community rules of the section «About the product» as published on 23.11.2026. A new version of the documents gets a new
// value here, and every person accepts it once more before participating again.
const CurrentTermsVersion = "2026-11-23"

// AcceptedTerms reports whether the person accepted the current rules and terms ([CurrentTermsVersion], D-171).
func (u User) AcceptedTerms() bool {
	return u.TermsVersion == CurrentTermsVersion
}

// Participation is the admission status the owners of participation act on (D-171): an approved person who has not
// accepted the current terms has not finished registering and participates as [StatusPending]; every other status is
// returned unchanged. Identity keeps reporting the stored status to the person themself, so the client can ask for
// the consent instead of the administrator's decision.
func (u User) Participation() Status {
	if u.Status == StatusApproved && !u.AcceptedTerms() {
		return StatusPending
	}
	return u.Status
}

// AsParticipant returns the person with the admission the owners of participation act on ([User.Participation]): a
// scenario that reloads its actor from storage authorizes this copy, so an approved person without the consent of
// D-171 is treated as pending there too, exactly as the edge signs them.
func (u User) AsParticipant() User {
	u.Status = u.Participation()
	return u
}

// Participant passes a stored person through [User.AsParticipant] and keeps a lookup error as it is, so a scenario
// that reloads its actor authorizes with user.Participant(users.FindByID(ctx, id)) (D-171).
func Participant(u User, err error) (User, error) {
	if err != nil {
		return u, err
	}
	return u.AsParticipant(), nil
}

// AuthorizeTermsConsent checks that the person may accept the rules and terms (D-171): only an approved person can,
// because the consent finishes a registration the administrator has already admitted. It returns [ErrNotFound] for a
// system account and [ErrNotApproved] for a pending or blocked person.
func (u User) AuthorizeTermsConsent() error {
	if u.IsSystem {
		return ErrNotFound
	}
	if !u.IsApproved() {
		return ErrNotApproved
	}
	return nil
}

// SystemSubjectPrefix marks the provider subjects of system accounts (the
// publisher is "system:breans"). No identity provider issues such a
// subject: Google subjects are numeric and the development bypass mints
// "dev:<email>".
const SystemSubjectPrefix = "system:"

// AuthorizeSignIn checks that a person identified by subject may sign in as
// the stored user u (the zero User when nobody with that subject exists
// yet). A reserved system subject or a system account is refused with
// [ErrInvalidToken], exactly like a credential that failed verification, so
// the publisher of information threads can never obtain a session.
func AuthorizeSignIn(subject string, u User) error {
	if strings.HasPrefix(subject, SystemSubjectPrefix) || u.IsSystem {
		return ErrInvalidToken
	}
	return nil
}

// IsGuest reports whether u is the zero User that stands for a reader
// without a session.
func (u User) IsGuest() bool {
	return u.ID == ""
}

// Registration carries the verified identity data needed to create a User.
// ID is assigned by the caller; Email must already be verified by the
// identity provider. EmailProviderOwned says that the provider also owns the
// mailbox ([ProviderOwnsEmail]); only then does a bootstrap address receive
// the administrator role.
type Registration struct {
	ID                 string
	GoogleSubject      string
	Email              string
	DisplayName        string
	AvatarURL          string
	EmailProviderOwned bool
}

// New creates a user from a verified identity according to policy. Any
// verified address is accepted (D-97, clarified 26.10.2026). A bootstrap
// administrator (D-26) whose address the provider owns starts approved with
// RoleAdmin; everyone else, a bootstrap address on a domain the provider does
// not own included, starts pending with RoleMember. Missing identifiers yield
// a [ValidationError].
func New(r Registration, policy AccessPolicy, now time.Time) (User, error) {
	if strings.TrimSpace(r.ID) == "" {
		return User{}, newValidationError("id", "must not be empty")
	}
	if strings.TrimSpace(r.GoogleSubject) == "" {
		return User{}, newValidationError("googleSubject", "must not be empty")
	}
	email := NormalizeEmail(r.Email)
	if email == "" {
		return User{}, newValidationError("email", "must not be empty")
	}
	u := User{
		ID:            r.ID,
		GoogleSubject: r.GoogleSubject,
		Email:         email,
		DisplayName:   strings.TrimSpace(r.DisplayName),
		AvatarURL:     strings.TrimSpace(r.AvatarURL),
		Status:        StatusPending,
		Role:          RoleMember,
		Version:       1,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if r.EmailProviderOwned && policy.IsBootstrapAdmin(email) {
		u.Status = StatusApproved
		u.Role = RoleAdmin
	}
	return u, nil
}

// IsAdmin reports whether the user holds the administrator role.
func (u User) IsAdmin() bool {
	return u.Role == RoleAdmin
}

// IsApproved reports whether an administrator admitted the user.
func (u User) IsApproved() bool {
	return u.Status == StatusApproved
}

// AuthorizeAdministration checks that the user may perform administrative
// actions. It returns [ErrForbidden] for non-administrators and
// [ErrNotApproved] for administrators whose own admission was revoked.
func (u User) AuthorizeAdministration() error {
	if !u.IsAdmin() {
		return ErrForbidden
	}
	if !u.IsApproved() {
		return ErrNotApproved
	}
	return nil
}

// OwnsOrAdministers reports whether the user may manage a resource whose
// owner is ownerID: either they own it themself or they hold the
// administrator role (D-26). It is a generic ownership-authorization
// predicate (block E of IMPL-037); callers translate a false result into
// the outcome that fits their resource — not-found to hide a private
// resource from anyone but its owner, forbidden for a visible resource
// they may not change.
func (u User) OwnsOrAdministers(ownerID string) bool {
	return u.ID == ownerID || u.IsAdmin()
}

// NormalizeEmail lowercases and trims an address so that policy checks and
// uniqueness constraints compare the same form.
func NormalizeEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}
