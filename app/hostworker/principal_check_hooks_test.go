package hostworker_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// The principal check follows a new login: the callback is told of the principal once its
// activation is complete, and of no activation that failed.
func TestActivationTellsTheCheckScheduleOfTheNewLogin(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	folders := newMemFolders(t, map[string]string{"viena-codex": "old", "viena-claude": "old"})
	var mu sync.Mutex
	var told []string
	c := hostworker.NewCredentials(map[string]hostworker.PrincipalHome{"viena-codex": {}, "viena-claude": {}}, nil, folders, slog.New(slog.DiscardHandler)).
		WithActivation(func(principal, version string) {
			mu.Lock()
			told = append(told, principal+"@"+version)
			mu.Unlock()
		})
	activate := func(principal, version string) ports.HostCommandUpdate {
		args, _ := json.Marshal(map[string]string{"version": version})
		done := &reports{}
		c.Handle(ctx, ports.HostCommand{ID: "a-" + principal + version, PrincipalID: principal, Kind: ports.CommandCredentialActivate, Args: args}, done.add)
		return done.last()
	}
	if got := activate("viena-claude", "no-such-candidate"); got.State == ports.CommandCompleted {
		t.Fatalf("an unknown candidate must not activate: %+v", got)
	}
	mu.Lock()
	if len(told) != 0 {
		t.Fatalf("a failed activation was reported to the schedule: %v", told)
	}
	mu.Unlock()
	_, version, err := folders.NewCandidate(ctx, "viena-claude")
	if err != nil {
		t.Fatal(err)
	}
	if got := activate("viena-claude", version); got.State != ports.CommandCompleted {
		t.Fatalf("activation: %+v", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(told) != 1 || told[0] != "viena-claude@"+version {
		t.Fatalf("told: %v", told)
	}
}
