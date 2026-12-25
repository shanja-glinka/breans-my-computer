// Package taskisolation enforces Linux task filesystem, process and network scopes.
// Other platforms and destination network access fail closed before execution.
package taskisolation

import (
	"context"
	"encoding/json"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	task "github.com/shanja-glinka/agent-threads/services/main/internal/domain/instrumental"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/instrumental"
	orchports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// Tool pins a deployment-approved executable and arguments, never browser argv.
type Tool struct {
	ID     string
	Argv   []string
	Binary orchports.Binary
}

// Config pins the real systemd and bubblewrap executables and immutable runtime
// roots. Only this bounded networkless tool runtime is implemented; provider
// model transport must remain separately admitted by the existing Orchestrator.
type Config struct {
	SystemdRun, Bubblewrap orchports.Binary
	ReadOnlyRoots          []string
	Tools                  []Tool
}

// Executor runs tools inside separate user, PID, mount and network namespaces,
// with cgroup memory/process/time bounds and explicit environment. It requires
// privileged systemd scopes; missing kernel privileges do not trigger fallback.
type Executor struct {
	runner orchports.ProcessRunner
	config Config
}

var _ ports.Executor = (*Executor)(nil)

// New requires pinned binaries and finite tool definitions. Runtime roots are
// operator-controlled immutable system trees, never HOME, credentials or projects.
func New(runner orchports.ProcessRunner, config Config) (*Executor, error) {
	if runner == nil || !binaryValid(config.SystemdRun) || !binaryValid(config.Bubblewrap) || len(config.Tools) == 0 || len(config.Tools) > 64 || len(config.ReadOnlyRoots) == 0 || len(config.ReadOnlyRoots) > 8 {
		return nil, task.ErrUnsupported
	}
	for _, root := range config.ReadOnlyRoots {
		if !slices.Contains([]string{"/usr", "/bin", "/sbin", "/lib", "/lib64"}, root) {
			return nil, task.ErrDenied
		}
	}
	seen := map[string]bool{}
	for _, tool := range config.Tools {
		if tool.ID == "" || seen[tool.ID] || len(tool.Argv) == 0 || !binaryValid(tool.Binary) || tool.Argv[0] != tool.Binary.Path {
			return nil, task.ErrInvalid
		}
		seen[tool.ID] = true
	}
	return &Executor{runner: runner, config: config}, nil
}

func binaryValid(binary orchports.Binary) bool {
	return filepath.IsAbs(binary.Path) && len(binary.Digest) == 64
}

// Execute verifies pinned isolation binaries on every call and refuses network
// destinations before start. systemd failure is unsupported, never host execution.
func (x *Executor) Execute(ctx context.Context, accepted task.Task, workspace ports.WorkspaceLease, request ports.Request) (ports.Result, error) {
	if runtime.GOOS != "linux" || len(accepted.Scope.Destinations) > 0 || workspace == nil || !workspace.ResourceBounded() {
		return ports.Result{Stopped: true}, task.ErrUnsupported
	}
	if err := accepted.Validate(); err != nil {
		return ports.Result{Stopped: true}, err
	}
	if !slices.Contains(accepted.Scope.Tools, request.Tool) || !json.Valid(request.Input) || int64(len(request.Input)) > accepted.Bounds.MaxOutputBytes {
		return ports.Result{Stopped: true}, task.ErrDenied
	}
	var command []string
	var binary orchports.Binary
	for _, tool := range x.config.Tools {
		if tool.ID == request.Tool {
			command = tool.Argv
			binary = tool.Binary
			break
		}
	}
	if len(command) == 0 {
		return ports.Result{Stopped: true}, task.ErrUnsupported
	}
	for _, pinned := range []orchports.Binary{x.config.SystemdRun, x.config.Bubblewrap, binary} {
		found, err := x.runner.Resolve(pinned.Path)
		if err != nil || found != pinned {
			return ports.Result{Stopped: true}, task.ErrUnsupported
		}
	}
	argv := []string{x.config.SystemdRun.Path, "--scope", "--quiet", "--collect", "--property=MemoryMax=" + strconv.FormatInt(accepted.Bounds.MaxRSSMB, 10) + "M", "--property=MemorySwapMax=0", "--property=TasksMax=" + strconv.Itoa(accepted.Bounds.MaxProcesses), "--property=RuntimeMaxSec=" + strconv.FormatInt((accepted.Bounds.TimeoutMS+999)/1000, 10), "--property=CPUQuota=100%", x.config.Bubblewrap.Path, "--unshare-all", "--unshare-user", "--unshare-pid", "--unshare-net", "--unshare-cgroup", "--disable-userns", "--assert-userns-disabled", "--cap-drop", "ALL", "--die-with-parent", "--new-session", "--clearenv", "--setenv", "PATH", "/usr/bin:/bin", "--setenv", "HOME", "/tmp/home", "--proc", "/proc", "--dev", "/dev", "--size", strconv.FormatInt(accepted.Bounds.MaxWorkspaceBytes, 10), "--tmpfs", "/tmp", "--dir", "/tmp/home"}
	for _, root := range x.config.ReadOnlyRoots {
		argv = append(argv, "--ro-bind", root, root)
	}
	argv = append(argv, "--dir", "/work", "--ro-bind", workspace.Path(), "/work")
	for _, allowed := range accepted.Scope.Paths {
		argv = append(argv, "--bind", filepath.Join(workspace.Path(), allowed), "/work/"+allowed)
	}
	argv = append(argv, "--chdir", "/work", "--", command[0])
	argv = append(argv, command[1:]...)
	ctx, cancel := context.WithTimeout(ctx, time.Duration(accepted.Bounds.TimeoutMS)*time.Millisecond)
	defer cancel()
	raw, err := x.runner.Run(ctx, orchports.Process{Argv: argv, Env: []string{"PATH=/usr/bin:/bin"}, Stdin: request.Input, MaxOutput: int(accepted.Bounds.MaxOutputBytes), MaxRSSKB: int(accepted.Bounds.MaxRSSMB * 1024), Grace: time.Second})
	if err != nil {
		return ports.Result{}, err
	}
	// Bubblewrap's PID namespace tears down all descendants when its init exits;
	// the existing process supervisor additionally proves its process tree stop.
	runtimeDigest := task.Digest([]byte(strings.Join(argv, "\x00")))
	return ports.Result{Output: raw, Stopped: true, RuntimeDigest: runtimeDigest}, nil
}
