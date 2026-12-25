package main

import (
	"context"
	"log/slog"
	"os"
	"os/exec"
	"strconv"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/roletoolexec"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/projectjobs"
)

// runProjects serves the jobs of "workcore project" and the preparation of the copies until ctx ends (D-223). When the store does
// not open, the rest of the core keeps working: no turn waits, and the commands say that the core did not take the job.
func runProjects(ctx context.Context, dataDir string, logger *slog.Logger) error {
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
			cmd := exec.CommandContext(context.WithoutCancel(ctx), self, "project", "exec", strconv.Itoa(id), projectFromCore) //nolint:gosec // the program itself and a number
			cmd.Stderr = os.Stderr
			return cmd
		},
		AwaitExit: roletoolexec.WaitExited,
		Logger:    logger,
	}
	supervisor.Run(ctx)
	return nil
}
