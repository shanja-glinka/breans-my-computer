package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/agentlauncher"
)

// newAgentIsolation returns nil when HOST_AGENT_USER is empty, and an error
// outside Linux or when the sudo binary or launcher is missing. Own provider
// keys pass only through the launcher's --secret-stdin channel.
func newAgentIsolation(cfg config.HostWorkerConfig, state string) (*agentlauncher.Launcher, error) {
	if cfg.AgentUser == "" {
		return nil, nil
	}
	if runtime.GOOS != "linux" {
		return nil, errors.New("HOST_AGENT_USER: process isolation is implemented for Linux only")
	}
	for _, path := range []string{cfg.AgentSudo, cfg.AgentLauncher} {
		if _, err := os.Stat(path); err != nil {
			return nil, fmt.Errorf("agent isolation: %w", err)
		}
	}
	launcher := agentlauncher.New(agentlauncher.Config{
		Sudo: cfg.AgentSudo, Launcher: cfg.AgentLauncher, Sessions: filepath.Join(state, "sessions"),
		SecretEnv: []string{"ANTHROPIC_API_KEY", "CODEX_API_KEY", "OPENAI_API_KEY"},
	})
	if err := launcher.ProductToolContract(); err != nil {
		return nil, err
	}
	return launcher, nil
}
