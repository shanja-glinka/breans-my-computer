package workruntime

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/projectdeps"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/workrole"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/projectjobs"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// ProjectPreparation keeps the dependencies of the copies of the works installed (D-223 item 1). It answers at once and does the
// work beside the turns.
type ProjectPreparation interface {
	// Prepare says whether a turn may use the copy at folder now, and starts what it needs.
	Prepare(ctx context.Context, workID, folder string) (projectjobs.Readiness, error)
	// Release ends everything that runs in the copies of the work.
	Release(ctx context.Context, workID string) error
}

// projectTreeChanged is the reason a copy that is verified is refused for: it differs from the version pinned for the verification.
const projectTreeChanged = "project_verification_tree_changed"

// IsProjectCommand reports the command of a tool that is "workcore project": its run gets the scope of its Work, which a job of a
// project belongs to.
func IsProjectCommand(command string) bool {
	words := strings.Fields(command)
	return len(words) >= 3 && words[0] == "workcore" && words[1] == "project"
}

// ProjectToolExecutor is a [ToolExecutor] that runs some commands of the roles of Breans as "workcore project" too: the ones a role
// written before that program calls the project by.
type ProjectToolExecutor interface {
	RunsProject(tool workrole.Tool) bool
}

// runsProject reports a tool whose run is a job of the project.
func runsProject(exec ToolExecutor, tool workrole.Tool) bool {
	known, ok := exec.(ProjectToolExecutor)
	return IsProjectCommand(tool.Command) || ok && known.RunsProject(tool)
}

// The details of the hold of an attempt the dependencies of its copy concern. The site knows the two words; the cause after the
// second one is of the closed list of package projectdeps.
const (
	HoldProjectPreparing  = "project_preparing"
	HoldProjectUnprepared = "project_unprepared:"
)

// WithPreparation gives the copies their dependencies. Without it a copy is what git makes of it. It returns uc.
func (uc *BoxResources) WithPreparation(p ProjectPreparation) *BoxResources {
	uc.preparation = p
	return uc
}

// PrepareFolder prepares the copy of the work for its next turn: waiting is true while the installation goes on, and detail says
// so, or says why a turn goes without the dependencies. Only a copy this computer made is prepared, never the folder of an owner.
// A failure of the preparation itself holds no turn.
func (uc *BoxResources) PrepareFolder(ctx context.Context, workID string) (waiting bool, detail string) {
	if uc.preparation == nil {
		return false, ""
	}
	st, err := uc.state(ctx, workID)
	if err != nil || st.Trial.Active() || st.Resource == nil || st.Resource.State != work.ResourceActive || !isProjectWorkBox(st.Resource.Facts) {
		return false, ""
	}
	waiting, detail = uc.prepareCopy(ctx, workID, st.Resource.Facts.Path)
	if !waiting {
		uc.mu.Lock()
		defer uc.mu.Unlock()
		delete(uc.unprepared, workID)
		if detail != "" {
			uc.unprepared[workID] = strings.TrimPrefix(detail, HoldProjectUnprepared)
		}
	}
	return waiting, detail
}

// unpreparedCause is the cause PrepareFolder let the last turn of the work go with, or "".
func (uc *BoxResources) unpreparedCause(workID string) string {
	uc.mu.Lock()
	defer uc.mu.Unlock()
	return uc.unprepared[workID]
}

func (uc *BoxResources) prepareCopy(ctx context.Context, workID, folder string) (waiting bool, detail string) {
	ready, err := uc.preparation.Prepare(ctx, workID, folder)
	switch {
	case err != nil:
		if ctx.Err() == nil {
			uc.log.WarnContext(ctx, "the dependencies of a copy are not looked at", slog.String("work", workID), slog.String("error", err.Error()))
			return false, HoldProjectUnprepared + projectdeps.CauseFailed
		}
		return false, ""
	case ready.Waiting:
		return true, HoldProjectPreparing
	case ready.Cause != "":
		return false, HoldProjectUnprepared + ready.Cause
	}
	return false, ""
}

// The wait of a turn whose copy is made or composed at its start. The copy of the work is ready before that, so its set is only
// copied beside it; the time stays inside the one request of the host.
const (
	copyWait     = workv1.ProjectWorkspaceTimeout - 20*time.Second
	copyWaitTick = 200 * time.Millisecond
)

// awaitCopy waits for the dependencies of the copy of one task and returns why it goes without them, one of the causes of package
// projectdeps. A turn whose copy is not ready in time goes too.
func (uc *BoxResources) awaitCopy(ctx context.Context, workID, folder string) (cause string) {
	for until := time.Now().Add(copyWait); time.Now().Before(until); {
		waiting, detail := uc.prepareCopy(ctx, workID, folder)
		if !waiting {
			return strings.TrimPrefix(detail, HoldProjectUnprepared)
		}
		select {
		case <-ctx.Done():
			return ""
		case <-time.After(copyWaitTick):
		}
	}
	return projectdeps.CauseTimeout
}

// prepareAttempt prepares the copy of the task of an attempt that starts, and records for the owner why it goes without the
// dependencies. What the delivery recorded was of the copy of the work, so a copy that is ready takes that away.
func (uc *BoxResources) prepareAttempt(ctx context.Context, workID, executionRequestID, folder string) (cause string) {
	if uc.preparation == nil {
		return ""
	}
	cause = uc.awaitCopy(ctx, workID, folder)
	detail := ""
	if cause != "" {
		detail = HoldProjectUnprepared + cause
	}
	if err := recordHold(ctx, uc.book, uc.clock, workID, executionRequestID, detail); err != nil {
		uc.log.WarnContext(ctx, "the cause of missing dependencies is not recorded", slog.String("work", workID), slog.String("error", err.Error()))
	}
	return cause
}

// folderPreparer is the part of the gate of a folder that prepares it for a turn.
type folderPreparer interface {
	PrepareFolder(ctx context.Context, workID string) (waiting bool, detail string)
}
