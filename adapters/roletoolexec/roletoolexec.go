// Package roletoolexec runs a tool written for a role of a Work on the computer of the owner (IMPL-070, D-129): one
// program with its arguments, without a shell. The values a model supplies become separate words of the command, so
// they cannot add a second command, and a value that takes a whole word cannot be read as an option. A run has a time
// limit and a bound on its output.
//
// The package decides nothing about who may run a tool: the caller runs only a tool the owner allowed on this computer.
package roletoolexec

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/personalupdate"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
)

const (
	// MaxValueBytes bounds one argument value.
	MaxValueBytes = 4 << 10
	// MaxArgvBytes bounds the words of a command after substitution.
	MaxArgvBytes = 64 << 10
	// MaxOutputBytes bounds the output of a run that is kept; the rest is dropped and the result says so.
	MaxOutputBytes = 64 << 10
	// MaxImageOutputBytes bounds only the stdout of a declared versioned image-result tool.
	MaxImageOutputBytes = 8 << 20
	// DefaultTimeout is the time limit of a run when the caller sets none.
	DefaultTimeout = 2 * time.Minute
	// MaxTimeout bounds the time limit a caller may set.
	MaxTimeout = 10 * time.Minute
	// StopGrace is how long the processes of a run have to end after SIGTERM before they are killed (IMPL-072 A6.6).
	StopGrace = 5 * time.Second
)

// SelfProgram is the program name that, as the first word of a command, means the program of this computer itself (D-179
// item 2): the run starts the executable of the running process when it is that program, or the program of that name beside
// it (the host worker and the work core lie in one release directory), never one found on PATH.
const SelfProgram = "workcore"

// The environment every run of a tool of a role gets from the computer (D-179 item 3). A program of the computer, the
// command "workcore doc" among them, reads where it may read and write from these, never from its working directory.
const (
	// EnvWorkFolder is the absolute path of the work folder, empty when the role has no access to it.
	EnvWorkFolder = "WORKCORE_TOOL_WORK_FOLDER"
	// EnvFolderMode is the access of the role to the work folder: none, read or write.
	EnvFolderMode = "WORKCORE_TOOL_FOLDER_MODE"
	// EnvTurnDir is the absolute path of the area of the turn of the calling agent, empty when the computer does not know it.
	EnvTurnDir = "WORKCORE_TOOL_TURN_DIR"
	// EnvScope is the Work or the personal conversation the computer confirmed for a run of "workcore meeting" (IMPL-117), and
	// EnvOwnerLinks the links to meetings the owner wrote there with their messages (meetingv1.EncodeLinks). A run of any
	// other command gets none of them.
	EnvScope      = "WORKCORE_TOOL_SCOPE"
	EnvOwnerLinks = "WORKCORE_TOOL_OWNER_LINKS"
	// EnvFolderOwn is "1" for a copy of the project no one but the calling task works in (D-223).
	EnvFolderOwn = "WORKCORE_TOOL_FOLDER_OWN"
	// EnvExecution, EnvItem and EnvParticipant name the attempt the tool runs for: the journal of the runs of a project keeps them.
	EnvExecution   = "WORKCORE_TOOL_EXECUTION"
	EnvItem        = "WORKCORE_TOOL_ITEM"
	EnvParticipant = "WORKCORE_TOOL_PARTICIPANT"
	// EnvPersonal names the request of the owner a run acts for: a run at the request of the owner in their personal conversation, which the server checked for this very
	// call (D-223 item 6). "workcore page", "workcore file", "workcore notify" and "workcore note" refuse without it.
	EnvPersonal = "WORKCORE_TOOL_PERSONAL"
	// EnvOwnerWords carries the owner's own words when the request may apply a file change directly.
	EnvOwnerWords = "WORKCORE_TOOL_OWNER_WORDS"
	// EnvRun names the run of the assistant a file change is made in.
	EnvRun = "WORKCORE_TOOL_RUN"
)

// envDataDir tells the program of this computer where the work core keeps its data; it is inherited by that program alone.
const envDataDir = "WORKCORE_DATA_DIR"

// SelfCommand is a subcommand of [SelfProgram] a tool of a role may run: "workcore doc", the program of the library skill
// "Documents and spreadsheets" (D-179). [SelfVideoCommand] and [SelfMeetingCommand] are the others. The remaining subcommands of the
// program of this computer (tools, send, serve …) belong to its owner and are never started through a tool of a role.
const SelfCommand = "doc"

// SelfVideoCommand is the second subcommand of [SelfProgram] a tool of a role may run: "workcore video", the program of the
// library skills of video production (D-196); it reads and writes under the same place as "workcore doc".
const SelfVideoCommand = "video"

// SelfMeetingCommand is the third subcommand of [SelfProgram] a tool of a role may run: "workcore meeting", the program of the
// library skill of meeting notes (IMPL-117), and only with one of the operations of an agent ([MeetingOperation]).
const SelfMeetingCommand = "meeting"

// MeetingOperation reports an operation of "workcore meeting" an agent may run. The others (setup, signin, doctor, run) belong
// to the owner in a terminal and to the work core.
func MeetingOperation(name string) bool {
	switch name {
	case "join", "status", "transcript", "leave", "save", "transcribe", "list":
		return true
	}
	return false
}

// SelfProjectCommand is the subcommand of [SelfProgram] that installs, runs and shows the project of a Work (D-223), and only with
// one of the operations of an agent ([ProjectOperation]).
const SelfProjectCommand = "project"

// ProjectOperation reports an operation of "workcore project" an agent may run. The others (exec, inside) belong to the program itself.
func ProjectOperation(name string) bool {
	switch name {
	case "prepare", "run", "check", "look", "wait":
		return true
	}
	return false
}

// builtinProjectCommands are the commands by which the roles of Breans called a project before "workcore project", with the names of
// their tools, and what each means now. A role a Work has started with is never changed, so the computer reads them so at every run and
// the code of the project stays behind its guard (D-242). The same words under another name are of another author and run as they are.
func builtinProjectCommands() map[[2]string][]string {
	return map[[2]string][]string{
		{"npm_install_locked", "npm ci"}: {SelfProgram, SelfProjectCommand, "prepare"},
		{"npm_run", "npm run {script}"}:  {SelfProgram, SelfProjectCommand, "run", "{script}"},
		{"project_setup", "sh setup.sh"}: {SelfProgram, SelfProjectCommand, "prepare", "setup.sh"},
		{"project_check", "sh check.sh"}: {SelfProgram, SelfProjectCommand, "check"},
	}
}

// ProjectCommand returns the words of the command of a tool as "workcore project" when it is one of the roles of Breans that calls the
// project by an older command; ok is false for any other.
func ProjectCommand(tool string, template []string) (argv []string, ok bool) {
	argv, ok = builtinProjectCommands()[[2]string{tool, strings.Join(template, " ")}]
	return argv, ok
}

// DeskOperation reports an operation of the programs of the personal assistant (D-223 item 6) an agent may run: "workcore page",
// "workcore file", "workcore notify" and "workcore note" (D-225 item 8). The operations that change what is allowed (file folders, allow, forget) belong to the owner in
// a terminal.
func DeskOperation(program, name string) bool {
	switch program {
	case "page":
		return name == "read"
	case "notify":
		return name == "show"
	case "note":
		return name == "create" || name == "find" || name == "read"
	case "file":
		switch name {
		case "list", "read", "range", "find", "ask", "watch", "change":
			return true
		}
	}
	return false
}

// envPrefix begins the names of the environment that tells the program of this computer its place (EnvWorkFolder, EnvFolderMode,
// EnvTurnDir); only that program gets them.
const envPrefix = "WORKCORE_TOOL_"

// ErrSelfCommand is returned for a command whose first word is [SelfProgram] and whose next words are no command of an agent: the
// run is refused before anything starts.
var ErrSelfCommand = errors.New("roletoolexec: a role tool may run only workcore doc, video or an allowed operation of meeting, project, page, file, notify, note or demand (top, trend, regions)")

// selfExecutable returns the path of the running executable; the tests replace it.
var selfExecutable = os.Executable //nolint:gochecknoglobals // a hook of the tests, never set by the program

// programOf returns the program to start for the words of a command: the first word itself, or for [SelfProgram] followed by
// [SelfCommand], [SelfVideoCommand], [SelfMeetingCommand] and a [MeetingOperation], [SelfProjectCommand] and a
// [ProjectOperation] or the words of a [DeskOperation], the path of the program of this computer with its links resolved; self reports
// the latter. [SelfProgram] with any other words is [ErrSelfCommand].
func programOf(argv []string) (program string, self bool, err error) {
	if argv[0] != SelfProgram {
		return argv[0], false, nil
	}
	operation := len(argv) >= 3 && (argv[1] == SelfMeetingCommand && MeetingOperation(argv[2]) || argv[1] == SelfProjectCommand && ProjectOperation(argv[2]) ||
		argv[1] == "demand" && clisupport.DemandOperation(argv[2]) || DeskOperation(argv[1], argv[2]))
	if len(argv) < 2 || (argv[1] != SelfCommand && argv[1] != SelfVideoCommand && !operation) {
		sub := "with no subcommand"
		switch {
		case len(argv) >= 3 && (argv[1] == SelfMeetingCommand || argv[1] == SelfProjectCommand || argv[1] == "page" || argv[1] == "file" || argv[1] == "notify" || argv[1] == "note" || argv[1] == "demand"):
			sub = fmt.Sprintf("with the subcommand %q %q", argv[1], argv[2])
		case len(argv) >= 2:
			sub = fmt.Sprintf("with the subcommand %q", argv[1])
		}
		return "", false, fmt.Errorf("%w: %s %s is refused", ErrSelfCommand, SelfProgram, sub)
	}
	exe, err := realSelfExecutable()
	if err != nil {
		return "", false, err
	}
	if filepath.Base(exe) == SelfProgram {
		return exe, true, nil
	}
	beside := filepath.Join(filepath.Dir(exe), SelfProgram)
	if st, err := os.Stat(beside); err == nil && st.Mode().IsRegular() && st.Mode().Perm()&0o111 != 0 {
		return beside, true, nil
	}
	return "", false, fmt.Errorf("%w: the program %q of this computer is not beside %s", ErrTemplate, SelfProgram, exe)
}

func realSelfExecutable() (string, error) {
	exe, err := selfExecutable()
	if err == nil {
		exe, err = filepath.EvalSymlinks(exe)
	}
	if err != nil {
		return "", fmt.Errorf("%w: the program of this computer is not known: %w", ErrTemplate, err)
	}
	return exe, nil
}

// roleRuntimeEnv keeps the shell, locale and desktop session usable without inheriting host credentials or proxy settings.
func roleRuntimeEnv(key string) bool {
	switch key {
	case "PATH", "HOME", "USER", "LOGNAME", "SHELL", "TMPDIR", "TMP", "TEMP", "TZ", "TERM", "COLORTERM",
		"LANG", "LANGUAGE", "LC_ALL", "LC_ADDRESS", "LC_COLLATE", "LC_CTYPE", "LC_IDENTIFICATION", "LC_MEASUREMENT",
		"LC_MESSAGES", "LC_MONETARY", "LC_NAME", "LC_NUMERIC", "LC_PAPER", "LC_TELEPHONE", "LC_TIME",
		"DISPLAY", "WAYLAND_DISPLAY", "XAUTHORITY", "DBUS_SESSION_BUS_ADDRESS", "XDG_RUNTIME_DIR", "XDG_SESSION_TYPE",
		"XDG_DATA_HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME", "__CF_USER_TEXT_ENCODING":
		return true
	default:
		return false
	}
}

// environ gives role commands a bounded runtime environment. WorkCore place variables come only from the current invocation
// and reach only the program of this computer, which alone also inherits where the data of the work core lie.
func environ(inherited, env []string, self bool) []string {
	out := make([]string, 0, len(inherited)+len(env))
	for _, kv := range inherited {
		key, _, ok := strings.Cut(kv, "=")
		if ok && (roleRuntimeEnv(key) || self && key == envDataDir) {
			out = append(out, kv)
		}
	}
	for _, kv := range env {
		key, _, ok := strings.Cut(kv, "=")
		if ok && (roleRuntimeEnv(key) || self && strings.HasPrefix(key, envPrefix)) {
			out = append(out, kv)
		}
	}
	return out
}

// RuntimeEnv keeps of the environment of a process what a program of the owner needs and drops the rest: no key, token or proxy of
// this computer passes. "workcore project" gives it to the programs of a project (D-223).
func RuntimeEnv(inherited []string) []string { return environ(inherited, nil, false) }

// ErrArgument is returned for a value the command cannot take: an unknown or a missing argument, or a value that is too
// long, holds a NUL or a line break, or would be read as an option.
var ErrArgument = errors.New("roletoolexec: argument refused")

// ErrTemplate is returned for a command template that cannot run: no program, or a placeholder in the program.
var ErrTemplate = errors.New("roletoolexec: command template refused")

// Argument is one declared argument of a tool.
type Argument struct {
	Name     string
	Required bool
}

// Result is the outcome of a run.
type Result struct {
	// ExitCode is the exit status of the program, or -1 when it did not start or was stopped.
	ExitCode int
	// Output is the standard output and the standard error of the program in the order they were written, at most
	// MaxOutputBytes.
	Output string
	// Stdout holds image-envelope stdout only for RunImageOutput; ordinary runs leave it empty and keep stdout/stderr in Output.
	Stdout string
	// Truncated reports that the program wrote more than MaxOutputBytes.
	Truncated bool
	// TimedOut reports that the run was stopped at its time limit.
	TimedOut bool
	// Leftover reports that processes the program started outlived it and were stopped with its process group.
	Leftover bool
	// StopFailed reports that the process group of the program could not be stopped: something it started may still run, and the
	// run is no success whatever its exit code (IMPL-072 A6.6). StopError says why.
	StopFailed bool
	StopError  string
	// StopUnproven reports that the end of the program could not be awaited without collecting it on this system, so the group was
	// not signalled after its end: what it left may still run (IMPL-072 A6.6).
	StopUnproven bool
}

// beforeCollect is called with the PID of the program after its group was stopped and before the program is collected; the tests
// read the state of the program there.
var beforeCollect = func(int) {} //nolint:gochecknoglobals // a hook of the tests, never set by the program

// afterCollect is called with the PID of the program once it is collected; the tests end the context of the run there.
var afterCollect = func(int) {} //nolint:gochecknoglobals // a hook of the tests, never set by the program

// WaitExited blocks until the process pid, a child of this one, has ended, without collecting it, so that its group may
// still be signalled by its PID; it answers an error on a system where that cannot be done (IMPL-072 A6.6).
func WaitExited(pid int) error { return waitExited(pid) }

// errMembersUnsettled is the answer of liveMembers when two listings of the processes of a group never agreed: a process may have
// been born between them, so an empty group is not proven.
var errMembersUnsettled = errors.New("roletoolexec: the processes of the group changed between every two listings")

// waitOrKill collects the program, killing it alone at the end of ctx through its handle.
func waitOrKill(ctx context.Context, cmd *exec.Cmd) error {
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		_ = cmd.Process.Kill()
		return <-done
	}
}

// Argv builds the words of the command from its template and the values of a call. A placeholder is "{name}" for a
// declared argument, anywhere in a word but the first one, which is the program. A word that names an optional
// argument the call left out is dropped whole. A value that fills a word alone must not begin with '-', or a model could
// turn it into an option of the program. Only a fixed shipped desktop template can bind the verified launcher.
func Argv(template []string, declared []Argument, values map[string]string) ([]string, error) {
	if len(template) == 0 || template[0] == "" || strings.ContainsAny(template[0], "{}") {
		return nil, fmt.Errorf("%w: the first word is the program and holds no placeholder", ErrTemplate)
	}
	known := make(map[string]bool, len(declared))
	for _, a := range declared {
		known[a.Name] = a.Required
	}
	for name, v := range values {
		if _, ok := known[name]; !ok {
			return nil, fmt.Errorf("%w: %q is not an argument of the tool", ErrArgument, name)
		}
		if len(v) > MaxValueBytes || strings.ContainsAny(v, "\x00\n\r") {
			return nil, fmt.Errorf("%w: the value of %q is too long or holds a NUL or a line break", ErrArgument, name)
		}
	}
	for _, a := range declared {
		if _, ok := values[a.Name]; a.Required && !ok {
			return nil, fmt.Errorf("%w: %q is required", ErrArgument, a.Name)
		}
	}
	argv := []string{template[0]}
	total := len(template[0])
	for _, word := range template[1:] {
		out, keep, err := fill(word, known, values)
		if err != nil {
			return nil, err
		}
		if !keep {
			continue
		}
		total += len(out)
		if total > MaxArgvBytes {
			return nil, fmt.Errorf("%w: the command is longer than %d bytes", ErrArgument, MaxArgvBytes)
		}
		argv = append(argv, out)
	}
	if len(argv) >= 2 && argv[0] == SelfProgram && argv[1] == "demand" &&
		(len(argv) < 3 || len(template) < 3 || template[1] != "demand" || template[2] != argv[2] || !clisupport.DemandOperation(argv[2])) {
		return nil, ErrSelfCommand
	}
	if err := checkDesktopSearchTemplate(template, argv); err != nil {
		return nil, err
	}
	return bindManagedDesktop(template, argv, total)
}

// fill substitutes the placeholders of one word. keep is false when the word names an optional argument the call left
// out.
func fill(word string, known map[string]bool, values map[string]string) (out string, keep bool, err error) {
	var b strings.Builder
	rest := word
	for {
		open := strings.IndexByte(rest, '{')
		if open < 0 {
			b.WriteString(rest)
			break
		}
		closing := strings.IndexByte(rest[open:], '}')
		if closing < 0 {
			return "", false, fmt.Errorf("%w: word %q has an unclosed placeholder", ErrTemplate, word)
		}
		name := rest[open+1 : open+closing]
		if _, ok := known[name]; !ok {
			return "", false, fmt.Errorf("%w: word %q names %q, which is not an argument of the tool", ErrTemplate, word, name)
		}
		v, given := values[name]
		if !given {
			return "", false, nil
		}
		if open == 0 && closing == len(rest)-1 && b.Len() == 0 && strings.HasPrefix(v, "-") {
			return "", false, fmt.Errorf("%w: the value of %q begins with '-' and would be read as an option", ErrArgument, name)
		}
		b.WriteString(rest[:open])
		b.WriteString(v)
		rest = rest[open+closing+1:]
	}
	return b.String(), true, nil
}

// capped keeps the first limit bytes written to it and counts the rest.
type capped struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (c *capped) Write(p []byte) (int, error) {
	if room := c.limit - c.buf.Len(); room > 0 {
		if len(p) > room {
			c.buf.Write(p[:room])
			c.truncated = true
		} else {
			c.buf.Write(p)
		}
	} else if len(p) > 0 {
		c.truncated = true
	}
	return len(p), nil
}

// Run starts argv[0] with the rest of argv as its arguments in dir, without a shell and with no input, and waits for it
// or for the time limit (DefaultTimeout when timeout is zero, at most MaxTimeout). The program runs in a process group of its
// own; whether it succeeded, failed, was cancelled or reached its limit, what is left of the group is stopped (SIGTERM, then
// SIGKILL after StopGrace) and nothing outside the group is touched (IMPL-072 A6.6). An error is returned only when the program
// could not be started; a program that ran and failed is a Result with its exit code.
func Run(ctx context.Context, dir string, argv []string, timeout time.Duration) (Result, error) {
	return run(ctx, dir, argv, nil, timeout, false)
}

// RunWithEnv is [Run] with env ("NAME=value") added to the environment of this process for the program; a name given in env
// replaces the inherited value of that name. The names of the place of the program of this computer (WORKCORE_TOOL_*) reach
// only "workcore doc": they are dropped from env for any other program, and an inherited value of them reaches no program.
func RunWithEnv(ctx context.Context, dir string, argv, env []string, timeout time.Duration) (Result, error) {
	return run(ctx, dir, argv, env, timeout, false)
}

// RunImageOutput starts the same bounded no-shell process, but captures stdout separately up to [MaxImageOutputBytes] so a
// declared base64 image envelope cannot exceed the ordinary 64 KiB text limit. Stderr stays in Output at [MaxOutputBytes].
func RunImageOutput(ctx context.Context, dir string, argv []string, timeout time.Duration) (Result, error) {
	return run(ctx, dir, argv, nil, timeout, true)
}

// RunImageOutputWithEnv is [RunImageOutput] with env added to the environment of the program, as for [RunWithEnv].
func RunImageOutputWithEnv(ctx context.Context, dir string, argv, env []string, timeout time.Duration) (Result, error) {
	return run(ctx, dir, argv, env, timeout, true)
}

func run(ctx context.Context, dir string, argv, env []string, timeout time.Duration, imageOutput bool) (Result, error) {
	if len(argv) == 0 {
		return Result{ExitCode: -1}, fmt.Errorf("%w: no program", ErrTemplate)
	}
	scope, protected := personalupdate.DesktopRoleScopeFrom(ctx)
	observation := protected && clisupport.IsDesktopObservationCommand(argv)
	guiLauncher := observation || isDesktopSearch(argv)
	var bindErr error
	if observation {
		argv, bindErr = bindDesktopObservation(argv)
	}
	if bindErr != nil {
		return Result{ExitCode: -1}, bindErr
	}
	program, self, perr := programOf(argv)
	if perr != nil {
		return Result{ExitCode: -1}, fmt.Errorf("start %q: %w", argv[0], perr)
	}
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	timeout = min(timeout, MaxTimeout)
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var lease *os.File
	if guiLauncher {
		segment, closeLease, err := personalupdate.OpenDesktopLease(ctx, false)
		if err != nil {
			return Result{ExitCode: -1}, err
		}
		defer closeLease()
		lease = personalupdate.DesktopLeaseFrom(segment)
		argv = append([]string{argv[0], "-gui-lease-v1"}, argv[1:]...)
	}
	// No context is given to the command: os/exec would signal on its own when ctx ends, and it may do so after Wait collected the
	// program, when its number may belong to another process or group. Every signal to the group is sent below, by the code that holds
	// the program uncollected.
	cmd := exec.Command(program, argv[1:]...) //nolint:gosec,noctx // the owner allowed this exact command on this computer (D-129); ctx is honoured below.
	cmd.Dir = dir
	if lease != nil {
		cmd.ExtraFiles = []*os.File{lease}
	}
	// os/exec keeps the last value of a name, so the values of env replace the inherited ones.
	cmd.Env = environ(os.Environ(), env, self)
	managedRole := observation || clisupport.IsBoundManagedDesktopRole(argv)
	if managedRole {
		cmd.Env = append(cmd.Env, clisupport.ManagedDesktopRoleEnv+"=1")
	}
	if (managedRole || guiLauncher) && protected {
		mode := "navigate"
		if scope.ObserveOnly || observation {
			mode = "observe"
		}
		cmd.Env = append(cmd.Env, personalupdate.DesktopRoleScopeEnv+"="+mode)
	}
	var out, stdout, stderr *capped
	if imageOutput {
		stdout, stderr = &capped{limit: MaxImageOutputBytes}, &capped{limit: MaxOutputBytes}
		cmd.Stdout, cmd.Stderr = stdout, stderr
	} else {
		out = &capped{limit: MaxOutputBytes}
		cmd.Stdout, cmd.Stderr = out, out
	}
	cmd.WaitDelay = StopGrace
	ownGroup(cmd)
	if err := ctx.Err(); err != nil {
		// A run whose context already ended is never started, so the program has no effect at all.
		return Result{ExitCode: -1}, fmt.Errorf("start %q: %w", argv[0], err)
	}
	if err := cmd.Start(); err != nil {
		return Result{ExitCode: -1}, fmt.Errorf("start %q: %w", argv[0], err)
	}
	if lease != nil {
		_ = lease.Close()
	}
	group := cmd.Process.Pid
	if told := ports.ToolGroupStartedFrom(ctx); told != nil {
		if err := told(group); err != nil {
			// The caller could not keep the group, so nothing would find it after a restart: it is stopped now, while the leader is
			// uncollected and the number is still the group's own, and the run is an error.
			killGroup(group)
			_ = cmd.Wait()
			afterCollect(group)
			return Result{ExitCode: -1}, fmt.Errorf("start %q: the process group could not be kept, the program was stopped: %w", argv[0], err)
		}
	}
	// The program is awaited without being collected, so its PID, the id of its group, stays its own while the group is signalled:
	// the end of ctx asks the group to stop (SIGTERM) and the group is killed after StopGrace, all before Wait collects the program.
	ended := make(chan error, 1)
	go func() { ended <- waitExited(group) }()
	var held error
	select {
	case held = <-ended:
	case <-ctx.Done():
		termGroup(group)
		select {
		case held = <-ended:
		case <-time.After(StopGrace):
			killGroup(group)
			held = <-ended
		}
	}
	var (
		res Result
		err error
	)
	if held == nil {
		left, stopErr := stopGroup(group, StopGrace)
		res.Leftover = left
		switch {
		case errors.Is(stopErr, errMembersUnsettled):
			// The processes of the group could not be listed twice alike: nothing proves that the group is empty (A6.6).
			res.StopUnproven = true
		case stopErr != nil:
			res.StopFailed, res.StopError = true, stopErr.Error()
		}
		beforeCollect(group)
		err = cmd.Wait()
	} else {
		// Without a proof that the number is still the program's, the group is not signalled after its end; the program alone is
		// stopped at the end of ctx, by the handle of os/exec, which never signals a collected process.
		res.StopUnproven = true
		err = waitOrKill(ctx, cmd)
	}
	afterCollect(group)
	if held == nil && !res.StopFailed && !res.StopUnproven && !groupEmptied(group, StopGrace) {
		// Once the program is collected, no process of its group may be left: a group that still answers is a process the listings
		// missed (or a group that took the number since), and the stop is not proven (A6.6).
		res.StopUnproven = true
	}
	if imageOutput {
		res.Output, res.Stdout, res.Truncated = stderr.buf.String(), stdout.buf.String(), stdout.truncated || stderr.truncated
	} else {
		res.Output, res.Truncated = out.buf.String(), out.truncated
	}
	res.ExitCode = cmd.ProcessState.ExitCode()
	if errors.Is(err, exec.ErrWaitDelay) {
		// The program ended and something it started kept its output open; the group is stopped above.
		err = nil
	}
	if ctx.Err() != nil {
		res.TimedOut = errors.Is(ctx.Err(), context.DeadlineExceeded)
		res.ExitCode = -1
		return res, nil
	}
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		return res, fmt.Errorf("wait for %q: %w", argv[0], err)
	}
	return res, nil
}
