package workruntime

import (
	"context"
	"testing"
	"testing/synctest"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/projectdeps"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/projectjobs"
)

type endlessPreparation struct{ ProjectPreparation }

func (endlessPreparation) Prepare(context.Context, string, string) (projectjobs.Readiness, error) {
	return projectjobs.Readiness{Waiting: true}, nil
}

// A copy of a task that is not ready in time says so: its turn does not go as if everything were installed.
func TestTheEndOfTheWaitForACopyIsACause(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		uc := NewBoxResources(nil, nil, nil, nil, nil).WithPreparation(endlessPreparation{})
		if got := uc.awaitCopy(t.Context(), "w1", "/copy"); got != projectdeps.CauseTimeout {
			t.Fatalf("%q", got)
		}
	})
}
