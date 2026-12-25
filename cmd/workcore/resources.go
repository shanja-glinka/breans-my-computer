package main

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/clock"
	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/idgen"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/gitbox"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worknote"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
)

// boxResources holds the scenario of the resources of each store of this process: the lock of a repository has one owner, so the socket, the
// delivery and the recovery pass must use one value (D-143).
var boxResources sync.Map //nolint:gochecknoglobals // one scenario per store of this process: the lock of a repository has one owner

// resourceInterval is how often the unfinished operations of the resources are settled again.
const resourceInterval = time.Minute

// recoverResources settles the resources of the works once; a failure is logged and the next pass tries again.
func recoverResources(ctx context.Context, uc *workruntime.BoxResources, logger *slog.Logger) {
	if _, err := uc.Recover(ctx); err != nil && ctx.Err() == nil {
		logger.WarnContext(ctx, "work resources not settled", slog.Any("error", err))
	}
}

// resourcesOf returns the scenario of the resources of the store, made on the first call.
func resourcesOf(store *worksqlite.Store, cfg config.WorkCoreConfig) *workruntime.BoxResources {
	if v, ok := boxResources.Load(store); ok {
		return v.(*workruntime.BoxResources) //nolint:forcetypeassert // only this function stores into the map
	}
	git := gitbox.New(config.GitEnvironment())
	hostClock := clock.NewSystem()
	// The release writes the note of the work while its copy is still there (IMPL-071 Z7, D-143).
	notes := workruntime.NewWorkNoteWriter(store, worknote.New(git, hostClock.Now), git, folderPolicy(cfg), hostClock).WithBoxes(git)
	uc := workruntime.NewBoxResources(store, git, idgen.NewRandom(), hostClock, nil).WithFinalNote(notes)
	if projects, err := projectsAt(cfg.DataDir); err == nil {
		uc = uc.WithPreparation(projects)
	}
	v, _ := boxResources.LoadOrStore(store, uc)
	return v.(*workruntime.BoxResources) //nolint:forcetypeassert // see above
}
