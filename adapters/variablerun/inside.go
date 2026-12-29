package variablerun

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"syscall"
)

// States of the report of the program inside. Without the first word nothing
// has run: the system refused the guard.
const (
	stateMissing = "missing"
	stateBlocked = "blocked"
	stateReady   = "ready"
	stateEnded   = "ended"
	startByte    = 1
)

// reportFile is the pipe to the caller. No child of the program inherits it.
const reportFile = 3

// report tells how the command ended. Its exit code cannot travel as the one
// of the guard: a failed guard has a code of its own.
type report struct {
	State string
	Code  int
	Clean bool // nothing the command started is left
}

func readReport(ctx context.Context, from io.Reader, lifeline io.Writer) report {
	var last report
	for words := json.NewDecoder(io.LimitReader(from, 4<<10)); ; {
		var next report
		if words.Decode(&next) != nil {
			return last
		}
		if next.State == stateReady && last.State == "" {
			// Only release a prepared command while the caller still has access.
			// On cancellation the context watcher closes the pipe instead.
			if ctx.Err() != nil {
				return report{State: stateBlocked}
			}
			if n, _ := lifeline.Write([]byte{startByte}); n == 0 {
				return report{State: stateBlocked}
			}
		}
		last = next
	}
}

// Inside handles the private workcore entry point. The caller has already
// installed the OS sandbox. The request comes first in the only input pipe,
// and the end of that pipe means that the caller wants everything to stop.
func Inside() int {
	syscall.CloseOnExec(reportFile)
	to := os.NewFile(reportFile, "report")
	if to == nil || !fenced() || !preventCoreDump() {
		return 1
	}
	var r request
	input := json.NewDecoder(io.LimitReader(os.Stdin, maxInput+1))
	if input.Decode(&r) != nil || !r.valid() {
		return 1
	}
	env := os.Environ()
	if r.Proxy != "" {
		proxy := "http://" + r.Proxy
		// The gate refuses plain HTTP, but only by asking it can it name the address.
		env = append(env, "HTTPS_PROXY="+proxy, "https_proxy="+proxy, "HTTP_PROXY="+proxy, "http_proxy="+proxy, "NODE_USE_ENV_PROXY=1")
	}
	for k, v := range r.Values {
		env = append(env, k+"="+v)
	}
	leave, err := enter(r)
	if err != nil {
		return 1
	}
	defer leave()
	supervise(r.Args, env, json.NewEncoder(to), os.Stdin)
	return 0
}

// supervise runs the command as a child, so that the shell, its pipelines and
// their children all end here, whatever session they moved to.
func supervise(args, env []string, tell *json.Encoder, lifeline io.Reader) {
	program, err := exec.LookPath(args[0])
	if err != nil {
		state := stateMissing
		if errors.Is(err, fs.ErrPermission) {
			state = stateBlocked
		}
		_ = tell.Encode(report{State: state})
		return
	}
	cmd := exec.Command(program, args[1:]...) //nolint:gosec,noctx // the sandbox is in force and the lifeline ends it
	cmd.Args[0], cmd.Env = args[0], env
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if !ready(tell, lifeline) {
		return
	}
	if cmd.Start() != nil {
		_ = tell.Encode(report{State: stateBlocked})
		return
	}
	ended, dropped := make(chan struct{}), make(chan struct{})
	go func() { _ = cmd.Wait(); close(ended) }()
	go func() { _, _ = io.Copy(io.Discard, lifeline); close(dropped) }()
	select {
	case <-ended:
	case <-dropped:
		_ = cmd.Process.Kill()
	}
	clean := sweep()
	<-ended
	code := cmd.ProcessState.ExitCode()
	if status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		code = 128 + int(status.Signal()) // as a shell reports it
	}
	_ = tell.Encode(report{State: stateEnded, Code: code, Clean: clean})
}

// The initial JSON may have been fully buffered before cancellation. A
// separate acknowledgement cannot be buffered with that request.
func ready(tell *json.Encoder, lifeline io.Reader) bool {
	if tell.Encode(report{State: stateReady}) != nil {
		return false
	}
	var ack [1]byte
	_, err := io.ReadFull(lifeline, ack[:])
	return err == nil && ack[0] == startByte
}
