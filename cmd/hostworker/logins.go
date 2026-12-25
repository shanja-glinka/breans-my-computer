package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/providerlogins"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostclient"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// loginScanEvery is how often the worker reads the candidates of the provider logins again (IMPL-084 D-192).
const loginScanEvery = 30 * time.Second

// loginVersionWaitDelay bounds how long a --version run waits for its output after the process ended.
const loginVersionWaitDelay = time.Second

// loginSnapshotOutput caps the bytes a --version run may print; the version line is all the registry keeps.
const loginSnapshotOutput = 4096

// loginExecutors returns the executor names of executors, sorted.
func loginExecutors[V any](executors map[string]V) []string {
	return slices.DeleteFunc(slices.Sorted(maps.Keys(executors)), wire.APIExecutor)
}

// openLoginRegistry opens the provider logins of this computer under its state root. The owner's home directory, the PATH of this
// process and its user ID bound the candidates; ~/.local/bin is always scanned too, since the window's command for a new account
// creates it there whatever PATH the program was started with (IMPL-087 F12). executors name the workers that get a default login; nil
// adds none. programs name the command each executor's primary login runs as configured (HOST_CLAUDE_BIN, HOST_CODEX_BIN): its base name
// is what the window shows in the sign-in command (F06), and the command itself is how a candidate that is that login is told apart and
// not offered again (IMPL-087 live r3).
func openLoginRegistry(state string, executors []string, programs map[string]string, log *slog.Logger) (*hostworker.LoginRegistry, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("find the home directory: %w", err)
	}
	path := filepath.SplitList(os.Getenv("PATH"))
	// ~/.local/bin is always scanned; when the PATH lacks it, the report says so for the logins found there (IMPL-087 r3 D03).
	outside := ""
	if local := filepath.Join(home, ".local", "bin"); !slices.Contains(path, local) {
		path = append(path, local)
		outside = local
	}
	return hostworker.OpenLoginRegistry(hostworker.LoginRegistryConfig{
		Root:         state,
		Executors:    executors,
		Programs:     programBases(programs),
		ProgramPaths: programs,
		Home:         home,
		Path:         path,
		OutsidePath:  outside,
		UID:          os.Getuid(),
		Version:      runLoginVersion,
		Log:          log,
	})
}

// programBases returns the base name of each configured program; nil stays nil.
func programBases(programs map[string]string) map[string]string {
	if programs == nil {
		return nil
	}
	out := make(map[string]string, len(programs))
	for ex, p := range programs {
		out[ex] = filepath.Base(p)
	}
	return out
}

// linkWithProgram makes every poll and registration of link carry the report of program, which already holds the provider logins
// (IMPL-087 r2 item 14); a nil program leaves link as it is, polling with an empty body.
func linkWithProgram(link *hostclient.Client, program func() *ports.ProgramStatus) *hostclient.Client {
	if program == nil {
		return link
	}
	return link.WithProgram(program)
}

// runLoginVersion runs the snapshot of a login command with --version and returns the first line it printed. The command gets no
// input, its standard error is dropped, its output is bounded, and the caller's context bounds its time.
func runLoginVersion(ctx context.Context, path string) (string, error) {
	cmd := exec.CommandContext(ctx, path, "--version")
	out := &boundedOutput{max: loginSnapshotOutput}
	cmd.Stdout = out
	cmd.WaitDelay = loginVersionWaitDelay
	if err := cmd.Run(); err != nil {
		return "", err
	}
	line, _, _ := strings.Cut(string(out.buf), "\n")
	return strings.TrimSpace(line), nil
}

// boundedOutput keeps at most max bytes of what is written to it and discards the rest.
type boundedOutput struct {
	buf []byte
	max int
}

// Write implements [io.Writer]; it never fails, so a command that prints more than max bytes is not stopped.
func (b *boundedOutput) Write(p []byte) (int, error) {
	if room := b.max - len(b.buf); room > 0 {
		b.buf = append(b.buf, p[:min(room, len(p))]...)
	}
	return len(p), nil
}

// loginsAction runs the local action of the provider logins: list, add, confirm and remove (IMPL-084 D-192). The worker keeps the same
// registry in its memory and reads the file again when it changed, so an action here takes effect on the worker's next use.
func loginsAction(args []string, state string, stdout, stderr io.Writer) int {
	if state == "" || len(args) == 0 {
		return loginsUsage(stderr)
	}
	log := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	reg, err := openLoginRegistry(state, nil, nil, log)
	if err != nil {
		say(stderr, "hostworker: provider logins:", err)
		return 1
	}
	ctx := context.Background()
	rest := args[1:]
	switch args[0] {
	case "list":
		return loginsList(reg, stdout)
	case "add":
		if len(rest) != 2 {
			return loginsUsage(stderr)
		}
		return loginsAdd(ctx, reg, rest[0], rest[1], stdout, stderr)
	case "confirm":
		if len(rest) != 1 {
			return loginsUsage(stderr)
		}
		l, err := reg.Confirm(ctx, rest[0])
		if err != nil {
			say(stderr, "hostworker: confirm:", err)
			return 1
		}
		say(stdout, "confirmed", l.ID, "generation", l.Generation, "- the login is unchecked until its next turn")
		return 0
	case "remove":
		if len(rest) != 1 {
			return loginsUsage(stderr)
		}
		return loginsRemove(ctx, reg, rest[0], stdout, stderr)
	default:
		return loginsUsage(stderr)
	}
}

// loginsUsage prints the usage of the logins action and returns the exit code of a wrong use.
func loginsUsage(stderr io.Writer) int {
	say(stderr, "usage: breans logins list | add <claude|codex> <path> | confirm <id> | remove <id>")
	return 2
}

// loginsList prints the logins of every executor and, below them, the candidates the computer has and the list does not use yet.
func loginsList(reg *hostworker.LoginRegistry, stdout io.Writer) int {
	reg.Scan()
	rep := reg.Report()
	if len(rep) == 0 {
		say(stdout, "no provider logins")
		return 0
	}
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	say(tw, "ID\tEXECUTOR\tLABEL\tSTATE\tORDER\tENABLED")
	for _, ex := range rep {
		for _, it := range ex.Items {
			sayf(tw, "%s\t%s\t%s\t%s\t%d\t%t\n", it.ID, ex.Executor, it.Label, it.State, it.Order+1, it.Enabled)
		}
	}
	say(tw, "ID\tEXECUTOR\tLABEL\tKIND\tFOUND, NOT ADDED")
	for _, ex := range rep {
		for _, c := range ex.Candidates {
			sayf(tw, "%s\t%s\t%s\t%s\tadd with: breans logins add %s <path>\n", c.ID, ex.Executor, c.Label, c.Kind, ex.Executor)
		}
	}
	if err := tw.Flush(); err != nil {
		return 1
	}
	return 0
}

// loginsAdd adds the command or configuration folder at path as a login of executor, unchecked at generation 1.
func loginsAdd(ctx context.Context, reg *hostworker.LoginRegistry, executor, path string, stdout, stderr io.Writer) int {
	cand, err := reg.InspectPath(executor, path)
	if err != nil {
		say(stderr, "hostworker: add:", err)
		return 1
	}
	opID, err := hostworker.NewOperationID()
	if err != nil {
		say(stderr, "hostworker: add:", err)
		return 1
	}
	res, err := reg.Apply(ctx, providerlogins.Op{OperationID: opID, ExpectedRevision: reg.Snapshot().Revision, Executor: executor}, &cand)
	if err != nil {
		say(stderr, "hostworker: add:", err)
		return 1
	}
	return reportLoginOp(res, "added "+cand.ID+" as "+cand.Label, stdout, stderr)
}

// loginsRemove deletes the login with id from the list of its executor.
func loginsRemove(ctx context.Context, reg *hostworker.LoginRegistry, id string, stdout, stderr io.Writer) int {
	l, ok := reg.Login(id)
	if !ok {
		say(stderr, "hostworker: remove: no provider login has that identifier")
		return 1
	}
	opID, err := hostworker.NewOperationID()
	if err != nil {
		say(stderr, "hostworker: remove:", err)
		return 1
	}
	op := providerlogins.Op{OperationID: opID, ExpectedRevision: reg.Snapshot().Revision, Executor: l.Executor, Remove: []string{id}}
	res, err := reg.Apply(ctx, op, nil)
	if err != nil {
		say(stderr, "hostworker: remove:", err)
		return 1
	}
	return reportLoginOp(res, "removed "+id, stdout, stderr)
}

// reportLoginOp prints the outcome of an operation on the list: done when it applied, and the reason otherwise.
func reportLoginOp(res providerlogins.OpResult, done string, stdout, stderr io.Writer) int {
	switch res.Outcome {
	case providerlogins.OpApplied:
		say(stdout, done, "- list revision", res.Revision)
		return 0
	case providerlogins.OpStaleRevision:
		say(stderr, "hostworker: the list changed while the command ran; run it again")
	default:
		say(stderr, "hostworker: the list did not change: the label is taken, the list is full, or the login does not fit its executor")
	}
	return 1
}

// personalLogins returns the logins the worker chooses from and the CLI executor of each login (IMPL-084 D-192). The default login of
// each executor is the program's own executor of that name; a command login gets an executor from build, made once for each login and
// generation, that runs the login's private copy. Other kinds of login have no executor yet and cannot run turns. Without a registry
// both results are nil, and the worker runs every turn on the program's executors, as before.
func personalLogins(reg *hostworker.LoginRegistry, defaults map[string]ports.CLIExecutor,
	build func(executor, bin string) (ports.CLIExecutor, bool),
) (routes hostworker.LoginRoutes, executorOf func(providerlogins.Login) (ports.CLIExecutor, bool)) {
	if reg == nil {
		return nil, nil
	}
	var mu sync.Mutex
	built := map[string]ports.CLIExecutor{}
	return reg.Routes(), func(l providerlogins.Login) (ports.CLIExecutor, bool) {
		if l.Kind == providerlogins.KindDefault {
			cli, ok := defaults[l.Executor]
			return cli, ok
		}
		bin := reg.SnapshotPath(l)
		if bin == "" {
			return nil, false
		}
		mu.Lock()
		defer mu.Unlock()
		key := l.ID + "/" + strconv.FormatInt(l.Generation, 10)
		if cli, ok := built[key]; ok {
			return cli, true
		}
		cli, ok := build(l.Executor, bin)
		if !ok {
			return nil, false
		}
		built[key] = cli
		return cli, true
	}
}
