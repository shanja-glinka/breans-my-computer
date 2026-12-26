package main

import (
	"context"
	"log/slog"
	"os"
	"os/exec"
	"strconv"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/projectkit"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/roletoolexec"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/projectjobs"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// projectRunsOf returns the reader of what the computer ran for the works, or nil when the store of the jobs does not open: the turns are then
// told nothing of it.
func projectRunsOf(cfg config.WorkCoreConfig) workruntime.ProjectJournal {
	service, err := projectsAt(cfg.DataDir)
	if err != nil {
		return nil
	}
	return service
}

// projectTreesOf supplies the content identifier used by the local job journal.
func projectTreesOf(cfg config.WorkCoreConfig) workruntime.TrialTrees {
	service, err := projectsAt(cfg.DataDir)
	if err != nil {
		return nil
	}
	return service
}

// runProjects serves the jobs of "workcore project" and the preparation of the copies until ctx ends (D-223). When the store does
// not open, the rest of the core keeps working: no turn waits, and the commands say that the core did not take the job.
func runProjects(ctx context.Context, dataDir string, states workstate.Store, logger *slog.Logger) error {
	service, err := projectsAt(dataDir)
	var self string
	if err == nil {
		self, err = os.Executable()
	}
	if err != nil {
		logger.ErrorContext(ctx, "the projects of the works are not prepared", slog.Any("error", err))
		<-ctx.Done()
		return nil
	}
	supervisor := &projectjobs.Supervisor{
		Store: service.Store,
		Command: func(id int) *exec.Cmd {
			// The process outlives the cancellation of the core: the closing of its control channel ends it, with what it started.
			source := projectFromCore
			job, err := service.Store.Get(id)
			if err != nil {
				return nil
			}
			st, err := states.Load(ctx, job.Request.Work)
			if err != nil {
				return nil
			}
			if st.Trial.Active() {
				if st.Resource == nil || !st.Resource.AdmitsFolder() || st.Resource.Facts.Path != job.Request.Folder {
					return nil
				}
				source = projectFromTrial
			}
			cmd := exec.CommandContext(context.WithoutCancel(ctx), self, "project", "exec", strconv.Itoa(id), source) //nolint:gosec // the program itself and a number
			cmd.Stderr = os.Stderr
			return cmd
		},
		AwaitExit: roletoolexec.WaitExited,
		Sweep:     projectkit.Sweep,
		Tidy:      newProjectKit().Tidy,
		Logger:    logger,
	}
	supervisor.Run(ctx)
	return nil
}
