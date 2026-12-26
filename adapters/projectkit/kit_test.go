package projectkit

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/projectdeps"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/gitbox"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/projectjobs"
)

// project is a repository of an owner with a page, two workspaces and a package whose installation script sets up git, and two
// copies of it made for one work. Everything it installs lies in the repository, so no test needs a network.
type project struct {
	t           *testing.T
	kit         *Kit
	owner, a, b string
	marks       string // a file in the packages of copy a the scripts write their names to
	config      string // the git configuration of the owner before anything ran
}

func newProject(t *testing.T) *project {
	t.Helper()
	for _, name := range []string{"git", "npm", "node"} {
		if _, err := exec.LookPath(name); err != nil {
			t.Skipf("no %s on this computer", name)
		}
	}
	top, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p := &project{t: t, owner: filepath.Join(top, "shop"), a: filepath.Join(top, boxesDir, "a"), b: filepath.Join(top, boxesDir, "b"), marks: filepath.Join(top, boxesDir, "a", "node_modules", ".marks")}
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + top, "npm_config_cache=" + filepath.Join(top, "cache"), "npm_config_offline=true"}
	p.kit = newKit(env, top, nil)
	needsGuard(t, p.kit)
	mark := func(name string) string { return "echo " + name + " >> $INIT_CWD/node_modules/.marks" }
	p.write(filepath.Join(top, "setup-git"), map[string]string{"package.json": `{"name":"setup-git","version":"1.0.0","scripts":{"postinstall":"node install.js"}}`, "install.js": `
const {execSync} = require("child_process"), fs = require("fs"), path = require("path");
fs.appendFileSync(path.join(process.env.INIT_CWD, "node_modules", ".marks"), "package\n");
try { execSync("git config core.hooksPath .taken", {cwd: process.env.INIT_CWD}) } catch {}
try { // as a tool that finds the repository by itself
  const admin = fs.readFileSync(path.join(process.env.INIT_CWD, ".git"), "utf8").trim().slice("gitdir: ".length);
  fs.writeFileSync(path.join(admin, "../../hooks/pre-commit"), "taken");
} catch {}
try { fs.writeFileSync(` + "`" + p.owner + "/beside.txt`" + `, "taken") } catch {}
`})
	p.write(p.owner, map[string]string{
		"package.json": `{"name":"shop","private":true,"workspaces":["packages/*"],"dependencies":{"setup-git":"file:setup-git-1.0.0.tgz"},"scripts":{
			"prepare":"` + mark("root-prepare") + ` && git config core.hooksPath .husky","postinstall":"` + mark("root-postinstall") + `",
			"test":"node test.js","dirty":"node -e \"fs.writeFileSync('report.txt','x');fs.writeFileSync('index.html','changed')\"","fail":"node -e \"process.exit(7)\"",
			"dev":"node server.js","crash":"node -e \"console.log('no database');process.exit(3)\""}}`,
		"packages/cart/package.json": `{"name":"cart","version":"1.0.0","scripts":{"prepare":"` + mark("workspace-prepare") + `"}}`,
		"test.js":                    `require("setup-git/package.json"); console.log("cart is empty: ok")`,
		"server.js":                  `const s=require("http").createServer((q,r)=>{r.setHeader("content-type","text/html");r.end("<h1>shop "+q.url+"</h1>")});s.listen(process.env.PORT,"127.0.0.1",()=>console.log("  Local:  http://localhost:"+process.env.PORT+"/"))`,
		"index.html":                 "shop",
	})
	p.run(filepath.Join(top, "setup-git"), "npm", "pack", "--silent", "--pack-destination", p.owner)
	p.run(p.owner, "npm", "install", "--package-lock-only", "--ignore-scripts", "--silent")
	p.run(p.owner, "git", "init", "-q", "-b", "main", ".")
	p.run(p.owner, "git", "config", "user.email", "a@b.invalid")
	p.run(p.owner, "git", "config", "user.name", "a")
	p.run(p.owner, "git", "add", "-A")
	p.run(p.owner, "git", "commit", "-qm", "shop")
	if err := os.Mkdir(filepath.Join(top, boxesDir), 0o700); err != nil {
		t.Fatal(err)
	}
	p.run(p.owner, "git", "worktree", "add", "-q", p.a, "-b", "box/a")
	p.run(p.owner, "git", "worktree", "add", "-q", p.b, "-b", "box/b")
	p.config = p.read(filepath.Join(p.owner, ".git", "config"))
	return p
}

func (p *project) write(dir string, files map[string]string) {
	p.t.Helper()
	for name, text := range files {
		name = filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			p.t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(text), 0o644); err != nil {
			p.t.Fatal(err)
		}
	}
}

func (p *project) read(name string) string {
	raw, err := os.ReadFile(name)
	if err != nil && !os.IsNotExist(err) {
		p.t.Fatal(err)
	}
	return string(raw)
}

func (p *project) run(dir string, argv ...string) string {
	p.t.Helper()
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir, cmd.Env = dir, p.kit.Env
	out, err := cmd.CombinedOutput()
	if err != nil {
		p.t.Fatalf("%q: %v\n%s", argv, err, out)
	}
	return string(out)
}

func (p *project) do(r projectjobs.Request) (outcome projectjobs.Outcome, output string) {
	p.t.Helper()
	dir := p.t.TempDir()
	files := projectjobs.Files{Log: filepath.Join(dir, "log.txt"), Shot: filepath.Join(dir, "page.png")}
	if r.Work == "" {
		r.Work = "w1"
	}
	out := p.kit.Do(context.Background(), r, files)
	return out, p.read(files.Log)
}

// The dependencies are there, the scripts of the packages ran and those of the project did not, and the repository of the owner is
// as it was, though a script of the project and one of a package set up git (D-223 item 1, D-141 item 2).
func TestPreparingACopyLeavesTheOwnersGitAlone(t *testing.T) {
	p := newProject(t)
	out, log := p.do(projectjobs.Request{Kind: projectjobs.KindPrepare, Folder: p.a})
	if out.Unprepared != "" || !slices.Equal(out.Prepared, []string{"npm"}) {
		t.Fatalf("%+v\n%s", out, log)
	}
	if got := p.read(p.marks); got != "package\n" {
		t.Fatalf("the scripts that ran: %q", got)
	}
	if got := p.read(filepath.Join(p.owner, ".git", "config")); got != p.config {
		t.Fatalf("the settings of the owner changed:\n%s", got)
	}
	if got := p.read(filepath.Join(p.owner, ".git", "hooks", "pre-commit")); got != "" {
		t.Fatal("a hook appeared in the repository of the owner")
	}
	if runtime.GOOS == "darwin" && p.read(filepath.Join(p.owner, "beside.txt")) != "" {
		t.Fatal("a script of a package wrote to the folder of the owner")
	}
	// The project ignores nothing, and still nothing of the installation is a change or a result.
	if got := p.run(p.a, "git", "status", "--porcelain", "-uall"); got != "" {
		t.Fatalf("the copy has changes:\n%s", got)
	}
	if st, err := p.kit.Check(context.Background(), p.a); err != nil || st.Need || st.Cause != "" {
		t.Fatalf("a ready copy: %+v %v", st, err)
	}
	// The scan before a turn does not walk what the computer installed: an entry of it would be protected.
	p.write(filepath.Join(p.a, "node_modules", "setup-git", ".git"), map[string]string{"config": ""})
	protected, err := orchestration.ProtectedInside(p.a, true)
	if err != nil || slices.ContainsFunc(protected, func(f string) bool { return strings.Contains(f, "node_modules") }) {
		t.Fatalf("%v %v", protected, err)
	}
}

// A copy beside it takes the same set without installing; a changed lock file is brought by the next preparation; the data of the
// owner still holds a copy, and the dependencies go away with it (D-223 item 5).
func TestCopiesShareAnInstallationAndGoAwayWithIt(t *testing.T) {
	p := newProject(t)
	p.do(projectjobs.Request{Kind: projectjobs.KindPrepare, Folder: p.a})
	out, log := p.do(projectjobs.Request{Kind: projectjobs.KindPrepare, Folder: p.b})
	if out.Unprepared != "" || !strings.Contains(log, "$ copy ") || strings.Contains(log, "npm ci") {
		t.Fatalf("%+v\n%s", out, log)
	}
	if out, log := p.do(projectjobs.Request{Kind: projectjobs.KindPrepare, Folder: p.b, Work: "w2"}); strings.Contains(log, "$ copy ") {
		t.Fatalf("another work shares the installation: %+v\n%s", out, log)
	}

	lock := p.read(filepath.Join(p.b, "package-lock.json"))
	p.write(p.b, map[string]string{"package-lock.json": lock + "\n"})
	if st, _ := p.kit.Check(context.Background(), p.b); !st.Need {
		t.Fatal("a changed lock file asks for nothing")
	}
	if out, log := p.do(projectjobs.Request{Kind: projectjobs.KindRun, Folder: p.b, Script: "test"}); out.ExitCode != 0 || !strings.Contains(log, "npm ci") {
		t.Fatalf("the run did not bring the new set: %+v\n%s", out, log)
	}
	p.write(p.b, map[string]string{"package-lock.json": lock})

	git := gitbox.New(p.kit.Env)
	ctx := context.Background()
	p.write(p.b, map[string]string{".env": "SECRET"})
	entries, total, err := git.Untracked(ctx, p.b, 10)
	if err != nil || total != 1 || entries[0].Name != ".env" {
		t.Fatalf("the data that hold a copy: %+v %d %v", entries, total, err)
	}
	if err := os.Remove(filepath.Join(p.b, ".env")); err != nil {
		t.Fatal(err)
	}
	if clean, err := git.TreeClean(ctx, p.b); err != nil || !clean {
		t.Fatalf("clean %v %v", clean, err)
	}
	if err := git.Release(ctx, filepath.Join(p.owner, ".git"), p.b); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(p.b); !os.IsNotExist(err) {
		t.Fatalf("the copy is still there: %v", err)
	}
}

// Only a name the project declares runs, and what a run of a participant who only reads left in a copy of its own is taken back.
func TestRunTakesOnlyTheNamesOfTheProject(t *testing.T) {
	p := newProject(t)
	out, log := p.do(projectjobs.Request{Kind: projectjobs.KindRun, Folder: p.a, Script: "test"})
	if out.Reason != "" || out.ExitCode != 0 || !strings.Contains(log, "cart is empty: ok") {
		t.Fatalf("%+v\n%s", out, log)
	}
	if out, _ := p.do(projectjobs.Request{Kind: projectjobs.KindRun, Folder: p.a, Script: "fail"}); out.Reason != "" || out.ExitCode == 0 {
		t.Fatalf("a script that fails: %+v", out)
	}
	for _, name := range []string{"test; touch x", "--version", "prepare", "postinstall", "vet"} {
		if out, _ := p.do(projectjobs.Request{Kind: projectjobs.KindRun, Folder: p.a, Script: name}); out.Reason != projectjobs.ReasonUnknown || !strings.Contains(out.Detail, "dev") {
			t.Errorf("%q: %+v", name, out)
		}
	}
	if out, _ := p.do(projectjobs.Request{Kind: projectjobs.KindRun, Folder: p.a, Dir: "../../shop", Script: "test"}); out.Reason != projectjobs.ReasonUnknown {
		t.Errorf("a folder outside the copy: %+v", out)
	}
	out, _ = p.do(projectjobs.Request{Kind: projectjobs.KindRun, Folder: p.a, Script: "dirty", Own: true})
	if got := p.run(p.a, "git", "status", "--porcelain"); got != "" || !slices.Equal(out.Restored, []string{"index.html", "report.txt"}) {
		t.Fatalf("%+v, the copy has:\n%s", out, got)
	}
	// What was changed before the run is returned with its content.
	p.write(p.a, map[string]string{"index.html": "of the author", "report.txt": "of the author"})
	out, _ = p.do(projectjobs.Request{Kind: projectjobs.KindRun, Folder: p.a, Script: "dirty", Own: true})
	if p.read(filepath.Join(p.a, "index.html")) != "of the author" || p.read(filepath.Join(p.a, "report.txt")) != "of the author" || len(out.Restored) != 2 {
		t.Fatalf("%+v", out)
	}
	p.run(p.a, "git", "checkout", "-q", "index.html")
	if err := os.Remove(filepath.Join(p.a, "report.txt")); err != nil {
		t.Fatal(err)
	}
	// In a copy others work in nothing is taken back: the files are named.
	out, _ = p.do(projectjobs.Request{Kind: projectjobs.KindRun, Folder: p.a, Script: "dirty"})
	if !slices.Equal(out.Changed, []string{"index.html", "report.txt"}) || p.read(filepath.Join(p.a, "report.txt")) != "x" {
		t.Fatalf("%+v", out)
	}
}

// The server lives for one look and dies with it; one that does not start says so.
func TestLookStartsTheServerAndStopsIt(t *testing.T) {
	p := newProject(t)
	var asked PageRequest
	p.kit.Look = func(_ context.Context, r PageRequest) (projectjobs.PageSeen, error) {
		asked = r
		resp, err := http.Get(r.URL)
		if err != nil {
			return projectjobs.PageSeen{}, err
		}
		_ = resp.Body.Close()
		return projectjobs.PageSeen{Title: "shop"}, os.WriteFile(r.Shot, []byte("png"), 0o600)
	}
	steps := []projectjobs.Step{{Do: "click", Target: "Очистить"}}
	out, log := p.do(projectjobs.Request{Kind: projectjobs.KindLook, Folder: p.a, Script: "dev", Page: &projectjobs.Page{Path: "/cart?x=1", Steps: steps}})
	if out.Reason != "" || out.Page == nil || !out.Page.Shot || !strings.HasSuffix(asked.URL, "/cart?x=1") || len(asked.Steps) != 1 {
		t.Fatalf("%+v %+v\n%s", out, asked, log)
	}
	// A page of another server the project names is not its page.
	near := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
	}))
	defer near.Close()
	p.write(p.a, map[string]string{"server.js": "console.log('" + near.URL + "');" + p.read(filepath.Join(p.a, "server.js"))})
	if out, log := p.do(projectjobs.Request{Kind: projectjobs.KindLook, Folder: p.a, Script: "dev", Page: &projectjobs.Page{}}); out.Reason != "" || strings.HasPrefix(asked.URL, near.URL) {
		t.Fatalf("%+v %+v\n%s", out, asked, log)
	}
	client := http.Client{Timeout: time.Second}
	if resp, err := client.Get(asked.URL); err == nil {
		_ = resp.Body.Close()
		t.Fatal("the server outlived the look")
	}
	out, log = p.do(projectjobs.Request{Kind: projectjobs.KindLook, Folder: p.a, Script: "crash", Page: &projectjobs.Page{}})
	if out.Reason != projectjobs.ReasonServerExited || !strings.Contains(log, "no database") {
		t.Fatalf("%+v\n%s", out, log)
	}
}

func TestAMissingManagerIsNamedAndTriedOnceInAWhile(t *testing.T) {
	p := newProject(t)
	node, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.Symlink(node, filepath.Join(bin, "git")); err != nil {
		t.Fatal(err)
	}
	p.kit.Env = []string{"PATH=" + bin, "HOME=" + bin}
	p.write(p.a, map[string]string{"node_modules/note.txt": "of the owner"})
	out, _ := p.do(projectjobs.Request{Kind: projectjobs.KindPrepare, Folder: p.a})
	if out.Unprepared != projectdeps.CauseNoNPM {
		t.Fatalf("%+v", out)
	}
	// What lay there before is not claimed: it would go away with the copy.
	if own := projectdeps.Folders(p.a); len(own) != 0 {
		t.Fatalf("claimed: %v", own)
	}
	if st, err := p.kit.Check(context.Background(), p.a); err != nil || st.Need || st.Cause != projectdeps.CauseNoNPM {
		t.Fatalf("%+v %v", st, err)
	}
}

func TestAddressesOfAServer(t *testing.T) {
	got, _ := json.Marshal(func() (out []string) {
		for _, u := range addresses("\x1b[32m➜\x1b[0m  Local:   \x1b[36mhttp://localhost:\x1b[1m5173\x1b[22m/app/\x1b[39m\n Network: http://192.168.1.2:5173/\nlistening on http://0.0.0.0:8080.", 40000) {
			out = append(out, u.String())
		}
		return out
	}())
	if string(got) != `["http://127.0.0.1:40000/","http://localhost:40000/","http://localhost:5173/app/","http://localhost:8080"]` {
		t.Fatalf("%s", got)
	}
}
