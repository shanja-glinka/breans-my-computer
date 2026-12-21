package user

import (
	"errors"
	"fmt"
)

// Sentinel errors describe business outcomes. Adapters translate technical
// failures into these values at their boundary; callers compare with
// [errors.Is] and never inspect message text.
var (
	// ErrNotFound reports that the requested user or session does not exist.
	ErrNotFound = errors.New("not found")

	// ErrNotApproved reports that the acting user has not been admitted by an
	// administrator and therefore may not perform the operation.
	ErrNotApproved = errors.New("user is not approved")

	// ErrSignInRequired reports that a guest without a session asked for
	// something only a signed-in person may read; the transport answers 401
	// exactly like a request to a route that always requires a session, so
	// that the existence of the resource is not revealed.
	ErrSignInRequired = errors.New("sign-in required")

	// ErrForbidden reports that the acting user lacks the role required for
	// the operation.
	ErrForbidden = errors.New("operation is forbidden")

	// ErrInvalidToken reports that an identity credential failed verification:
	// bad signature, wrong audience or issuer, expired, or unverified email.
	ErrInvalidToken = errors.New("invalid identity token")

	// ErrSessionExpired reports that the session exists but its lifetime has
	// ended; the person must sign in again.
	ErrSessionExpired = errors.New("session expired")

	// ErrTermsVersionChanged reports that a consent names another version of
	// the rules and terms than the current one (D-171): the person saw other
	// documents and must look at the current ones before accepting.
	ErrTermsVersionChanged = errors.New("terms version changed")

	// ErrTermsPersonChanged reports that a consent names another person than
	// the one of the session (D-171): the session changed while the consent
	// window stayed open.
	ErrTermsPersonChanged = errors.New("terms consent for another person")
)

// ValidationError reports that a constructor received a value that violates a
// domain invariant. Field names the offending input and Reason explains the
// rule in plain words.
type ValidationError struct {
	Field  string
	Reason string
}

// Error formats the violation as "field: reason".
func (e *ValidationError) Error() string {
	return fmt.Sprintf("%s: %s", e.Field, e.Reason)
}

// newValidationError builds a ValidationError for the given field.
func newValidationError(field, reason string) error {
	return &ValidationError{Field: field, Reason: reason}
}
