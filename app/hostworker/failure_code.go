package hostworker

import (
	"errors"
	"io/fs"
	"os/exec"
)

// The codes of a turn that ended without an answer because of its program (IMPL-119, D-221 items 6, 7): words of the platform that travel with the
// receipt to every reader of the turn. Nothing of the output of the program goes with them.
const (
	// codeMemoryLimit is the code of a turn whose process tree took more memory than the turn may.
	codeMemoryLimit = "memory_limit"
	// codeCLIMissing is the code of a turn whose program is not on the computer.
	codeCLIMissing = "cli_missing"
	// codeCLICrashed is the code of a turn whose program ended by itself with an error or a signal.
	codeCLICrashed = "cli_crashed"
	// codeStartFailed is the code of a turn whose program is there and the computer could not start it.
	codeStartFailed = "start_failed"
	// codeExecutorError is the code of a failure the host cannot name.
	codeExecutorError = "executor_error"
	// codeCLINotStarted is the code of a turn the host never handed to the provider, for a cause other than a missing or a crashed program.
	codeCLINotStarted = "cli_not_started"
)

// failureCode names why the turn that ended with err failed after it may have been sent.
func failureCode(err error) string {
	var memory interface{ MemoryLimit() bool }
	var start interface{ NotStarted() bool }
	var exit interface{ ExitCode() int }
	switch {
	case errors.As(err, &memory):
		return codeMemoryLimit
	case programMissing(err):
		return codeCLIMissing
	case errors.As(err, &start):
		return codeStartFailed
	case errors.As(err, &exit):
		return codeCLICrashed
	}
	return codeExecutorError
}

// notStartedCode names why a turn that was provably never sent did not start: its program is missing, or it began and closed with an error before
// it asked the model (codexcli joins the exit status to the proof). The exit status of an isolating launcher that refused the run is not one of the
// program, which never ran.
func notStartedCode(err error) string {
	var refusal interface{ LauncherRefused() bool }
	var exit interface{ ExitCode() int }
	switch {
	case errors.As(err, &refusal) && refusal.LauncherRefused():
		return codeCLINotStarted
	case programMissing(err):
		return codeCLIMissing
	case errors.As(err, &exit):
		return codeCLICrashed
	}
	return codeCLINotStarted
}

// programMissing reports whether err says that the executable itself is not there: a failed lookup, or a start the operating system refused for
// the missing file. A missing work folder is a path error of another operation and is not one.
func programMissing(err error) bool {
	if errors.Is(err, exec.ErrNotFound) {
		return true
	}
	if lookup, ok := errors.AsType[*exec.Error](err); ok {
		return errors.Is(lookup, fs.ErrNotExist)
	}
	path, ok := errors.AsType[*fs.PathError](err)
	return ok && path.Op == "fork/exec" && errors.Is(path, fs.ErrNotExist)
}
