package main

import (
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
)

// TestWorkBaselineMapsTheExperimentalValues (IMPL-072 P9): empty keeps the journals and the handoff, no-task-session drops the journals only, no-handoff
// drops the journals and withholds the handoff, and an unknown value is an error (fail closed).
func TestWorkBaselineMapsTheExperimentalValues(t *testing.T) {
	for name, tc := range map[string]struct {
		journals, withhold bool
	}{"": {true, false}, config.WorkBaselineNoTaskSession: {false, false}, config.WorkBaselineNoHandoff: {false, true}} {
		j, w, err := workBaseline(name)
		if err != nil || (j != nil) != tc.journals || w != tc.withhold {
			t.Fatalf("%q: journals %v, withhold %v, error %v", name, j, w, err)
		}
	}
	for _, bad := range []string{"no_handoff", "B0", " ", "NO-HANDOFF"} {
		if _, _, err := workBaseline(bad); err == nil {
			t.Fatalf("%q was accepted", bad)
		}
	}
}
