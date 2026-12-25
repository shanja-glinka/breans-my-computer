// Package projectkit installs, runs and shows a project in its copy on the computer of the owner (D-223): the dependencies by the
// lock files of the project, the scripts the project names, and a page of its own server. It never takes a command line from an
// agent. The jobs and their order belong to package projectjobs.
package projectkit

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/projectjobs"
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
	// Look opens a page of this computer in the pinned browser.
	Look func(ctx context.Context, r PageRequest) (projectjobs.PageSeen, error)
	// AwaitExit blocks until the process pid has ended without collecting it.
	AwaitExit func(pid int) error
	// Env is the environment of the commands: only what a program of a person needs, no key of this computer.
	Env []string

	// installLimit and the others are the time limits; tests lower them.
	installLimit, runLimit, readyLimit, pageLimit time.Duration
}

var _ projectjobs.Worker = (*Kit)(nil)

// New returns the kit; env is the whole environment of its commands, with PATH and HOME.
func New(env []string, awaitExit func(pid int) error, look func(ctx context.Context, r PageRequest) (projectjobs.PageSeen, error)) *Kit {
	return &Kit{
		Look: look, AwaitExit: awaitExit, Env: withProgramDirs(env),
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
	var out projectjobs.Outcome
	if r.Kind == projectjobs.KindPrepare {
		k.prepare(ctx, r, log, &out)
		return out
	}
	// A run never starts beside an unfinished installation, and it brings what a changed lock file asks for.
	if st, err := k.Check(ctx, r.Folder); err == nil && st.Need {
		k.prepare(ctx, projectjobs.Request{Work: r.Work, Folder: r.Folder}, log, &out)
	} else {
		out.Unprepared = st.Cause
	}
	if ctx.Err() != nil {
		return out
	}
	script, err := k.script(ctx, r)
	if err != nil {
		var no *refusal
		if !errors.As(err, &no) {
			no = &refusal{reason: projectjobs.ReasonBroken, detail: err.Error()}
		}
		out.Reason, out.Detail = no.reason, no.detail
		return out
	}
	before, tracked := k.changes(ctx, r.Folder)
	var kept map[string][]byte
	if !r.Write && r.Own {
		kept = keep(r.Folder, before)
	}
	if r.Kind == projectjobs.KindLook {
		k.look(ctx, r, script, files, log, &out)
	} else {
		k.run(ctx, script, log, &out)
	}
	if tracked {
		k.settle(context.WithoutCancel(ctx), r, before, kept, &out)
	}
	return out
}

func (k *Kit) run(ctx context.Context, script command, log *os.File, out *projectjobs.Outcome) {
	ctx, cancel := context.WithTimeout(ctx, k.runLimit)
	defer cancel()
	code, err := k.exec(ctx, script, log)
	out.ExitCode, out.TimedOut = code, errors.Is(ctx.Err(), context.DeadlineExceeded)
	if err != nil {
		out.Reason, out.Detail = projectjobs.ReasonBroken, err.Error()
	}
}

// refusal is a job that cannot be done, in words for the agent.
type refusal struct{ reason, detail string }

func (r *refusal) Error() string { return r.reason + ": " + r.detail }

func refuse(reason, format string, args ...any) error {
	return &refusal{reason: reason, detail: fmt.Sprintf(format, args...)}
}

// withProgramDirs adds the usual places of the developer tools to PATH: a program started by the system has a short one.
func withProgramDirs(env []string) []string {
	env = slices.Clone(env)
	at := slices.IndexFunc(env, func(kv string) bool { return strings.HasPrefix(kv, "PATH=") })
	if at < 0 {
		env, at = append(env, "PATH=/usr/bin:/bin:/usr/sbin:/sbin"), len(env)
	}
	home := lookEnv(env, "HOME")
	dirs := []string{"/opt/homebrew/bin", "/usr/local/bin", "/usr/local/go/bin"}
	if home != "" {
		dirs = append(dirs, filepath.Join(home, "go", "bin"))
		if versions, _ := filepath.Glob(filepath.Join(home, ".nvm", "versions", "node", "v*", "bin")); len(versions) > 0 {
			dirs = append(dirs, slices.MaxFunc(versions, func(a, b string) int { return slices.Compare(versionOf(a), versionOf(b)) }))
		}
	}
	have := filepath.SplitList(strings.TrimPrefix(env[at], "PATH="))
	for _, d := range dirs {
		if st, err := os.Stat(d); err == nil && st.IsDir() && !slices.Contains(have, d) {
			have = append(have, d)
		}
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

// program finds a program on the PATH of the commands.
func (k *Kit) program(name string) (string, bool) {
	for _, dir := range filepath.SplitList(lookEnv(k.Env, "PATH")) {
		p := filepath.Join(dir, name)
		if st, err := os.Stat(p); filepath.IsAbs(dir) && err == nil && st.Mode().IsRegular() && st.Mode().Perm()&0o111 != 0 {
			return p, true
		}
	}
	return "", false
}
