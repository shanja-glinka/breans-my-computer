// Package variablerun runs one command with the selected computer variables.
// Only a guarded child can receive them. A caller receives filtered text and
// the reasons of this package, never a raw system error.
package variablerun

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/variables"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/redact"
)

const (
	// InsideCommand is the private workcore entry point in a sandbox.
	InsideCommand = "inside-variables"
	maxInput      = 1 << 20
	maxCapture    = 4 << 20
	maxOutput     = 64 << 10
)

const (
	timeLimit = 90 * time.Second
	// stopLimit is how long the program inside has to end everything the command
	// started before it is killed itself. Its own sweep takes less.
	stopLimit = 8 * time.Second
)

// Reasons are shown to the agent, which passes them on to the owner.
var (
	errRefused = &variables.Failure{Reason: "Nothing ran. The command, a variable name or an address is invalid, or a value was put in the arguments. Refer to a variable by its name in the environment."}
	errGuard   = &variables.Failure{Reason: "Nothing ran. Isolation is unavailable on this computer, and a command with variables never runs without it."}
	errMissing = &variables.Failure{Reason: "Nothing ran. The program was not found among the system programs, Homebrew and the version managers of this computer."}
	errBlocked = &variables.Failure{Reason: "Nothing ran. The program cannot start in isolation: it is not executable or is outside the folders of the system, Homebrew and version managers."}
	errLate    = &variables.Failure{Reason: "The command was stopped because it did not finish within 90 seconds. Check its effect before retrying."}
	errOutput  = &variables.Failure{Reason: "The command ran, but its output was withheld: it is not plain text or is larger than 4 MiB. Save it to a file and print only the needed part."}
	errUnclear = &variables.Failure{StopUnconfirmed: true, Reason: "The computer could not confirm that the command and its children stopped. Check the computer before retrying."}
	errLeft    = &variables.Failure{Reason: "The command ran, but its private folder could not be removed from the computer. The owner should delete the breans-variables folder in the temporary folder."}
)

// request passes through a pipe after the guard starts. Neither the arguments
// nor the environment of the guard or workcore contain the selected values.
type request struct {
	Args   []string
	Values map[string]string
	Proxy  string
}

func (r request) valid() bool {
	if len(r.Args) == 0 || r.Args[0] == "" || len(r.Values) == 0 {
		return false
	}
	for k, v := range r.Values {
		if !worksessionv1.ValidVariableName(k) || v == "" || strings.ContainsRune(v, 0) || !utf8.ValidString(v) {
			return false
		}
	}
	for _, arg := range r.Args {
		if !utf8.ValidString(arg) || strings.ContainsRune(arg, 0) {
			return false
		}
	}
	return true
}

// Run executes argv in a private working directory that is removed afterwards.
// A nonempty dir must be the trusted per-turn helper folder, never a path
// supplied by a tool call. Only a bounded copy of its plain files is made
// available, with no writeback. An error is a [variables.Failure] or ctx.Err().
func Run(ctx context.Context, argv []string, dir string, values map[string]string, addresses []string) (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", errGuard
	}
	exe, err = filepath.EvalSymlinks(exe)
	if err != nil {
		return "", errGuard
	}
	return run(ctx, filepath.Join(filepath.Dir(exe), "workcore"), request{Args: argv, Values: values}, dir, addresses, dialPublic)
}

func run(ctx context.Context, helper string, r request, dir string, addresses []string, dial dialer) (text string, err error) {
	if !r.valid() || !worksessionv1.ValidVariableAddresses(addresses) {
		return "", errRefused
	}
	mask := redact.New(r.Values)
	if mask.Contains([]byte(strings.Join(r.Args, "\x00"))) {
		return "", errRefused
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	sweepFolders(os.TempDir())
	root, err := os.MkdirTemp("", folderPrefix)
	if err != nil {
		return "", errGuard
	}
	defer func() {
		if removeTree(root) != nil && !errors.Is(err, errUnclear) {
			text, err = "", errLeft
		}
	}()
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil || !filepath.IsAbs(resolved) || prepare(ctx, resolved, dir) != nil {
		return "", errGuard
	}
	root = resolved
	ctx, cancel := context.WithTimeoutCause(ctx, timeLimit, errLate)
	defer cancel()
	anyAddress := len(addresses) == 1 && addresses[0] == "*"
	var g *gate
	if len(addresses) > 0 && !anyAddress {
		l, proxy, err := listen(ctx, root)
		if err != nil {
			return "", errGuard
		}
		g = &gate{allowed: slices.Clone(addresses), dial: dial}
		stop := startGate(ctx, l, g)
		defer stop()
		r.Proxy = proxy
	}
	input, err := json.Marshal(r)
	if err != nil || len(input) > maxInput {
		return "", errRefused
	}
	cmd := guard(ctx, helper, root, r.Proxy, anyAddress)
	if cmd == nil {
		return "", errGuard
	}
	text, err = execute(ctx, cmd, input, mask)
	var failed *variables.Failure
	note := networkNote(r.Values, addresses, g)
	switch {
	case note == "":
	case errors.As(err, &failed) && failed.ExitCode != 0:
		noted := *failed
		noted.Reason += " " + note
		err = &noted
	case err == nil && g != nil:
		// A script may go on after a refused connection.
		text = strings.TrimRight(text, "\n") + "\n\n" + note
	}
	return text, err
}

// networkNote explains a failed connection. A host can contain a value the
// command put there, possibly in another case, so only a clean name is shown.
func networkNote(values map[string]string, addresses []string, g *gate) string {
	if len(addresses) == 0 {
		return "It had no network, because these variables have no common allowed address. The owner can add one under My Computer → What it can do → Variables."
	}
	if g == nil {
		return ""
	}
	folded := map[string]string{}
	for name, value := range values {
		folded[name] = strings.ToLower(value)
	}
	exact, lower := redact.New(values), redact.New(folded)
	clean := func(hosts []string) []string {
		hosts = slices.DeleteFunc(hosts, func(host string) bool {
			return exact.Contains([]byte(host)) || lower.Contains([]byte(strings.ToLower(host)))
		})
		for i, host := range hosts {
			if name, _, err := net.SplitHostPort(host); err == nil {
				hosts[i] = name
			}
		}
		return hosts
	}
	refused, silent := g.kept()
	found := len(refused)
	var notes []string
	if refused = clean(refused); len(refused) > 0 {
		notes = append(notes, "Not allowed for these variables: "+strings.Join(refused, ", ")+".")
	} else if found > 0 {
		notes = append(notes, "An address outside the list was refused.")
	}
	if found > 0 {
		allowed := clean(slices.Clone(addresses))
		if len(allowed) == len(addresses) {
			notes = append(notes, "Allowed: HTTPS on port 443 of "+strings.Join(allowed, ", ")+". The owner can change the list under My Computer → What it can do → Variables.")
		} else {
			notes = append(notes, "The owner can check the allowed addresses under My Computer → What it can do → Variables.")
		}
	}
	if silent = clean(silent); len(silent) > 0 {
		notes = append(notes, "No connection to a public address of: "+strings.Join(silent, ", ")+".")
	}
	return strings.Join(notes, " ")
}

// execute starts the guard and hands it the request. The input pipe stays open
// as a lifeline: when it closes, on cancellation or with the death of this
// process, the program inside ends everything the command has started. The
// command must have been created with the same context.
func execute(ctx context.Context, cmd *exec.Cmd, input []byte, mask *redact.Mask) (string, error) {
	in, err := cmd.StdinPipe()
	if err != nil {
		return "", errGuard
	}
	defer func() { _ = in.Close() }()
	from, to, err := os.Pipe()
	if err != nil {
		return "", errGuard
	}
	defer func() { _ = from.Close() }()
	var out capture
	// os/exec uses one pipe for equal writers. This preserves a match even
	// when the command writes its two halves to different descriptors.
	cmd.Stdout, cmd.Stderr = &out, &out
	cmd.ExtraFiles = []*os.File{to}
	cmd.Cancel, cmd.WaitDelay = in.Close, stopLimit
	err = cmd.Start()
	_ = to.Close()
	if err != nil {
		return "", errGuard
	}
	_, _ = in.Write(input)
	result := readReport(ctx, from, in) // the program inside is its only writer
	waited := cmd.Wait()
	late := errors.Is(context.Cause(ctx), errLate)
	// Once released, an interrupted command needs the same proof of shutdown
	// as a completed one. Cancellation alone says nothing about descendants.
	if result.State == stateReady || result.State == stateEnded && (!result.Clean || errors.Is(waited, exec.ErrWaitDelay)) {
		return "", errUnclear
	}
	if ctx.Err() != nil && !late {
		return "", ctx.Err()
	}
	switch {
	case result.State == "":
		return "", errGuard
	case result.State == stateMissing:
		return "", errMissing
	case result.State == stateBlocked:
		return "", errBlocked
	case result.State != stateEnded:
		return "", errUnclear
	case late:
		// Even a complete line may be only a prefix of a wrapped credential.
		return "", errLate
	}
	text, err := out.result(mask)
	switch {
	case err != nil && result.Code != 0:
		return "", &variables.Failure{Reason: variables.Exited(result.Code, "").Reason + " Its output was withheld: it is not plain text or is larger than 4 MiB.", ExitCode: result.Code}
	case err != nil:
		return "", err
	case result.Code != 0:
		return "", variables.Exited(result.Code, text)
	}
	return text, nil
}

type capture struct {
	buf  bytes.Buffer
	over bool
}

func (c *capture) Write(p []byte) (int, error) {
	if c.over || len(p) > maxCapture-c.buf.Len() {
		c.over = true
		return len(p), nil
	}
	return c.buf.Write(p)
}

// result filters complete output before truncation.
func (c *capture) result(mask *redact.Mask) (string, error) {
	raw := c.buf.Bytes()
	if c.over || !utf8.Valid(raw) || bytes.IndexByte(raw, 0) >= 0 {
		return "", errOutput
	}
	s := mask.Text(string(raw))
	if len(s) > maxOutput {
		s = s[:maxOutput]
		for !utf8.ValidString(s) {
			s = s[:len(s)-1]
		}
	}
	return s, nil
}
