// Package projectkit installs, runs and shows a project in its copy on the computer of the owner (D-223): the dependencies by the
// lock files of the project, the scripts the project names, and a page of the project. It never takes a command line from an
// agent. The jobs and their order belong to package projectjobs.
package projectkit

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/projectjobs"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// PageRequest is one look at a page of the server of the project.
type PageRequest struct {
	URL           string
	Steps         []projectjobs.Step
	Width, Height int
	// Shot is the picture after the steps, Cover the one of the page as it opened.
	Shot, Cover string
}

// Kit does the jobs of the projects of this computer.
type Kit struct {
	// Trial restricts this job to local checks without installation or network access.
	Trial bool
	Tools
	// Env is the environment of the trusted programs of the kit; a command of a project gets one of its own (environment).
	Env []string

	// installLimit and the others are the time limits; tests lower them.
	installLimit, runLimit, readyLimit, pageLimit time.Duration

	// fence is the program of the guard of this system, "" when there is none; self finds the program that starts a command inside.
	fence string
	self  func() (string, error)
	// caches is the folder of the caches of the projects, cacheLimit their bound.
	caches     string
	cacheLimit int64

	probe      sync.Mutex
	probeCause string
	probeUntil time.Time
}

// Tools are what the kit takes from the rest of the program.
type Tools struct {
	// Look opens a page of this computer in the pinned browser.
	Look func(ctx context.Context, r PageRequest) (projectjobs.PageSeen, error)
	// AwaitExit blocks until the process pid has ended without collecting it.
	AwaitExit func(pid int) error
	// Git runs one command of the git at program in dir and starts nothing the repository there names.
	Git func(ctx context.Context, program, dir string, args ...string) (string, error)
	// Proxy serves the public addresses on l until stop is called. Only Linux needs it, where an installation has no network of its own.
	Proxy func(l net.Listener) (stop func())
	// Dial opens a connection to a public address and to no other; the gate of the fonts uses it.
	Dial func(ctx context.Context, network, address string) (net.Conn, error)
}

var _ projectjobs.Worker = (*Kit)(nil)

// New returns the kit; env is the whole environment of its trusted programs, with PATH and HOME.
func New(env []string, tools Tools) *Kit {
	return &Kit{
		Tools: tools, Env: withProgramDirs(env), fence: fenceProgram(), self: realSelf, caches: userCaches(), cacheLimit: maxCacheBytes,
		installLimit: 10 * time.Minute, runLimit: 15 * time.Minute, readyLimit: 2 * time.Minute, pageLimit: 10 * time.Minute, // the first look of a computer downloads the browser
	}
}

// Do implements [projectjobs.Worker].
func (k *Kit) Do(ctx context.Context, r projectjobs.Request, files projectjobs.Files) projectjobs.Outcome {
	log, err := os.OpenFile(files.Log, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return projectjobs.Outcome{Reason: projectjobs.ReasonBroken, Detail: "журнал не открылся"}
	}
	defer func() { _ = log.Close() }()
	ctx, job := withJob(ctx, files.Mark)
	var out projectjobs.Outcome
	k.do(ctx, r, files, log, &out)
	out.Left = job.left.Load()
	return out
}

func (k *Kit) do(ctx context.Context, r projectjobs.Request, files projectjobs.Files, log *os.File, out *projectjobs.Outcome) {
	if k.Trial && r.Kind != projectjobs.KindRun && r.Kind != projectjobs.KindCheck {
		out.Reason, out.Detail = projectjobs.ReasonUnknown, work.TrialRefusal
		return
	}
	if r.Kind == projectjobs.KindLook && r.Script == "" {
		k.lookHTML(ctx, r, files, out)
		return
	}
	if cause := k.guardCause(ctx); cause != "" {
		if r.Kind == projectjobs.KindPrepare {
			out.Unprepared = cause
		} else {
			failed(out, errUnguarded)
		}
		return
	}
	release, err := k.holdCache(r.Folder)
	if err != nil {
		failed(out, err)
		return
	}
	defer release()
	installs := r.Kind == projectjobs.KindPrepare && r.Script != ""
	switch {
	case installs && !installName(r.Script):
		out.Reason, out.Detail = projectjobs.ReasonUnknown, "с сетью запускается только установка: setup.sh или цель setup, install, deps, dependencies, bootstrap, vendor"
		return
	case installs:
		defer k.trimCaches()
	case r.Kind == projectjobs.KindPrepare:
		k.prepare(ctx, r, log, out)
		k.trimCaches()
		return
	case !k.Trial:
		// A run never starts beside an unfinished installation, and it brings what a changed lock file asks for.
		if st, err := k.Check(ctx, r.Folder); err == nil && st.Need {
			k.prepare(ctx, projectjobs.Request{Work: r.Work, Folder: r.Folder}, log, out)
		} else {
			out.Unprepared = st.Cause
		}
	}
	if ctx.Err() != nil {
		return
	}
	script, err := k.named(ctx, r)
	if err == nil && r.Kind != projectjobs.KindLook && script.serves() {
		err = refuse(projectjobs.ReasonUnknown, "«%s» — это сервер, открой его project_look", r.Script)
	}
	if err != nil {
		failed(out, err)
		return
	}
	before, tracked := k.changes(ctx, r.Folder)
	was := ""
	if tracked {
		was = k.treeOf(ctx, r.Folder, before)
	}
	var kept map[string][]byte
	if !r.Write && r.Own {
		kept = keep(r.Folder, before)
	}
	switch {
	case r.Kind == projectjobs.KindLook:
		k.look(ctx, r, script, files, log, out)
	case installs:
		k.run(ctx, r.Folder, script, access{out: true}, k.installLimit, log, out)
	default:
		scope := runAccess(script)
		if k.Trial {
			scope = access{}
		}
		k.run(ctx, r.Folder, script, scope, k.runLimit, log, out)
	}
	if tracked {
		if tree := k.settle(context.WithoutCancel(ctx), r, before, kept, out); tree == was {
			out.Tree = tree
		}
	}
}

// installName reports a name of a project that means its installation: only such a script gets the network outside.
func installName(name string) bool {
	switch name {
	case "setup.sh", "setup", "install", "deps", "dependencies", "bootstrap", "vendor":
		return true
	}
	return false
}

// run does one command of the project behind the guard, within limit.
func (k *Kit) run(ctx context.Context, folder string, script command, a access, limit time.Duration, log *os.File, out *projectjobs.Outcome) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	code, err := k.behind(ctx, folder, script, a, log)
	out.ExitCode, out.TimedOut = code, errors.Is(ctx.Err(), context.DeadlineExceeded)
	if err != nil {
		failed(out, err)
	}
}

// behind runs one command behind the guard to its end and returns its exit code.
func (k *Kit) behind(ctx context.Context, folder string, c command, a access, log *os.File) (int, error) {
	guarded, cage, err := k.guard(ctx, folder, c, a)
	if err != nil {
		return -1, err
	}
	defer cage.clean()
	code, err := k.exec(ctx, guarded, log)
	cage.sayClosed(log)
	return code, err
}

// sayClosed writes into the log which addresses the gate of the fonts refused: a program shows its own words about them.
func (c cage) sayClosed(log *os.File) {
	if c.closed == nil {
		return
	}
	for _, address := range c.closed() {
		_, _ = fmt.Fprintf(log, "\n%s закрыт: %s\n", address, onlyFonts)
	}
}

// runAccess is what a run gets beyond the common: a folder with a package.json may build a site whose fonts are the ones of Google.
func runAccess(script command) access {
	st, err := os.Stat(filepath.Join(script.dir, manifest))
	return access{fonts: err == nil && st.Mode().IsRegular()}
}

// checkNames are the names of a check a project may have, the one that is meant first.
func checkNames() []string { return []string{"check.sh", "test", "check"} }

// named finds the command of a job. A check without a name is the first one the project has.
func (k *Kit) named(ctx context.Context, r projectjobs.Request) (command, error) {
	if r.Kind != projectjobs.KindCheck || r.Script != "" {
		return k.script(ctx, r)
	}
	for _, name := range checkNames() {
		r.Script = name
		c, err := k.script(ctx, r)
		var no *refusal
		if errors.As(err, &no) && no.reason == projectjobs.ReasonUnknown {
			continue
		}
		return c, err
	}
	return command{}, refuse(projectjobs.ReasonUnknown, "в проекте нет команды проверки: ни check.sh, ни test, ни check")
}

// failed says in the outcome why the job was not done.
func failed(out *projectjobs.Outcome, err error) {
	out.Reason, out.Detail = projectjobs.ReasonBroken, err.Error()
	var no *refusal
	switch {
	case errors.Is(err, errUnguarded):
		out.Reason = projectjobs.ReasonNoGuard
	case errors.As(err, &no):
		out.Reason, out.Detail = no.reason, no.detail
	}
}

// refusal is a job that cannot be done, in words for the agent.
type refusal struct{ reason, detail string }

func (r *refusal) Error() string { return r.reason + ": " + r.detail }

func refuse(reason, format string, args ...any) error {
	return &refusal{reason: reason, detail: fmt.Sprintf(format, args...)}
}

// withProgramDirs adds the usual places of the developer tools to PATH: a program started by the system has a short one. They go before
// /usr/bin, as in the terminal of the person: the old Ruby and the empty Java of macOS lie there, and what only leads to the tools of
// Apple.
func withProgramDirs(env []string) []string {
	env = slices.Clone(env)
	at := slices.IndexFunc(env, func(kv string) bool { return strings.HasPrefix(kv, "PATH=") })
	if at < 0 {
		env, at = append(env, "PATH=/usr/bin:/bin:/usr/sbin:/sbin"), len(env)
	}
	have := filepath.SplitList(strings.TrimPrefix(env[at], "PATH="))
	var add []string
	dirs := []string{"/opt/homebrew/bin", "/usr/local/bin", "/usr/local/go/bin"}
	if home := lookEnv(env, "HOME"); home != "" {
		if versions, _ := filepath.Glob(filepath.Join(home, ".nvm", "versions", "node", "v*", "bin")); len(versions) > 0 {
			dirs = append(dirs, slices.MaxFunc(versions, func(a, b string) int { return slices.Compare(versionOf(a), versionOf(b)) }))
		}
		for _, tool := range homeTools() {
			for _, bin := range tool.bins {
				dirs = append(dirs, filepath.Join(home, filepath.FromSlash(tool.at), bin))
			}
		}
		candidates, _ := filepath.Glob(filepath.Join(home, ".sdkman", "candidates", "*", "current", "bin"))
		dirs = append(dirs, candidates...)
	}
	for _, d := range append(dirs, developerBins()...) {
		if isDir(d) && !slices.Contains(have, d) && !slices.Contains(add, d) {
			add = append(add, d)
		}
	}
	if usr := slices.Index(have, "/usr/bin"); usr >= 0 {
		have = slices.Insert(have, usr, add...)
	} else {
		have = append(have, add...)
	}
	env[at] = "PATH=" + strings.Join(have, string(os.PathListSeparator))
	return env
}

// versionOf reads the numbers of a directory named as NVM names its versions: …/v24.22.0/bin.
func versionOf(bin string) []int {
	var out []int
	for part := range strings.SplitSeq(strings.TrimPrefix(filepath.Base(filepath.Dir(bin)), "v"), ".") {
		n, _ := strconv.Atoi(part)
		out = append(out, n)
	}
	return out
}

func lookEnv(env []string, name string) string {
	for _, kv := range slices.Backward(env) {
		if v, ok := strings.CutPrefix(kv, name+"="); ok {
			return v
		}
	}
	return ""
}
