package config

import (
	"errors"
	"fmt"
	"os"

	"github.com/caarlos0/env/v11"
)

// WorkHostConfig is what a personal host worker reads from the process environment to set up the Work folder and MCP support
// (IMPL-067 B4 items 10 to 15): the homes of the CLIs, which the tools of a Work turn can never read or write. It is not part of
// any stack service's configuration.
type WorkHostConfig struct {
	// CodexHome is CODEX_HOME, the folder of the Codex CLI's login; the default is .codex under the home directory.
	CodexHome string `env:"CODEX_HOME"`
	// ClaudeConfigDir is CLAUDE_CONFIG_DIR, the folder of the Claude Code CLI's settings and login; the default is .claude under
	// the home directory.
	ClaudeConfigDir string `env:"CLAUDE_CONFIG_DIR"`
	// Home is the owner's home directory; the loader fills it, it is not an environment variable of its own.
	Home string `env:"-"`
}

// LoadWorkHost returns the settings above with their defaults filled. It fails without a home directory: the Work folder
// support is not offered then, because the protected places of the home cannot be named.
func LoadWorkHost() (WorkHostConfig, error) {
	var cfg WorkHostConfig
	if err := env.Parse(&cfg); err != nil {
		return WorkHostConfig{}, fmt.Errorf("parse environment: %w", err)
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return WorkHostConfig{}, errors.New("work folders need a home directory")
	}
	cfg.Home = home
	return cfg, nil
}

// LookupMCPSecret returns the value of the process environment variable an MCP server definition names for one of its secrets.
// The names come from the owner's own definition file on the owner's own computer and are not known in advance, so they cannot
// be struct fields; the value never leaves the host worker except in the server's own environment.
func LookupMCPSecret(name string) (string, bool) { return os.LookupEnv(name) }
