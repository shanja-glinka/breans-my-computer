package projectkit

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/user"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/projectdeps"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/domain/gitview"
)

// The code of a project runs only behind a guard of the system (D-242): sandbox-exec on macOS, bubblewrap on Linux. It sees its copy,
// the programs of the developer, a cache of its own project and a folder of the run; the network is this computer alone for a run, with
// the fonts of Google beside it (webgate.go), and the outside alone for an installation. Without the guard nothing runs. Only the
// trusted programs of the kit itself (git, cp, lsof) start outside.
//
// What stays open, by decision: an installation can send away the sources of the copy, though none of its secret files; a run on
// macOS reaches any service of this computer that asks for no password on a port outside closedPorts; an installation on macOS
// reaches the network of the home; what a run copied from a secret file under another name is open to a later installation; a run
// of a JavaScript project on macOS asks the system about certificates, and what the system itself fetches for the answer is not in the hands of the guard; the size and the date of a file show at its exact path; /etc and the settings under the
// programs are read; the installation of a .NET project on macOS speaks with the daemon of the keychains, whose files stay closed; the server of a page listens where the project put it.

// guardVersion names what the guard and the cache give to a project. A copy prepared under another one is prepared once more.
const guardVersion = "guard-2"

// markName is the variable that marks every process of a job.
const markName = "BREANS_RUN"

const (
	probeLimit = 20 * time.Second
	// The answer of a probe holds for a while: a person who sets the guard right is not kept waiting.
	probeHolds, probeRefusalHolds = 10 * time.Minute, time.Minute
	// sweepLimit bounds the search for the processes that left the group of a command.
	sweepLimit = 5 * time.Second
	// runFolderAge is how old the folder of a run is when nobody can be using it.
	runFolderAge = 24 * time.Hour
	maxSecrets   = 4000
	maxWalked    = 1_000_000
)

// errUnguarded reports a command the system did not take behind the guard; it was not started.
var errUnguarded = errors.New("Запуск закрыт: на этом компьютере нечем отделить код проекта от файлов владельца. Проверь чтением и назови эту причину в результате") //nolint:staticcheck // the words are shown to an agent as they are

// access is what a command gets beyond the ordinary run.
type access struct {
	// out gives the network outside and takes this computer and the secret files of the copy away: an installation.
	out bool
	// fonts lets a run out to the fonts of Google: the build of an ordinary site of Next.js takes them from there.
	fonts bool
	// settings are files of the person the command finds in its home under the given names: the ones of the registry, for a manager
	// the project brings no code to.
	settings map[string]string
	// ownGit gives the command an empty repository of its own in place of the one of the copy.
	ownGit bool
	// certificates lets an installation on macOS ask the daemon of the keychains to read a certificate: .NET opens no connection without it.
	certificates bool
}

// cage is a prepared guard of one command.
type cage struct {
	// dial opens a connection to a port of the command. It is nil where the ports of the command are the ones of this computer.
	dial func(ctx context.Context, port int) (net.Conn, error)
	// closed lists the addresses the command asked the gate of the fonts for and did not get; nil without the gate.
	closed func() []string
	// clean takes the folder of the run away, after the command.
	clean func()
}

// fence is what the guard of the system is told.
type fence struct {
	self   string // the program of this computer, which starts the command inside
	run    string // the folder of the run: home, tmp and git in it
	folder string // the copy
	cache  string // "" for the probe
	reads  []string
	// hidden are paths of the copy that can neither be read nor written, fixed the ones that can only be read. A path may be missing.
	hidden, fixed []string
	out, fonts    bool
	certificates  bool
}

// jobRun is what the commands of one job share.
type jobRun struct {
	mark string
	left atomic.Bool // a process did not end
}

type jobKey struct{}

func withJob(ctx context.Context, mark string) (context.Context, *jobRun) {
	if mark == "" {
		mark = rand.Text()
	}
	job := &jobRun{mark: mark}
	return context.WithValue(ctx, jobKey{}, job), job
}

func jobOf(ctx context.Context) *jobRun {
	if job, ok := ctx.Value(jobKey{}).(*jobRun); ok {
		return job
	}
	_, job := withJob(ctx, "")
	return job
}

// guard puts the command behind the guard. The command it returns has its whole environment and nothing of the one of the kit. An error
// means the command must not run.
func (k *Kit) guard(ctx context.Context, folder string, c command, a access) (command, cage, error) {
	if k.guardCause(ctx) != "" {
		return command{}, cage{}, errUnguarded
	}
	self, err := k.self()
	if err != nil {
		return command{}, cage{}, errUnguarded
	}
	cache, err := k.cacheOf(folder)
	if err != nil {
		return command{}, cage{}, err
	}
	job := jobOf(ctx)
	run, clean, err := runFolder(job.mark)
	if err != nil {
		return command{}, cage{}, err
	}
	f := fence{self: self, run: run, folder: folder, cache: cache, reads: k.toolRoots(), out: a.out, fonts: a.fonts && k.Dial != nil, certificates: a.certificates}
	for _, name := range orchestration.WorkspaceProtectedNames() {
		if !strings.HasPrefix(name, ".git/") {
			f.fixed = append(f.fixed, filepath.Join(folder, name))
		}
	}
	f.hidden = append(f.hidden, filepath.Join(folder, ".breans"))
	for _, home := range k.homes() {
		f.hidden = append(f.hidden, filepath.Join(home, ".dotnet", "corefx")) // the keys of the certificates of the developer
	}
	for name, at := range a.settings {
		link := filepath.Join(run, "home", filepath.FromSlash(name))
		if errors.Join(os.MkdirAll(filepath.Dir(link), 0o700), os.Symlink(at, link)) != nil {
			clean()
			return command{}, cage{}, errors.New("настройки реестра пакетов не передались")
		}
		f.reads = append(f.reads, at)
	}
	if a.ownGit {
		repo := filepath.Join(run, "home", ".own.git")
		if _, err := k.git(ctx, run, "init", "--quiet", "--bare", repo); err != nil {
			clean()
			return command{}, cage{}, errors.New("отдельный репозиторий для сценариев пакетов не создался")
		}
		c.env = append(slices.Clone(c.env), "GIT_DIR="+repo)
	}
	// An installation does without git: a secret file somebody committed is in the history whatever its name is closed to.
	view, closed := gitview.View{}, gitview.NotWorktree
	if !a.out {
		view, closed = gitview.Build(folder, filepath.Join(run, "git"))
	}
	if closed == "" {
		f.fixed, f.reads = append(f.fixed, filepath.Join(folder, ".git")), append(f.reads, view.Reads...)
	} else {
		// Without a view the command does without git: the configuration of the repository may hold an address with a login.
		f.hidden = append(f.hidden, filepath.Join(folder, ".git"))
	}
	if a.out {
		secrets, err := secretsOf(folder)
		if err != nil {
			clean()
			return command{}, cage{}, err
		}
		f.hidden = append(f.hidden, secrets...)
	}
	c.env = slices.Concat(k.environment(f, c.dir, job.mark), view.Env, c.env)
	c, inner, err := k.wrap(f, c)
	if err != nil {
		clean()
		return command{}, cage{}, err
	}
	c.job = job
	return c, cage{dial: inner.dial, closed: inner.closed, clean: func() {
		if inner.clean != nil {
			inner.clean()
		}
		clean()
	}}, nil
}

// guardCause says why nothing can run behind the guard, one of the causes of package projectdeps, or "". It asks the guard itself: a
// small program inside tries what must fail.
func (k *Kit) guardCause(ctx context.Context) string {
	k.probe.Lock()
	defer k.probe.Unlock()
	if time.Now().Before(k.probeUntil) {
		return k.probeCause
	}
	if k.fence == "" {
		return noGuardCause
	}
	if st, err := os.Stat(k.fence); err != nil || !st.Mode().IsRegular() { //nolint:gosec // the program of the guard at its fixed place
		return noGuardCause
	}
	cause, holds := "", probeHolds
	if err := k.tryGuard(ctx); err != nil {
		cause, holds = projectdeps.CauseNoGuard, probeRefusalHolds
	}
	if ctx.Err() == nil {
		k.probeCause, k.probeUntil = cause, time.Now().Add(holds)
	}
	return cause
}

func (k *Kit) tryGuard(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, probeLimit)
	defer cancel()
	self, err := k.self()
	if err != nil {
		return err
	}
	job := &jobRun{mark: rand.Text()}
	run, clean, err := runFolder(job.mark)
	if err != nil {
		return err
	}
	defer clean()
	folder, beside := filepath.Join(run, "copy"), filepath.Join(run, "beside")
	if err := errors.Join(os.Mkdir(folder, 0o700), os.WriteFile(beside, []byte("beside"), 0o600)); err != nil {
		return err
	}
	log, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer func() { _ = log.Close() }()
	for _, question := range []string{probeRun, probeInstall} {
		f := fence{self: self, run: run, folder: folder, out: question == probeInstall}
		c, inner, err := k.wrap(f, command{argv: []string{self, "project", "inside", question, beside}, dir: folder, env: k.environment(f, folder, job.mark)})
		if err != nil {
			return err
		}
		c.job = job
		code, err := k.exec(ctx, c, log)
		if inner.clean != nil {
			inner.clean()
		}
		if err == nil && code != 0 {
			err = fmt.Errorf("the guard let through what it must not, or did not work (%s, %d)", question, code)
		}
		if err != nil {
			return err
		}
		if kept, err := os.ReadFile(beside); err != nil || string(kept) != "beside" { //nolint:gosec // the file this probe has just made
			return fmt.Errorf("a file beside the copy was written (%s)", question)
		}
	}
	return nil
}

// runFolder makes the folder of one run: its home, its temporary files and its view of git. Only home and tmp are written inside.
func runFolder(mark string) (run string, clean func(), err error) {
	run, err = os.MkdirTemp(runRoot, runPrefix+mark+"-")
	if err != nil {
		return "", nil, errors.New("временная папка запуска не создалась")
	}
	clean = func() { _ = removeAll(run) }
	if err := errors.Join(os.Mkdir(filepath.Join(run, "home"), 0o700), os.Mkdir(filepath.Join(run, "tmp"), 0o700)); err != nil {
		clean()
		return "", nil, errors.New("временная папка запуска не создалась")
	}
	return run, clean, nil
}

// The folder of a run is named by the mark of its job.
const runPrefix = "breans-run-"

var runFolderName = regexp.MustCompile("^" + runPrefix + `([A-Z0-9]+)-\d+$`)

// runFolders lists the folders of runs this person has, the ones of one job or, with an empty mark, all of them.
func runFolders(mark string) map[string]fs.FileInfo {
	out := map[string]fs.FileInfo{}
	entries, _ := os.ReadDir(runRoot)
	for _, e := range entries {
		name := runFolderName.FindStringSubmatch(e.Name())
		if len(name) == 0 || mark != "" && name[1] != mark {
			continue
		}
		at := filepath.Join(runRoot, e.Name())
		if info, err := os.Lstat(at); err == nil && info.IsDir() && ofThisPerson(info) {
			out[at] = info
		}
	}
	return out
}

// Sweep ends what a job whose own process is gone left behind: the processes that carry its mark and the folders of its runs. It is
// false while a process of it lives.
func Sweep(mark string) bool {
	if strings.TrimSpace(mark) == "" {
		return true
	}
	if !sweepProcesses(mark) {
		return false
	}
	for at := range runFolders(mark) {
		_ = removeAll(at)
	}
	return true
}

// Tidy takes away the folders of the runs that ended without a word, and the caches of the projects nobody has opened for long.
func (k *Kit) Tidy() {
	for at, info := range runFolders("") {
		if time.Since(info.ModTime()) > runFolderAge {
			_ = removeAll(at)
		}
	}
	k.trimCaches()
}

// removeAll removes a tree, the directories in it a program left without the right to write included.
func removeAll(top string) error {
	err := os.RemoveAll(top) //nolint:gosec // a folder of a run or a cache of this program
	if err == nil {
		return nil
	}
	_ = filepath.WalkDir(top, func(p string, d fs.DirEntry, _ error) error { //nolint:gosec // the same
		if d != nil && d.IsDir() {
			_ = os.Chmod(p, 0o700) //nolint:gosec // a directory that is being removed
		}
		return nil
	})
	return os.RemoveAll(top) //nolint:gosec // the same
}

// closedPorts are the ports of this computer a run does not reach: the databases, Docker and the servers of names. A test of a project
// must not empty the database of the person.
func closedPorts() []int {
	return []int{53, 1433, 2375, 2376, 3306, 5353, 5432, 6379, 9200, 11211, 27017}
}

// toolRoot is a place of developer tools in the home folder: only read, and only when it is there. bins are its folders of programs.
type toolRoot struct {
	at   string
	bins []string
}

func homeTools() []toolRoot {
	return []toolRoot{
		{".nvm/versions", nil}, // withProgramDirs chooses the version
		{".local/bin", []string{""}},
		// Beside these two uv keeps the passwords of its registries, beside the next ones poetry does.
		{".local/share/uv/python", nil},
		{".local/share/uv/tools", nil},
		{".local/share/pypoetry/venv", nil},
		{"Library/Application Support/pypoetry/venv", nil},
		{".local/share/pipx/venvs", nil},
		{".local/pipx/venvs", nil},
		{"Library/Application Support/pipx/venvs", nil},
		{".local/share/pnpm", []string{""}},
		{".local/share/mise", []string{"shims"}},
		{".pyenv", []string{"shims", "bin"}},
		{".rbenv", []string{"shims", "bin"}},
		{".rustup", nil},
		{".cargo/bin", []string{""}},
		{".dotnet", []string{""}},
		{".sdkman/candidates", nil},
		{".volta", []string{"bin"}},
		{".bun/bin", []string{""}},
		{".deno/bin", []string{""}},
		{"Library/Java/JavaVirtualMachines", nil},
		{"go/bin", []string{""}},
		{"Library/pnpm", []string{""}},
		{browsersDir, nil},
		{"Library/Application Support/Herd/bin", []string{""}},
	}
}

// browsersDir is where Playwright keeps the browsers of the person on macOS.
const browsersDir = "Library/Caches/ms-playwright"

// homes are the home folder of the environment and the one of the account; they are the same but for a test.
func (k *Kit) homes() []string {
	out := []string{lookEnv(k.Env, "HOME")}
	if u, err := user.Current(); err == nil && !slices.Contains(out, u.HomeDir) {
		out = append(out, u.HomeDir)
	}
	return slices.DeleteFunc(out, func(h string) bool { return !filepath.IsAbs(h) })
}

func (k *Kit) toolRoots() []string {
	var out []string
	for _, home := range k.homes() {
		for _, tool := range homeTools() {
			at := filepath.Join(home, filepath.FromSlash(tool.at))
			target, err := filepath.EvalSymlinks(at)
			if err != nil {
				continue
			}
			for _, p := range []string{at, target} {
				if !slices.Contains(out, p) && !slices.Contains(k.homes(), p) && p != "/" {
					out = append(out, p)
				}
			}
		}
	}
	return out
}

// environment is the whole environment of a command behind the guard; dir is where it runs.
func (k *Kit) environment(f fence, dir, mark string) []string {
	home, tmp := filepath.Join(f.run, "home"), filepath.Join(f.run, "tmp")
	env := []string{
		"SHELL=/bin/sh", "HOME=" + home, "TMPDIR=" + tmp, "XDG_CONFIG_HOME=" + filepath.Join(home, ".config"), "XDG_DATA_HOME=" + filepath.Join(home, ".local", "share"),
		"XDG_STATE_HOME=" + filepath.Join(home, ".local", "state"),
		"XDG_RUNTIME_DIR=" + tmp, // pnpm 12 keeps its locks here, and beside the folder of the run without it
		"GOPATH=" + filepath.Join(home, "go"),
		"GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0", "NEXT_TELEMETRY_DISABLED=1", markName + "=" + mark,
	}
	for _, kv := range k.Env {
		name, _, _ := strings.Cut(kv, "=")
		if slices.Contains([]string{"PATH", "LANG", "LANGUAGE", "TZ", "TERM", "USER", "LOGNAME"}, name) || strings.HasPrefix(name, "LC_") {
			env = append(env, kv)
		}
	}
	env = append(env, scriptEnv()...)
	env = append(env, developerEnv()...)
	for _, h := range k.homes() {
		if st, err := os.Stat(filepath.Join(h, browsersDir)); err == nil && st.IsDir() { //nolint:gosec // a fixed place in the home folder
			env = append(env, "PLAYWRIGHT_BROWSERS_PATH="+filepath.Join(h, browsersDir))
			break
		}
	}
	if key := laravelKey(dir); key != "" {
		env = append(env, key)
	}
	if f.cache == "" {
		return env
	}
	return append(env, k.toolEnv(f, home, tmp)...)
}

// laravelKey gives a Laravel project without an .env a key for one run: without any it opens no page.
func laravelKey(dir string) string {
	if _, err := os.Lstat(filepath.Join(dir, "artisan")); err != nil {
		return ""
	}
	if _, err := os.Lstat(filepath.Join(dir, ".env")); err == nil {
		return ""
	}
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	return "APP_KEY=base64:" + base64.StdEncoding.EncodeToString(key)
}

// secretsOf finds the secret files of the copy, by their names, and the repositories inside it, whose configuration may hold a login.
// The settings of npm of the project stay: its registry is named there. What an installation made is not looked at: it is full of
// keys of tests. An answer that is not whole is an error.
func secretsOf(folder string) ([]string, error) {
	var out []string
	walked := 0
	add := func(p string) {
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	err := filepath.WalkDir(folder, func(p string, d fs.DirEntry, err error) error {
		walked++
		if err != nil || walked > maxWalked || len(out) > maxSecrets {
			return errors.New("секретные файлы копии не удалось перечислить, поэтому установка с сетью закрыта")
		}
		name := d.Name()
		switch {
		case p == folder || p == filepath.Join(folder, ".git"):
		case name == ".git":
			add(p)
		case d.IsDir() && slices.Contains([]string{projectdeps.FolderName, projectdeps.VenvName, projectdeps.VendorName}, name):
			return fs.SkipDir
		case secretName(name):
			add(p)
			if target, err := filepath.EvalSymlinks(p); err == nil && target != p && strings.HasPrefix(target, folder+string(filepath.Separator)) {
				add(target)
			}
		default:
			return nil
		}
		if d.IsDir() && p != folder {
			return fs.SkipDir
		}
		return nil
	})
	return out, err
}

func secretName(name string) bool {
	name = strings.ToLower(name)
	if name == ".npmrc" {
		return false
	}
	return strings.HasPrefix(name, ".env") || slices.Contains([]string{".ssh", ".gnupg", ".aws", ".kube", ".docker", ".git-credentials"}, name) ||
		slices.ContainsFunc(orchestration.WorkspaceSecretGlobs(), func(glob string) bool {
			ok, _ := path.Match(strings.TrimPrefix(glob, "**/"), name)
			return ok
		})
}

// program finds a program on the PATH of the commands. A name of macOS that only offers to install the developer tools is none.
func (k *Kit) program(name string) (string, bool) {
	for _, dir := range filepath.SplitList(lookEnv(k.Env, "PATH")) {
		p := filepath.Join(dir, name)
		if st, err := os.Stat(p); filepath.IsAbs(dir) && err == nil && st.Mode().IsRegular() && st.Mode().Perm()&0o111 != 0 && !onlyOffers(p) {
			return p, true
		}
	}
	return "", false
}

func realSelf() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(exe)
}

// noGuardCause is why nothing runs on a computer without the program of the guard.
var noGuardCause = map[bool]string{true: projectdeps.CauseNoBubblewrap, false: projectdeps.CauseNoGuard}[runtime.GOOS == "linux"] //nolint:gochecknoglobals // a constant of the system
