package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
)

// TestWorkCoreFilesFeatureComesFromTheVersionOfTheCoreProgram: the worker announces work_files_v1 only for a work core program that names
// the feature in its version answer, so a core of a release that does not take the files of a message never makes the claim true.
func TestWorkCoreFilesFeatureComesFromTheVersionOfTheCoreProgram(t *testing.T) {
	for _, tc := range []struct {
		name    string
		answer  string
		wantOK  bool
		wantErr bool
	}{
		{"names the feature", `{"release":"0123456789ab","protocol":1,"features":["work_files_v1"]}`, true, false},
		{"older core without features", `{"release":"0123456789ab","protocol":1}`, false, false},
		{"another feature only", `{"release":"0123456789ab","protocol":1,"features":["something_else"]}`, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			core := newFakeCore(t, "0123456789ab", 1)
			if err := os.WriteFile(filepath.Join(core.dir, "version"), []byte(tc.answer+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			var log bytes.Buffer
			s := core.supervisor(filepath.Join(t.TempDir(), "work"), &log)
			if s.Files() {
				t.Fatal("the feature is claimed before the program was checked")
			}
			if err := s.checkVersion(context.Background()); err != nil {
				t.Fatalf("checkVersion: %v", err)
			}
			if s.Files() != tc.wantOK {
				t.Fatalf("Files() = %v for %s", s.Files(), tc.answer)
			}
		})
	}
	var none *workCoreSupervisor
	if none.Files() {
		t.Fatal("a missing supervisor claims the feature")
	}
}

// TestWorkCoreReplyFeatureComesFromTheVersionOfTheCoreProgram: the worker announces work_reply_v1 only for a work core program that names it.
func TestWorkCoreReplyFeatureComesFromTheVersionOfTheCoreProgram(t *testing.T) {
	for answer, want := range map[string]bool{
		`{"release":"0123456789ab","protocol":1,"features":["work_files_v1","work_reply_v1"]}`: true,
		`{"release":"0123456789ab","protocol":1,"features":["work_files_v1"]}`:                 false,
		`{"release":"0123456789ab","protocol":1}`:                                              false,
	} {
		core := newFakeCore(t, "0123456789ab", 1)
		if err := os.WriteFile(filepath.Join(core.dir, "version"), []byte(answer+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		var log bytes.Buffer
		s := core.supervisor(filepath.Join(t.TempDir(), "work"), &log)
		if s.Reply() {
			t.Fatal("the feature is claimed before the program was checked")
		}
		if err := s.checkVersion(context.Background()); err != nil || s.Reply() != want {
			t.Fatalf("Reply() = %v, %v for %s", s.Reply(), err, answer)
		}
	}
	var none *workCoreSupervisor
	if none.Reply() {
		t.Fatal("a missing supervisor claims the feature")
	}
}

// TestWorkCoreImageOutputFeatureComesFromTheVersionOfTheCoreProgram: a Work core that predates typed role-tool images never earns
// the capability, even when the host worker itself knows the new callback.
func TestWorkCoreImageOutputFeatureComesFromTheVersionOfTheCoreProgram(t *testing.T) {
	for answer, want := range map[string]bool{
		`{"release":"0123456789ab","protocol":1,"features":["work_role_image_output_v1"]}`: true,
		`{"release":"0123456789ab","protocol":1,"features":["work_reply_v1"]}`:             false,
		`{"release":"0123456789ab","protocol":1}`:                                          false,
	} {
		core := newFakeCore(t, "0123456789ab", 1)
		if err := os.WriteFile(filepath.Join(core.dir, "version"), []byte(answer+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		var log bytes.Buffer
		s := core.supervisor(filepath.Join(t.TempDir(), "work"), &log)
		if s.ImageOutput() {
			t.Fatal("the feature is claimed before the program was checked")
		}
		if err := s.checkVersion(context.Background()); err != nil || s.ImageOutput() != want {
			t.Fatalf("ImageOutput() = %v, %v for %s", s.ImageOutput(), err, answer)
		}
	}
	var none *workCoreSupervisor
	if none.ImageOutput() {
		t.Fatal("a missing supervisor claims the feature")
	}
}

// TestTurnCopiesAreBoundedTo50MiB: the budget of the copies one turn holds in its session is the accepted 50 MiB.
func TestTurnCopiesAreBoundedTo50MiB(t *testing.T) {
	if workFilesTurnBudget != 50<<20 {
		t.Fatalf("budget %d", workFilesTurnBudget)
	}
}
