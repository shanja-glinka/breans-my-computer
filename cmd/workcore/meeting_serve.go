package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"strconv"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/meetingv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/roletoolexec"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/meetings"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// workReader reads the state of a work of this computer.
type workReader interface {
	Load(ctx context.Context, workID string) (work.State, error)
}

// runMeetings supervises the meetings and the transcriptions of this computer until ctx ends (IMPL-117). When their store
// does not open, the rest of the core keeps working and the commands answer that the core did not take the job.
func runMeetings(ctx context.Context, dataDir string, works workReader, logger *slog.Logger) error {
	store, err := meetings.OpenStore(meetings.Dir(dataDir), nil)
	var self string
	if err == nil {
		self, err = os.Executable()
	}
	if err != nil {
		logger.ErrorContext(ctx, "meetings are off", slog.Any("error", err))
		<-ctx.Done()
		return nil
	}
	tools := &meetingTools{ctx: ctx, logger: logger}
	tools.prepare()
	supervisor := &meetings.Supervisor{
		Store: store,
		Command: func(id int) *exec.Cmd {
			// The process outlives the cancellation of the core: the closing of its control channel ends it, with what it recorded.
			cmd := exec.CommandContext(context.WithoutCancel(ctx), self, "meeting", "run", strconv.Itoa(id), meetingFromCore) //nolint:gosec // the program itself and a number
			cmd.Stderr = os.Stderr
			return cmd
		},
		BasisValid: workBasis(works, parseMeetingLink),
		Unready:    tools.unready,
		AwaitExit:  roletoolexec.WaitExited,
		Logger:     logger,
	}
	supervisor.Run(ctx)
	return nil
}

// workBasis reports whether the owner of a Work still has the link of a meeting in the messages of the Work.
func workBasis(works workReader, parse meetings.LinkParser) func(context.Context, meetings.Request) (bool, error) {
	return func(ctx context.Context, r meetings.Request) (bool, error) {
		id, ok := meetingv1.WorkOf(r.Scope)
		if !ok {
			return false, nil
		}
		state, err := works.Load(ctx, id)
		if errors.Is(err, workstate.ErrUnknownWork) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		return workruntime.OwnerWroteLink(state, func(link string) bool {
			meeting, err := parse(link)
			return err == nil && meeting.Link == r.Link
		}), nil
	}
}
