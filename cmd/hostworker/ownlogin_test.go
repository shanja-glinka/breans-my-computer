package main

import (
	"slices"
	"strings"
	"testing"
)

// The personal login runs with this environment: the base variables plus only the owner's login
// variables, so no other variable of the owner's shell reaches the CLI.
func TestOwnLoginEnvCopiesOnlyTheOwnersLoginVariables(t *testing.T) {
	t.Setenv("CODEX_HOME", "/home/owner/.codex")
	t.Setenv("UNRELATED_OWNER_VARIABLE", "not-copied")
	env := ownLoginEnv([]string{"PATH=/usr/bin"})
	if !slices.Contains(env, "PATH=/usr/bin") || !slices.Contains(env, "CODEX_HOME=/home/owner/.codex") {
		t.Fatalf("the base and the owner's login variables are kept: %v", env)
	}
	for _, kv := range env {
		if strings.HasPrefix(kv, "UNRELATED_OWNER_VARIABLE=") {
			t.Fatalf("an unrelated variable is not copied: %v", env)
		}
	}
}

func TestClaudeWorkOwnEnvironmentUsesItsProfileFolder(t *testing.T) {
	t.Setenv("HOME", "/home/owner")
	t.Setenv("CLAUDE_CONFIG_DIR", "/other/profile")
	env := ownProviderEnv([]string{"CLAUDE_CONFIG_DIR=/base/profile"}, "/owner/bin/claude-work")
	if !slices.Contains(env, "CLAUDE_CONFIG_DIR=/home/owner/.claude-work") ||
		slices.Contains(env, "CLAUDE_CONFIG_DIR=/other/profile") || slices.Contains(env, "CLAUDE_CONFIG_DIR=/base/profile") {
		t.Fatal("work profile and journal point at different CLI folders")
	}
}
