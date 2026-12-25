package ownlogin_test

import (
	"context"
	"errors"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/ownlogin"
)

// The owner's login is announced for the selected principal and nothing else:
// the platform neither copies it nor serves a login for another principal.
func TestOwnerLoginIsAnnouncedButNeverServedForOthers(t *testing.T) {
	t.Parallel()
	s := ownlogin.New("laptop-codex")
	if v, err := s.Version(context.Background(), "laptop-codex"); err != nil || v != ownlogin.Version {
		t.Fatalf("version %q %v", v, err)
	}
	if _, err := s.Version(context.Background(), "laptop-claude"); !errors.Is(err, ownlogin.ErrPlatformLogin) {
		t.Fatalf("unselected principal: %v", err)
	}
}
