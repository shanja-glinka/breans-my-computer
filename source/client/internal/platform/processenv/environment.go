// Package processenv normalizes explicit child-process environments without inheriting host variables.
package processenv

import "strings"

// Normalize returns one assignment per name with the last value winning,
// matching os/exec. Names retain their first position for deterministic argv.
// Malformed entries remain intact so the launch boundary can reject them.
// The input is never modified; nil remains nil to preserve exec inheritance.
func Normalize(env []string) []string {
	if env == nil {
		return nil
	}
	out := make([]string, 0, len(env))
	positions := make(map[string]int, len(env))
	for _, entry := range env {
		name, _, valid := strings.Cut(entry, "=")
		if !valid || name == "" {
			out = append(out, entry)
			continue
		}
		if index, found := positions[name]; found {
			out[index] = entry
		} else {
			positions[name] = len(out)
			out = append(out, entry)
		}
	}
	return out
}
