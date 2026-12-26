package main

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/desktopopen"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/gitbox"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostfiles"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
)

// workResults holds the scenario of the results of each store of this process: the loop, the commands of the site and its questions share what is
// known about a result.
var workResults sync.Map //nolint:gochecknoglobals // one scenario per store of this process, as boxResources

const (
	// resultInterval is how soon a finished team is noticed.
	resultInterval = 5 * time.Second
	// resultSweep is how often the folders of the owner are looked at without a move of the team.
	resultSweep = time.Minute
)

// resultGit is the git that never names or opens a file of the owner that looks like a secret.
func resultGit() *gitbox.Git {
	return gitbox.New(config.GitEnvironment()).WithSecrets(func(path string) bool {
		return hostfiles.Filter{}.Check(strings.Split(path, "/")) != nil
	})
}

// resultsOf returns the scenario of the results of the store, made on the first call.
func resultsOf(store *worksqlite.Store, cfg config.WorkCoreConfig, logger *slog.Logger) *workruntime.WorkResults {
	if v, ok := workResults.Load(store); ok {
		return v.(*workruntime.WorkResults) //nolint:forcetypeassert // only this function stores into the map
	}
	git := resultGit()
	var shots workruntime.ResultShots
	if projects, err := projectsAt(cfg.DataDir); err == nil {
		shots = projects
	}
	uc := workruntime.NewWorkResults(resourcesOf(store, cfg), git, shots, desktopopen.New(), logger)
	v, _ := workResults.LoadOrStore(store, uc)
	return v.(*workruntime.WorkResults) //nolint:forcetypeassert // see above
}

// runResults keeps the results of the works true until ctx ends (D-224 item 5). It runs beside the scheduler: git may take its time on a large project.
func runResults(ctx context.Context, store *worksqlite.Store, cfg config.WorkCoreConfig, logger *slog.Logger) error {
	uc := resultsOf(store, cfg, logger)
	tick := time.NewTicker(resultInterval)
	defer tick.Stop()
	var swept time.Time
	for {
		all := time.Since(swept) >= resultSweep
		if err := uc.Refresh(ctx, all); err != nil && ctx.Err() == nil {
			logger.WarnContext(ctx, "results of the works not computed; asked again soon", slog.Any("error", err))
		} else if all {
			swept = time.Now()
		}
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}
