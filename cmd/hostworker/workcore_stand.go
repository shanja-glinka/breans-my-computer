//go:build stand

package main

import (
	"os"
	"path/filepath"
	"strings"
)

// standWorkCore returns the work core beside this binary for the local stand (the development stand), which has no signed
// release: the host then supervises the core and announces its capabilities exactly as an owner's computer does. The settings of
// the core's polls (WORKCORE_*) pass to it. Only a build with the tag "stand" holds this file.
func standWorkCore() (verify func() (string, error), env []string) {
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "WORKCORE_") && !strings.HasPrefix(kv, "WORKCORE_DATA_DIR=") {
			env = append(env, kv)
		}
	}
	return func() (string, error) {
		self, err := os.Executable()
		if err != nil {
			return "", err
		}
		path := filepath.Join(filepath.Dir(self), workCoreName)
		if _, err := os.Stat(path); err != nil {
			return "", err
		}
		return path, nil
	}, env
}
