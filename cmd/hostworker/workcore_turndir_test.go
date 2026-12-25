package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
)

// TestWorkCoreToolTurnDirFeatureComesFromTheVersionOfTheCoreProgram: the worker sends the area of the turn with a call of work_tool
// only to a work core program that names work_tool_turn_dir_v1; an older core decodes the call strictly and would refuse it.
func TestWorkCoreToolTurnDirFeatureComesFromTheVersionOfTheCoreProgram(t *testing.T) {
	for answer, want := range map[string]bool{
		`{"release":"0123456789ab","protocol":1,"features":["work_files_v1","work_tool_turn_dir_v1"]}`: true,
		`{"release":"0123456789ab","protocol":1,"features":["work_files_v1"]}`:                         false,
		`{"release":"0123456789ab","protocol":1}`:                                                      false,
	} {
		core := newFakeCore(t, "0123456789ab", 1)
		if err := os.WriteFile(filepath.Join(core.dir, "version"), []byte(answer+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		var log bytes.Buffer
		s := core.supervisor(filepath.Join(t.TempDir(), "work"), &log)
		if s.ToolTurnDir() {
			t.Fatal("the feature is claimed before the program was checked")
		}
		if err := s.checkVersion(context.Background()); err != nil || s.ToolTurnDir() != want {
			t.Fatalf("ToolTurnDir() = %v, %v for %s", s.ToolTurnDir(), err, answer)
		}
	}
	var none *workCoreSupervisor
	if none.ToolTurnDir() {
		t.Fatal("a missing supervisor claims the feature")
	}
}
