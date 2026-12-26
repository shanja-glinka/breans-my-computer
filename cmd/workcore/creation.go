package main

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/clock"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/gitbox"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/workbridge"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worknote"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// hostOwnerPrefix starts the fallback local owner id of a work built from a creation whose Core predates
// Creation.OwnerID: one stable local owner per host. A creation that names its owner uses that owner.
const hostOwnerPrefix = "host:"

// creationStore is what the creations need of the local store: the memo, the works and the folders the owner chose.
type creationStore interface {
	ports.CreationMemoReader
	ports.CreationMemoWriter
	workstate.Store
	workruntime.FolderReader
	workruntime.ProjectChoiceReader
	workruntime.FolderChooser
	workruntime.WorkNoteStore
}

// creationLoop polls the creations Core asked of this computer and processes each one (IMPL-067 B5a).
type creationLoop struct {
	feed     ports.WorkCreationFeed
	proc     *workruntime.ProcessCreation
	fallback string
	interval time.Duration
}

// creationsOf returns the creations loop of the link, or nil when there is no link to Core. The assembly registration
// is the one the socket serves, so both build works under the same lock; the registrar of the link registers a built
// work as the success of its attempt. The loop polls at the creation poll interval.
func creationsOf(link hostLink, cfg config.WorkCoreConfig, interval time.Duration, store creationStore, assemblies *workruntime.RegisterAssembly, logger *slog.Logger) (*creationLoop, error) {
	if link.client == nil {
		return nil, nil
	}
	folders, ok := link.proj.(workstate.FolderLink)
	if !ok {
		return nil, errors.New("the link to Core takes no folder answers")
	}
	return newCreationLoop(link.client, cfg, interval, store, link.asm, assemblies, link.reg, folders, link.policies, workruntime.NewCapabilityCheck(), logger)
}

// newCreationLoop wires the loop over the signed client of this host. check judges whether this computer can build a
// work from an assembly; the provider login is not part of it (see workruntime.CapabilityCheck).
func newCreationLoop(client workbridge.Poster, cfg config.WorkCoreConfig, interval time.Duration, store creationStore, asm workruntime.AssemblySource, assemblies *workruntime.RegisterAssembly, reg workstate.Registrar, folders workstate.FolderLink, audience workruntime.ExchangeAudience, check ports.CreationCheck, logger *slog.Logger) (*creationLoop, error) {
	host, err := workbridge.NewHostCreations(client, cfg.HostID)
	if err != nil {
		return nil, err
	}
	git := gitbox.New(config.GitEnvironment())
	hostClock := clock.NewSystem()
	book := worknote.New(git, hostClock.Now)
	writer := workruntime.NewWorkNoteWriter(store, book, git, folderPolicy(cfg), hostClock).WithBoxes(git)

	// The folder of a new project is made by this program when the owner has none (D-224 item 3).
	create := workruntime.NewCreateFromRevision(asm, assemblies, store, check).
		WithProjectFolders(workruntime.NewProjectFolders(store, store, store, folderPolicy(cfg), git, folders, logger).
			WithProjectChoices(store).WithStack(newProjectKit().InspectStack).WithContinuation(writer, book, git, audience))
	// The note an earlier work left in the folder (IMPL-071 Z7) is read with the git program of this computer, and attached to the new work.
	proc := workruntime.NewProcessCreation(store, store, store, create, reg, host).WithContinuations(book, store, hostClock)
	if registrar, ok := reg.(*workruntime.CreationRegistrar); ok {
		registrar.WithProjectNotes(proc)
	}
	return &creationLoop{feed: host, proc: proc, fallback: hostOwnerPrefix + cfg.HostID, interval: interval}, nil
}

// run polls on each interval until ctx ends. A failure of Core or of one creation is logged and asked again by the
// redelivery of the attempt after its lease; nothing here stops the work core.
func (l *creationLoop) run(ctx context.Context, logger *slog.Logger) error {
	tick := time.NewTicker(l.interval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
			l.pass(ctx, logger)
		}
	}
}

// pass polls the creations once and processes them one after another.
func (l *creationLoop) pass(ctx context.Context, logger *slog.Logger) {
	creations, err := l.feed.PollCreations(ctx, workbridgev1.MaxCreationsPerPoll)
	if err != nil {
		if ctx.Err() == nil {
			logger.WarnContext(ctx, "creations: core call failed; asked again on the next tick", slog.String("error", err.Error()))
		}
		return
	}
	for _, c := range creations {
		res, err := l.proc.Execute(ctx, c, l.ownerOf(c))
		switch {
		case err != nil && errors.Is(err, context.Canceled):
			return
		case err != nil:
			logger.WarnContext(ctx, "creation not finished; asked again after its lease",
				slog.String("work", c.WorkID), slog.Int64("attempt", c.Attempt), slog.String("error", err.Error()))
		case res.Outcome == workruntime.CreationFailed || res.Outcome == workruntime.CreationAbandoned:
			logger.InfoContext(ctx, "creation closed",
				slog.String("work", c.WorkID), slog.Int64("attempt", c.Attempt), slog.String("outcome", string(res.Outcome)), slog.String("code", res.Code))
		}
	}
}

// ownerOf returns the owner of the local work of a creation: the owner Core named, or the fallback of the host for a Core
// that names none.
func (l *creationLoop) ownerOf(c ports.WorkCreation) string {
	if c.OwnerID != "" {
		return c.OwnerID
	}
	return l.fallback
}
