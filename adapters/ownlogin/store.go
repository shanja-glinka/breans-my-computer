package ownlogin

import (
	"context"
	"errors"
	"slices"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// Version is the stable credential identity announced for the owner's own
// login. It names the authority kind, not a secret; the CLI itself reports
// a missing or expired login when a turn runs.
const Version = "owner-login-v1"

// ErrPlatformLogin refuses a principal this store does not serve. The owner's own
// login is made by the CLI in the owner's home: from the panel's button (IMPL-059 B10b)
// or with the CLI on the computer. The platform stores nothing of it and never
// activates it, and it never logs in a principal this store does not serve.
var ErrPlatformLogin = errors.New("personal worker uses the owner's own CLI login")

// Store implements ports.CredentialStore for the selected principals. It
// holds no credential material and is safe for concurrent use.
type Store struct{ principals []string }

var _ ports.CredentialStore = (*Store)(nil)

// New serves exactly the given principal ids.
func New(principals ...string) *Store { return &Store{principals: slices.Clone(principals)} }

// Version implements ports.CredentialStore: the owner's login is announced for
// each selected principal and refused for any other.
func (s *Store) Version(_ context.Context, principalID string) (string, error) {
	if !slices.Contains(s.principals, principalID) {
		return "", ErrPlatformLogin
	}
	return Version, nil
}
