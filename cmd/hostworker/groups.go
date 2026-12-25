package main

import (
	"path/filepath"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/processhost"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
)

// reapGrace is how long a model CLI group of an earlier worker gets to end after TERM before KILL (IMPL-059 B15b).
const reapGrace = 2 * time.Second

// personalGroups is the record of the model CLI process groups of a personal computer, under its state directory. It is
// nil on every other host: their runs keep the launcher's proof (IMPL-059 B7) and records nothing here.
func personalGroups(cfg config.HostWorkerConfig, state string) (*processhost.Registry, error) {
	if cfg.PersonalKeyRoot == "" {
		return nil, nil
	}
	return processhost.NewRegistry(filepath.Join(state, "children"))
}
