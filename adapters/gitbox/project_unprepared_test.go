package gitbox_test

import (
	"context"
	"errors"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/projectdeps"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/projectjobs"
)

type toldPreparation struct {
	ready projectjobs.Readiness
	err   error
}

func (p *toldPreparation) Prepare(context.Context, string, string) (projectjobs.Readiness, error) {
	return p.ready, p.err
}
func (*toldPreparation) Release(context.Context, string) error { return nil }

// The cause the copy of a task goes without its dependencies for reaches the item the owner reads and the start of the turn, also when
// the record of the copy cannot be read; a copy that is ready takes it away (D-223 item 1).
func TestTheCauseOfATaskCopyReachesTheOwnerAndTheParticipant(t *testing.T) {
	s, _, client := projectScenario(t)
	preparation := &toldPreparation{}
	s.uc.WithPreparation(preparation)
	binding := openProject(t, client, "build-a", true)
	for _, c := range []struct {
		preparation   toldPreparation
		cause, detail string
	}{
		{toldPreparation{ready: projectjobs.Readiness{Cause: projectdeps.CauseNoNPM}}, "no_npm", "project_unprepared:no_npm"},
		{toldPreparation{err: errors.New("damaged record")}, "install_failed", "project_unprepared:install_failed"},
		{toldPreparation{}, "", ""},
	} {
		*preparation = c.preparation
		got, err := client.ProjectWorkspace(t.Context(), projectContainer, binding, workbridgev1.WorkspaceWrite)
		if err != nil || got.RealPath == "" || got.Unprepared != c.cause {
			t.Fatalf("the participant is told %+v, %v; want %q", got, err, c.cause)
		}
		st, err := s.store.Load(t.Context(), scenWork)
		if err != nil {
			t.Fatal(err)
		}
		if item, _ := st.Item("build-a"); item.WaitDetail != c.detail {
			t.Fatalf("the owner reads %q, want %q", item.WaitDetail, c.detail)
		}
	}
}
