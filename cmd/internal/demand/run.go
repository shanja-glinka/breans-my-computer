// Package demand connects the Wordstat preflight to the isolated registry runner.
package demand

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/ownerdesk"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/roletoolexec"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/variablerun"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/wordstat"
)

// NoteWorkRead shares the private read barrier with the bound Work executor.
func NoteWorkRead(ctx context.Context, dataDir, executionID string) error {
	if !filepath.IsAbs(dataDir) || executionID == "" {
		return ownerdesk.ErrDemandHistory
	}
	desk, err := ownerdesk.Open(dataDir)
	if err != nil {
		return ownerdesk.ErrDemandHistory
	}
	return desk.NoteRead(ctx, wordstat.WorkRequest(executionID), time.Now())
}

// Run hands a fixed request to the isolated client without the helper or project files.
func Run(ctx context.Context, dataDir, request string, privateWork bool, argv []string, values map[string]string, addresses []string) (string, error) {
	if !filepath.IsAbs(dataDir) {
		return wordstat.Failure + "The private read history is unavailable.", nil
	}
	desk, err := ownerdesk.Open(dataDir)
	if err != nil {
		return wordstat.Failure + "The private read history is unavailable.", nil
	}
	if err := wordstat.Admit(ctx, desk, request, privateWork, argv, values, addresses, time.Now()); err != nil {
		if errors.Is(err, ownerdesk.ErrLimit) {
			return wordstat.Failure + "The local limit was reached. Stop collecting and try later.", nil
		}
		return wordstat.Failure + err.Error(), nil
	}
	// The guard mounts the signed sibling at this path on Linux. On macOS
	// the executable stays in the release directory. Never search PATH.
	program := "/run/workcore"
	if runtime.GOOS != "linux" {
		exe, err := os.Executable()
		if err != nil {
			return "", err
		}
		exe, err = filepath.EvalSymlinks(exe)
		if err != nil {
			return "", err
		}
		program = filepath.Join(filepath.Dir(exe), roletoolexec.SelfProgram)
	}
	argv = slices.Clone(argv)
	argv[0] = program
	values[wordstat.EnvGuard] = wordstat.Guarded
	defer delete(values, wordstat.EnvGuard)
	return variablerun.Run(ctx, argv, "", values, []string{wordstat.Host})
}
