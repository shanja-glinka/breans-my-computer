//go:build !linux

package taskworkspace

import task "github.com/shanja-glinka/agent-threads/services/main/internal/domain/instrumental"

func boundRuntime(string, task.Bounds) error { return nil }
func releaseRuntime(string) error            { return nil }
func runtimeBounded() bool                   { return false }
