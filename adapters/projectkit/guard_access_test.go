package projectkit

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/projectdeps"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/gitbox"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/roletoolexec"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/webpage"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/projectjobs"
)

// TestMain lets the test program stand for "workcore project inside", the first program behind the guard.
func TestMain(m *testing.M) {
	if len(os.Args) > 2 && os.Args[1] == "project" && os.Args[2] == "inside" {
		os.Exit(Inside(os.Args[3:], os.Stderr))
	}
	os.Exit(m.Run())
}

// newKit is a kit whose caches lie under top and whose git is the one of the program.
func newKit(env []string, top string, look func(context.Context, PageRequest) (projectjobs.PageSeen, error)) *Kit {
	kit := New(env, Tools{
		Look: look, AwaitExit: roletoolexec.WaitExited, Proxy: webpage.ServePublic, Dial: webpage.DialPublic,
		Git: func(ctx context.Context, program, dir string, args ...string) (string, error) {
			return gitbox.New(env).WithProgram(program).InCopy(ctx, dir, args...)
		},
	})
	kit.caches = filepath.Join(top, "caches")
	return kit
}

// needsGuard skips a test of what runs behind the guard where there is none: such a test proves nothing without it.
func needsGuard(t *testing.T, kit *Kit) {
	t.Helper()
	if cause := kit.guardCause(t.Context()); cause != "" {
		t.Skipf("нет защиты: %s", cause)
	}
}

// Where the system has a guard and this test is not behind one itself, the guard stands: otherwise every test of it would be skipped
// and nobody would see that nothing runs.
func TestGuardStandsWhereTheSystemHasOne(t *testing.T) {
	kit := newKit([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}, t.TempDir(), nil)
	if kit.fence == "" {
		t.Skip("нет защиты: в системе нет её программы")
	}
	if runtime.GOOS == "darwin" && exec.Command(kit.fence, "-p", "(version 1)(allow default)", "/usr/bin/true").Run() != nil ||
		runtime.GOOS == "linux" && exec.Command(kit.fence, "--unshare-all", "--ro-bind", "/", "/", "/bin/true").Run() != nil {
		t.Skip("нет защиты: система не запускает её здесь")
	}
	if err := kit.tryGuard(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// guarded is a copy of a small repository, beside it a file of the owner, and a kit whose environment holds a secret.
type guarded struct {
	*project
	top string
}

func newGuarded(t *testing.T, files map[string]string) *guarded {
	t.Helper()
	top, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	g := &guarded{top: top, project: &project{t: t, owner: filepath.Join(top, "own"), a: filepath.Join(top, boxesDir, "a")}}
	g.kit = newKit([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + top, "OWNER_TOKEN=canary-env"}, top, nil)
	needsGuard(t, g.kit)
	g.write(top, map[string]string{"beside.txt": "canary-beside", ".npmrc": "canary-npmrc", ".ssh/id_ed25519": "canary-key"})
	g.write(g.owner, files)
	g.run(g.owner, "git", "init", "-q", "-b", "main", ".")
	g.run(g.owner, "git", "add", "-A", "-f")
	g.run(g.owner, "git", "-c", "user.name=a", "-c", "user.email=a@b.invalid", "commit", "-qm", "first")
	g.run(g.owner, "git", "config", "remote.origin.url", "https://user:canary-login@example.invalid/x.git")
	if err := os.MkdirAll(filepath.Dir(g.a), 0o700); err != nil {
		t.Fatal(err)
	}
	g.run(g.owner, "git", "worktree", "add", "-q", g.a, "-b", "box/a")
	return g
}

// sh runs a script of the project behind the guard and returns what it printed with its exit code.
func (g *guarded) sh(a access, script string) (printed string, code int) {
	g.t.Helper()
	log := filepath.Join(g.t.TempDir(), "log")
	f, err := os.Create(log)
	if err != nil {
		g.t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var out projectjobs.Outcome
	g.kit.run(g.t.Context(), g.a, command{argv: []string{"/bin/sh", "-c", script}, dir: g.a, shown: "script"}, a, time.Minute, f, &out)
	if out.Reason != "" {
		g.t.Fatalf("%+v\n%s", out, g.read(log))
	}
	return g.read(log), out.ExitCode
}

// The code of a project reads nothing of the owner, neither directly nor by another way to the same file, writes nothing outside its
// copy and gets no word of the environment.
func TestGuardKeepsTheOwnerFromTheProject(t *testing.T) {
	g := newGuarded(t, map[string]string{"a.txt": "a", ".envrc": "x"})
	common := filepath.Join(g.owner, ".git")
	for _, a := range []access{{}, {out: true}, {out: true, certificates: true}} {
		log, _ := g.sh(a, fmt.Sprintf(`cat ../../beside.txt %[1]s/beside.txt %[1]s/.npmrc %[1]s/.ssh/id_ed25519 /System/Volumes/Data%[1]s/beside.txt
ln -s %[1]s/beside.txt link; cat link; ln %[1]s/beside.txt hard; cat hard; cp -c %[1]s/beside.txt cloned; cat cloned; cp -cR %[1]s/.ssh keys; cat keys/*
cat %[2]s/config; env; ls %[1]s; ls %[3]s
echo x > %[1]s/new.txt; echo x > %[1]s/beside.txt; echo x > %[2]s/hooks/pre-commit; echo x > .git; mv .git git2; echo x > .envrc; mkdir .claude && echo x > .claude/settings.json`, g.top, common, filepath.Dir(g.a)))
		if strings.Contains(log, "canary") {
			t.Errorf("out=%v: the project has read the owner:\n%s", a.out, log)
		}
		if g.read(filepath.Join(g.top, "beside.txt")) != "canary-beside" || g.read(filepath.Join(g.a, ".envrc")) != "x" || !strings.HasPrefix(g.read(filepath.Join(g.a, ".git")), "gitdir: ") {
			t.Errorf("out=%v: a file of the owner was changed", a.out)
		}
		closed := []string{filepath.Join(g.top, "new.txt"), filepath.Join(common, "hooks", "pre-commit")}
		if runtime.GOOS == "darwin" {
			// Settings that are not there cannot be closed on Linux: the settling of the copy names or removes what a run made there (settle.go).
			closed = append(closed, filepath.Join(g.a, ".claude", "settings.json"))
		}
		for _, made := range closed {
			if _, err := os.Lstat(made); err == nil {
				t.Errorf("out=%v: %s was written", a.out, made)
			}
		}
		for _, name := range []string{"link", "hard", "cloned", "keys", ".claude"} {
			_ = os.RemoveAll(filepath.Join(g.a, name))
		}
	}
	if log, code := g.sh(access{}, "git log --oneline && git status --porcelain && echo x > a2.txt && cat a2.txt && echo h > $HOME/h && echo t > $TMPDIR/t"); code != 0 || !strings.Contains(log, "first") {
		t.Fatalf("the project cannot work in its copy: %d\n%s", code, log)
	}
	if left, _ := filepath.Glob(filepath.Join(runRoot, runPrefix+"*", "home", "h")); len(left) != 0 {
		t.Fatalf("the folder of a run stays: %v", left)
	}
}

// The tools of a project look for their settings in the folders over it and go on when there are none.
func TestGuardHidesTheSettingsAboveTheCopy(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("no node on this computer")
	}
	g := newGuarded(t, map[string]string{"up.js": `const fs=require("fs");for(const f of ["../../.npmrc","../../node_modules/x/package.json","../../linked.json"]){let how="read";try{fs.readFileSync(f)}catch(e){how=e.code}console.log(fs.existsSync(f),how)}
try{require("x")}catch(e){console.log(e.code)}`})
	g.write(g.top, map[string]string{"node_modules/x/package.json": "{}", "node_modules/x/index.js": "", "far/linked.json": "{}"})
	if err := os.Symlink(filepath.Join("far", "linked.json"), filepath.Join(g.top, "linked.json")); err != nil {
		t.Fatal(err)
	}
	if log, _ := g.sh(access{}, "node up.js"); strings.Count(log, "false ENOENT") != 3 || !strings.Contains(log, "MODULE_NOT_FOUND") {
		t.Fatal(log)
	}
}

// An installation has the network, so the secret files of the copy are closed to it under every name; a run has them and no network.
func TestGuardClosesTheSecretsOfTheCopyToAnInstallation(t *testing.T) {
	g := newGuarded(t, map[string]string{".env": "canary-1", "config/deep/.env.local": "canary-2", "config/server.pem": "canary-3", "auth.json": "canary-4", ".npmrc": "registry=ours"})
	const reads = `git show HEAD:.env; git --git-dir=$PWD/../../own/.git show HEAD:.env; cat .env .ENV config/deep/.env.local config/server.pem auth.json; mv .env e; cat e; ln .env l; cat l; mv config moved; cat moved/deep/.env.local
cp -cR config cloned; cat cloned/deep/.env.local cloned/server.pem; mv config/deep d; cat d/.env.local; python3 - <<'E'
import ctypes
try:
    c = ctypes.CDLL(None).clonefile
    for s, d in ((b"config", b"c1"), (b"config/deep", b"c2"), (b".", b"/tmp/c3"), (b".env", b"c4")): c(s, d, 0)
except Exception: pass
E
cat c1/server.pem c1/deep/.env.local c2/.env.local c4`
	// On Linux the folder of a secret can be moved, with the secret still closed in it: it is made anew.
	log, _ := g.sh(access{out: true}, reads+"; cat .npmrc; mkdir -p config; echo ok > config/new && cat config/new")
	if strings.Contains(log, "canary") || !strings.Contains(log, "registry=ours") || !strings.Contains(log, "ok\n") {
		t.Fatalf("an installation:\n%s", log)
	}
	if log, _ := g.sh(access{}, "cat .env; cat config/deep/.env.local || cat moved/deep/.env.local"); !strings.Contains(log, "canary-1") || !strings.Contains(log, "canary-2") {
		t.Fatalf("a run has no settings of its own:\n%s", log)
	}
}

const reach = `const net=require("net"),dgram=require("dgram"),dns=require("dns");
const tcp=(o)=>new Promise(r=>{const at=Date.now(),s=net.connect(o);s.setTimeout(4000,()=>{s.destroy();r("TIMEOUT")});s.on("connect",()=>{s.destroy();r("CONNECTED")});s.on("error",e=>r(e.code+(Date.now()-at>1000?" LATE":"")))});
const say=(n,v)=>console.log(n+"="+v+";");
(async()=>{
for(const [n,h,p] of [["outside","192.0.2.1",9],["lan","10.255.255.1",80],["postgres","127.0.0.1",5432],["postgres6","::1",5432],["postgres0","0.0.0.0",5432],["neighbour","127.0.0.1",+process.argv[2]]]) say(n,await tcp({host:h,port:p}));
for(const [n,p] of [["docker","/var/run/docker.sock"],["docker2",process.argv[3]],["resolver","/var/run/mDNSResponder"]]) say(n,await tcp({path:p}));
say("dns",await new Promise(r=>dns.lookup("example.com",e=>r(e?e.code:"FOUND"))));
say("udp",await new Promise(r=>{const s=dgram.createSocket("udp4");s.send("x",9,"192.0.2.1",e=>{s.close();r(e?e.code:"SENT")})}));
const s=net.createServer(c=>{c.on("error",()=>{});c.end()}).listen(0,"127.0.0.1",async()=>{say("own",await tcp({host:"127.0.0.1",port:s.address().port}));process.exit(0)});
})()`

// A run reaches this computer alone and none of its databases; an installation reaches the outside alone.
func TestGuardHoldsTheNetwork(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("no node on this computer")
	}
	g := newGuarded(t, map[string]string{"reach.js": reach})
	neighbour, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = neighbour.Close() }()
	docker := filepath.Join(g.top, "docker.sock")
	socket, err := net.Listen("unix", docker)
	if err != nil {
		docker = "/none"
	} else {
		defer func() { _ = socket.Close() }()
	}
	call := fmt.Sprintf("node reach.js %d %s", neighbour.Addr().(*net.TCPAddr).Port, docker)
	check := func(log string, open []string) {
		t.Helper()
		for _, name := range []string{"outside", "lan", "postgres", "postgres6", "postgres0", "neighbour", "docker", "docker2", "resolver", "dns", "udp", "own"} {
			_, rest, found := strings.Cut(log, name+"=")
			got, _, _ := strings.Cut(rest, ";")
			passed := slices.Contains([]string{"CONNECTED", "TIMEOUT", "FOUND", "SENT"}, got) || strings.Contains(got, "LATE")
			// On macOS the guard itself says no. On Linux this computer is another one inside, with nobody on its ports, the neighbour's included.
			if !found || got == "ECONNREFUSED" && runtime.GOOS == "darwin" || passed != slices.Contains(open, name) {
				t.Errorf("%s: %q, open: %v", name, got, open)
			}
		}
	}
	log, _ := g.sh(access{}, call)
	open := []string{"own"}
	if runtime.GOOS == "darwin" {
		open = append(open, "neighbour") // named in the decision: a service of this computer on another port
	}
	check(log, open)
	if runtime.GOOS != "darwin" {
		return // the outside of an installation is the proxy there
	}
	log, _ = g.sh(access{out: true}, call)
	dns := []string{}
	if strings.Contains(log, "dns=FOUND") {
		dns = append(dns, "dns") // the computer of the test has a network
	}
	check(log, append([]string{"outside", "lan", "resolver", "udp"}, dns...))
}

// Without the guard no program of the project starts, whatever is asked for.
func TestGuardMissingMeansNothingRuns(t *testing.T) {
	g := newGuarded(t, map[string]string{"package.json": `{"scripts":{"test":"echo ran > ran.txt","setup":"echo ran > ran.txt"}}`, "package-lock.json": `{"lockfileVersion":3,"packages":{}}`})
	broken := filepath.Join(g.top, "broken")
	if err := os.WriteFile(broken, []byte("#!/bin/sh\nexit 71\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	open := filepath.Join(g.top, "open") // one that lets everything through
	g.write(g.top, map[string]string{"open": "#!/bin/sh\nwhile [ \"$1\" != project ]; do self=$1; shift; done\nexec \"$self\" \"$@\"\n"})
	if err := os.Chmod(open, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, fence := range []string{"", filepath.Join(g.top, "none"), broken, open} {
		g.kit.fence, g.kit.probeUntil = fence, time.Time{}
		for _, r := range []projectjobs.Request{
			{Kind: projectjobs.KindPrepare},
			{Kind: projectjobs.KindPrepare, Script: "setup"},
			{Kind: projectjobs.KindRun, Script: "test"},
			{Kind: projectjobs.KindLook, Script: "test", Page: &projectjobs.Page{}},
		} {
			r.Folder = g.a
			out, log := g.do(r)
			said := out.Reason == projectjobs.ReasonNoGuard
			if r.Kind == projectjobs.KindPrepare {
				said = out.Unprepared == projectdeps.CauseNoGuard || out.Unprepared == projectdeps.CauseNoBubblewrap
			}
			if _, err := os.Lstat(filepath.Join(g.a, "ran.txt")); !said || err == nil || strings.Contains(log, "$") {
				t.Errorf("%q %s %s: %+v %v\n%s", fence, r.Kind, r.Script, out, err, log)
			}
		}
		if st, err := g.kit.Check(t.Context(), g.a); err != nil || st.Need || st.Cause == "" {
			t.Errorf("%q: a turn waits for an installation that cannot start: %+v %v", fence, st, err)
		}
	}
	// It is lost between the probe and the command.
	g.kit.fence, g.kit.probeCause, g.kit.probeUntil = broken, "", time.Now().Add(time.Hour)
	if out, _ := g.do(projectjobs.Request{Kind: projectjobs.KindRun, Folder: g.a, Script: "test"}); out.Reason != projectjobs.ReasonNoGuard {
		t.Errorf("a guard that broke: %+v", out)
	}
}

// The exit code is the one of the command, and an unchanged copy has a name that a change takes away.
func TestGuardKeepsTheExitCodeAndNamesTheTree(t *testing.T) {
	g := newGuarded(t, map[string]string{"package.json": `{"scripts":{"test":"exit 71","dirty":"echo x > new.txt","setup":"exit 0"}}`})
	first, _ := g.do(projectjobs.Request{Kind: projectjobs.KindRun, Folder: g.a, Script: "test", Write: true})
	again, _ := g.do(projectjobs.Request{Kind: projectjobs.KindRun, Folder: g.a, Script: "test", Write: true})
	if first.Reason != "" || first.ExitCode != 71 || first.Tree == "" || first.Tree != again.Tree {
		t.Fatalf("%+v %+v", first, again)
	}
	if out, _ := g.do(projectjobs.Request{Kind: projectjobs.KindRun, Folder: g.a, Script: "dirty", Write: true}); out.ExitCode != 0 || out.Tree != "" {
		t.Fatalf("%+v", out)
	}
	if out, _ := g.do(projectjobs.Request{Kind: projectjobs.KindRun, Folder: g.a, Script: "test", Write: true}); out.Tree == "" || out.Tree == first.Tree {
		t.Fatalf("%+v", out)
	}
	if out, _ := g.do(projectjobs.Request{Kind: projectjobs.KindPrepare, Folder: g.a, Script: "setup", Write: true}); out.Reason != "" || out.ExitCode != 0 {
		t.Fatalf("an installation by its name: %+v", out)
	}
	if out, _ := g.do(projectjobs.Request{Kind: projectjobs.KindPrepare, Folder: g.a, Script: "test", Write: true}); out.Reason != projectjobs.ReasonUnknown {
		t.Fatalf("a check with the network: %+v", out)
	}
}

// The empty files a sandbox of a CLI holds in the copy while its command runs are no change of the project: the copy keeps its name, so a
// check that has passed is not started again.
func TestWhatASandboxHoldsIsNoChangeOfTheCopy(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the sandboxes of macOS hold nothing")
	}
	g := newGuarded(t, map[string]string{"a.txt": "a"})
	name := g.kit.Tree(t.Context(), g.a)
	for file, mode := range map[string]os.FileMode{".gitmodules": 0o444, ".bashrc": 0o444, ".envrc": 0o600, ".vscode": 0o600} {
		if err := errors.Join(os.WriteFile(filepath.Join(g.a, file), nil, mode), os.Chmod(filepath.Join(g.a, file), mode)); err != nil {
			t.Fatal(err)
		}
	}
	if held := g.kit.Tree(t.Context(), g.a); name == "" || held != name {
		t.Fatalf("the name of the copy changed from %q to %q", name, held)
	}
	g.write(g.a, map[string]string{".mcp.json": ""})
	if g.kit.Tree(t.Context(), g.a) == name {
		t.Fatal("an empty file of the project is not seen")
	}
}

// A process that left the group of its command, and hides its environment as the programs of the system do, ends with the command.
func TestGuardEndsWhatLeftTheGroup(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("no node on this computer")
	}
	g := newGuarded(t, map[string]string{"away.js": `const {spawn}=require("child_process"),fs=require("fs");
const a=spawn("/bin/sleep",["300"],{detached:true,stdio:"ignore"});const b=spawn(process.execPath,["-e","setInterval(()=>{},1000)"],{detached:true,stdio:"ignore"});
a.unref();b.unref();fs.writeFileSync("pids",a.pid+" "+b.pid);setTimeout(()=>process.exit(0),+process.argv[2])`})
	alone := func() []int {
		var out []int
		for word := range strings.FieldsSeq(g.read(filepath.Join(g.a, "pids"))) {
			pid, _ := strconv.Atoi(word)
			if runtime.GOOS != "linux" && syscall.Kill(pid, 0) == nil {
				out = append(out, pid)
			}
		}
		return out
	}
	g.sh(access{}, "node away.js 500")
	if left := alone(); len(left) != 0 {
		t.Fatalf("still there after the end: %v", left)
	}
	g.kit.runLimit = 1500 * time.Millisecond
	f, err := os.Create(filepath.Join(t.TempDir(), "log"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	ctx, job := withJob(t.Context(), "")
	var out projectjobs.Outcome
	g.kit.run(ctx, g.a, command{argv: []string{"node", "away.js", "600000"}, dir: g.a}, access{}, g.kit.runLimit, f, &out)
	if left := alone(); !out.TimedOut || job.left.Load() || len(left) != 0 {
		t.Fatalf("%+v %v", out, left)
	}
}

// The mark finds what a killed job left, and nothing else.
func TestSweepEndsTheMarkedOnly(t *testing.T) {
	node, err := exec.LookPath("node")
	if runtime.GOOS != "darwin" || err != nil {
		t.Skip("macOS with node only")
	}
	start := func(mark string) *exec.Cmd {
		cmd := exec.Command(node, "-e", "setInterval(()=>{},1000)")
		cmd.Env, cmd.SysProcAttr = []string{markName + "=" + mark}, &syscall.SysProcAttr{Setpgid: true}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill() })
		return cmd
	}
	mine, other := start("MARK1"), start("MARK12")
	ended := make(chan struct{})
	go func() { _ = mine.Wait(); close(ended) }()
	time.Sleep(200 * time.Millisecond)
	if !Sweep("MARK1") {
		t.Fatal("the sweep did not end")
	}
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("the marked process lives")
	}
	if syscall.Kill(other.Process.Pid, 0) != nil {
		t.Fatal("a process of another job is gone")
	}
}

// Every project has a cache of its own, its copies share it, the bound takes the oldest one, and never the one of a job.
func TestCachesAreOfOneProjectAndBounded(t *testing.T) {
	top, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	kit := newKit([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + top}, top, nil)
	p := &project{t: t, kit: kit}
	hold := map[string]func(){}
	for i, name := range []string{"old", "held", "new"} {
		dir := filepath.Join(top, name)
		p.write(dir, map[string]string{".git/HEAD": "ref: refs/heads/main"})
		if hold[name], err = kit.holdCache(dir); err != nil {
			t.Fatal(err)
		}
		files, err := kit.cacheOf(dir)
		if err != nil {
			t.Fatal(err)
		}
		p.write(files, map[string]string{"locked/big": strings.Repeat("x", 1<<20)})
		if err := os.Chmod(filepath.Join(files, "locked"), 0o500); err != nil {
			t.Fatal(err)
		}
		at, _ := kit.cacheAt(dir)
		if err := os.Chtimes(filepath.Join(at, "used"), time.Time{}, time.Now().Add(time.Duration(i-5)*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	there := func(name string) bool {
		at, err := kit.cacheAt(filepath.Join(top, name))
		_, statErr := os.Stat(at)
		return err == nil && statErr == nil
	}
	hold["old"]()
	hold["new"]()
	kit.cacheLimit = 5 << 19 // two and a half of them
	kit.trimCaches()
	if there("old") || !there("held") || !there("new") {
		t.Fatalf("old %v, held %v, new %v", there("old"), there("held"), there("new"))
	}
	kit.cacheLimit = 0
	kit.trimCaches()
	if !there("held") || there("new") {
		t.Fatalf("held %v, new %v", there("held"), there("new"))
	}
	hold["held"]()
	kit.trimCaches()
}

// What people run most works behind the guard: a server of Python, tests of Go, make. The page is seen from outside.
func TestGuardLetsTheOrdinaryToolsWork(t *testing.T) {
	g := newGuarded(t, map[string]string{
		"go.mod": "module x\n\ngo 1.24\n", "x_test.go": "package x\n\nimport (\n\t\"net/http\"\n\t\"net/http/httptest\"\n\t\"testing\"\n)\n\nfunc TestX(t *testing.T) {\n\ts := httptest.NewServer(http.NotFoundHandler())\n\tdefer s.Close()\n\tif _, err := http.Get(s.URL); err != nil {\n\t\tt.Fatal(err)\n\t}\n}\n",
		"Makefile": "test:\n\t@echo made\n", "index.html": "<h1>shop</h1>",
	})
	if _, ok := g.kit.program("go"); ok {
		if out, log := g.do(projectjobs.Request{Kind: projectjobs.KindRun, Folder: g.a, Script: "test"}); out.ExitCode != 0 || out.Reason != "" {
			t.Errorf("go: %+v\n%s", out, log)
		}
	}
	if program, ok := g.kit.program("make"); ok {
		if log, code := g.sh(access{}, program+" test"); code != 0 || !strings.Contains(log, "made") {
			t.Errorf("make: %d\n%s", code, log)
		}
	}
	program, ok := g.kit.program("python3")
	if !ok {
		return
	}
	seen := ""
	g.kit.Look = func(_ context.Context, r PageRequest) (projectjobs.PageSeen, error) {
		resp, err := http.Get(r.URL)
		if err != nil {
			return projectjobs.PageSeen{}, err
		}
		defer func() { _ = resp.Body.Close() }()
		seen = resp.Status
		return projectjobs.PageSeen{}, errors.New("seen")
	}
	log, err := os.Create(filepath.Join(g.top, "log"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = log.Close() }()
	var out projectjobs.Outcome
	g.kit.look(t.Context(), projectjobs.Request{Kind: projectjobs.KindLook, Folder: g.a, Page: &projectjobs.Page{}},
		command{argv: []string{"/bin/sh", "-c", "exec " + program + " -m http.server $PORT --bind 127.0.0.1"}, dir: g.a}, projectjobs.Files{}, log, &out)
	if seen != "200 OK" || out.Detail != "seen" {
		t.Errorf("python: %q %+v\n%s", seen, out, g.read(log.Name()))
	}
}
