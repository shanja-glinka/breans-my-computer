package roletoolexec

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestAnAgentCannotChangeWhatItIsAllowed is D-223 item 6: the operations of the personal assistant start, and those that allow or forget
// a folder, which only a person runs, are refused before anything starts. The mark of the owner's request reaches the program of this
// computer alone and is never inherited.
func TestAnAgentCannotChangeWhatItIsAllowed(t *testing.T) {
	defer func(old func() (string, error)) { selfExecutable = old }(selfExecutable)
	self := filepath.Join(t.TempDir(), SelfProgram)
	if err := os.WriteFile(self, []byte("#!/bin/sh\necho \"$1 $2\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	selfExecutable = func() (string, error) { return self, nil }
	for _, words := range []string{"page read", "file list", "file read", "file range", "file find", "file ask", "file watch", "notify show"} {
		res, err := Run(context.Background(), t.TempDir(), append([]string{SelfProgram}, strings.Fields(words)...), 10*time.Second)
		if err != nil || strings.TrimSpace(res.Output) != words {
			t.Errorf("%s: %+v %v", words, res, err)
		}
	}
	for _, words := range []string{"file", "file allow /", "file forget x", "file folders", "file help", "page", "page open x", "notify", "notify read", "folder set"} {
		if _, err := Run(context.Background(), t.TempDir(), append([]string{SelfProgram}, strings.Fields(words)...), 10*time.Second); !errors.Is(err, ErrSelfCommand) {
			t.Errorf("%s: %v", words, err)
		}
	}
	mark := EnvPersonal + "=1"
	if slices.Contains(environ([]string{mark}, nil, true), mark) || slices.Contains(environ(nil, []string{mark}, false), mark) || !slices.Contains(environ(nil, []string{mark}, true), mark) {
		t.Error("the mark of the owner's request is inherited or reaches another program")
	}
}
