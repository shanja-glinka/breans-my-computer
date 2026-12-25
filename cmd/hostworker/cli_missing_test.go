package main

import (
	"errors"
	"io/fs"
	"os/exec"
	"path/filepath"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// TestARunOfAMissingProgramNamesTheProgram (IMPL-119): the runner proves that the turn was not sent and that the missing file is its program, also
// when a launcher would copy that program first; the receipt then says cli_missing.
func TestARunOfAMissingProgramNamesTheProgram(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "claude")
	bin := ports.Binary{Path: missing, Digest: "sha256:gone"}
	for name, p := range map[string]ports.Process{
		"started by its path":  {Argv: []string{missing}},
		"copied by a launcher": {Argv: []string{missing}, Executable: bin, WorkspaceCLI: bin},
	} {
		_, err := processRunner{}.Run(t.Context(), p)
		program, ok := errors.AsType[*exec.Error](err)
		if !errors.Is(err, ports.ErrNotStarted) || !ok || !errors.Is(program, fs.ErrNotExist) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
