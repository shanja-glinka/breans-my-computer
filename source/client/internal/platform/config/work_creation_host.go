package config

import (
	"errors"
	"fmt"
	"time"

	"github.com/caarlos0/env/v11"
)

// WorkCreationHostConfig configures the creations loop of the local Work core (IMPL-067 B5a): how often it asks Core for
// the works Core wants built on this computer. It is read apart from WorkCoreConfig, like the other settings of the Work
// core that have their own loader, and applies only with an executor.
type WorkCreationHostConfig struct {
	// Poll is WORKCORE_CREATION_POLL; default 3s. How often the creations Core asked of this host are polled. Core hands
	// an attempt out again after its lease of 60 seconds, so the interval should stay well below that.
	Poll time.Duration `env:"WORKCORE_CREATION_POLL" envDefault:"3s"`
}

// maxWorkCreationPoll is the longest creations poll interval: two polls fit in the lease of an attempt.
const maxWorkCreationPoll = 30 * time.Second

// LoadWorkCreationHost reads [WorkCreationHostConfig] and refuses a non-positive interval or one above 30 seconds.
func LoadWorkCreationHost() (WorkCreationHostConfig, error) {
	var cfg WorkCreationHostConfig
	if err := env.Parse(&cfg); err != nil {
		return WorkCreationHostConfig{}, fmt.Errorf("parse environment: %w", err)
	}
	if cfg.Poll <= 0 {
		return WorkCreationHostConfig{}, errors.New("WORKCORE_CREATION_POLL must be positive")
	}
	if cfg.Poll > maxWorkCreationPoll {
		return WorkCreationHostConfig{}, fmt.Errorf("WORKCORE_CREATION_POLL must be at most %s, so that two polls fit in the lease of a creation attempt", maxWorkCreationPoll)
	}
	return cfg, nil
}
