package projectkit

import (
	"context"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/projectdeps"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/roletoolexec"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/projectjobs"
)

// TestLookProcess is the work core or the process of a job in the test below; it does nothing in an ordinary run.
func TestLookProcess(t *testing.T) {
	top, id := os.Getenv("PROJECTKIT_TOP"), os.Getenv("PROJECTKIT_JOB")
	if top == "" {
		return
	}
	store, err := projectjobs.OpenStore(filepath.Join(top, "jobs"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if id == "" {
		(&projectjobs.Supervisor{
			Store: store, Logger: slog.New(slog.DiscardHandler), AwaitExit: roletoolexec.WaitExited, Sweep: Sweep,
			Command: func(id int) *exec.Cmd {
				cmd := exec.Command(os.Args[0], "-test.run=^TestLookProcess$")
				cmd.Env = append(os.Environ(), "PROJECTKIT_JOB="+strconv.Itoa(id))
				return cmd
			},
		}).Run(context.Background())
		return
	}
	syscall.CloseOnExec(3)
	n, _ := strconv.Atoi(id)
	kit := newKit([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + top}, top, func(ctx context.Context, _ PageRequest) (projectjobs.PageSeen, error) {
		_ = os.WriteFile(filepath.Join(top, "looking"), []byte(strconv.Itoa(os.Getpid())), 0o600)
		<-ctx.Done()
		return projectjobs.PageSeen{}, ctx.Err()
	})
	if err := projectjobs.RunJob(context.Background(), store, kit, n, os.NewFile(3, "core")); err != nil {
		t.Fatal(err)
	}
}

// serverProject is a folder whose script "dev" serves a page, does not end when it is asked to and writes its number down.
func serverProject(t *testing.T) (top, folder string) {
	t.Helper()
	for _, name := range []string{"npm", "node"} {
		if _, err := exec.LookPath(name); err != nil {
			t.Skipf("no %s on this computer", name)
		}
	}
	needsGuard(t, newKit([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}, t.TempDir(), nil))
	top, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	folder = filepath.Join(top, "shop")
	(&project{t: t}).write(folder, map[string]string{
		"package.json": `{"name":"shop","scripts":{"dev":"node server.js","flood":"node flood.js"}}`,
		"server.js": `process.on("SIGTERM",()=>{});const s=require("http").createServer((q,r)=>{r.setHeader("content-type","text/html");r.end("shop")});
s.listen(process.env.PORT,"127.0.0.1",()=>require("fs").writeFileSync("server",String(process.pid)))`,
		"flood.js": `require("fs").ftruncateSync(1, 300*1024*1024);setInterval(()=>{},1000)`,
	})
	return top, folder
}

// The server of a look ends with the process of its job and with the work core, when either is killed and cleans up nothing.
func TestTheServerDiesWithAKilledJobAndAKilledCore(t *testing.T) {
	for _, killed := range []string{"job", "core"} {
		t.Run(killed, func(t *testing.T) {
			top, folder := serverProject(t)
			core := exec.Command(os.Args[0], "-test.run=^TestLookProcess$")
			core.Env = append(os.Environ(), "PROJECTKIT_TOP="+top)
			if err := core.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = core.Process.Kill(); _ = core.Wait() }()
			store, err := projectjobs.OpenStore(filepath.Join(top, "jobs"), nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := (&projectjobs.Service{Store: store}).Submit(t.Context(), projectjobs.Request{Kind: projectjobs.KindLook, Work: "w1", Folder: folder, Script: "dev", Page: &projectjobs.Page{}}); err != nil {
				t.Fatal(err)
			}
			number := func(at string) (pid int) {
				eventually(t, at+" is there", func() bool {
					raw, _ := os.ReadFile(at)
					pid, _ = strconv.Atoi(string(raw))
					return pid > 0
				})
				return pid
			}
			job, server := number(filepath.Join(top, "looking")), number(filepath.Join(folder, "server"))
			victim := job
			if killed == "core" {
				victim = core.Process.Pid
			}
			if err := syscall.Kill(victim, syscall.SIGKILL); err != nil {
				t.Fatal(err)
			}
			eventually(t, "the server is gone", func() bool { return syscall.Kill(server, 0) != nil })
			// The next core takes the folder of the run away by the mark the store keeps.
			left, err := store.Get(1)
			if err != nil || left.State.Mark == "" || !Sweep(left.State.Mark) || len(runFolders(left.State.Mark)) != 0 {
				t.Fatalf("%+v %v", left.State, err)
			}
		})
	}
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for until := time.Now().Add(30 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(until) {
			t.Fatalf("not so: %s", what)
		}
	}
}

// A server that floods its log is stopped as a run is.
func TestALookStopsAServerThatFloodsItsLog(t *testing.T) {
	top, folder := serverProject(t)
	kit := newKit([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + top}, top, func(context.Context, PageRequest) (projectjobs.PageSeen, error) {
		t.Error("a page was opened")
		return projectjobs.PageSeen{}, nil
	})
	out := kit.Do(t.Context(), projectjobs.Request{Kind: projectjobs.KindLook, Folder: folder, Script: "flood", Page: &projectjobs.Page{}}, projectjobs.Files{Log: filepath.Join(top, "log"), Shot: filepath.Join(top, "shot")})
	if out.Reason != projectjobs.ReasonBroken || out.Detail != errLogFull.Error() {
		t.Fatalf("%+v", out)
	}
}

// A named pipe in the place of a file of the project holds neither the check before a turn nor the clean-up, and has a cause.
func TestNoMetadataIsWaitedFor(t *testing.T) {
	p := newProject(t)
	p.do(projectjobs.Request{Kind: projectjobs.KindPrepare, Folder: p.a})
	pipe := func(name string) {
		t.Helper()
		if err := os.Remove(name); err != nil {
			t.Fatal(err)
		}
		if err := syscall.Mkfifo(name, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	quick := func(do func()) {
		t.Helper()
		done := make(chan struct{})
		go func() { do(); close(done) }()
		select {
		case <-done:
		case <-time.After(20 * time.Second):
			t.Fatal("it waits for a writer")
		}
	}
	ignore := filepath.Join(p.a, "node_modules", ".gitignore")
	pipe(ignore)
	quick(func() { projectdeps.Shield(p.a) })
	if st, err := os.Lstat(ignore); err != nil || !st.Mode().IsRegular() || p.read(ignore) != "*\n" {
		t.Fatalf("the shield is not back: %v %v", st, err)
	}
	refused := func(what string) {
		t.Helper()
		quick(func() {
			if st, err := p.kit.Check(context.Background(), p.a); err == nil || st.Need || st.Cause != projectdeps.CauseFailed {
				t.Errorf("%s: %+v %v", what, st, err)
			}
		})
	}
	pipe(filepath.Join(p.a, "package-lock.json"))
	refused("the lock file")
	admin := strings.TrimPrefix(strings.TrimSpace(p.read(filepath.Join(p.a, ".git"))), "gitdir: ")
	pipe(filepath.Join(admin, projectdeps.File))
	refused("the record")
}
