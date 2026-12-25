package gitbox_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/gitbox"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// resultRig is a project of an owner with a copy a team worked in, on the real git program.
type resultRig struct {
	t         *testing.T
	g         *gitbox.Git
	repo, box string
	place     workstate.ResultPlace
}

func newResultRig(t *testing.T) *resultRig {
	t.Helper()
	g, repo, box := resourceRig(t)
	r := &resultRig{t: t, g: g, repo: repo, box: box}
	r.put(repo, "lines.txt", "1\n2\n3\n4\n5\n6\n7\n8\n9\n")
	git(t, repo, "add", ".")
	git(t, repo, "commit", "-q", "-m", "lines")
	git(t, box, "merge", "-q", "main")
	id, err := g.Identify(t.Context(), repo)
	if err != nil {
		t.Fatal(err)
	}
	r.place = workstate.ResultPlace{
		WorkID: "work-1", Copy: box, Branch: "box/x", BaseCommit: git(t, repo, "rev-parse", "HEAD"), Folder: repo, RepoDev: id.RepoDev, RepoIno: id.RepoIno,
	}
	return r
}

func (r *resultRig) put(dir, name, text string) {
	r.t.Helper()
	if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o700); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

func (r *resultRig) read(name string) string {
	r.t.Helper()
	raw, err := os.ReadFile(filepath.Join(r.repo, name))
	if os.IsNotExist(err) {
		return "<none>"
	}
	if err != nil {
		r.t.Fatal(err)
	}
	return string(raw)
}

func (r *resultRig) save(dir, message string) {
	r.t.Helper()
	git(r.t, dir, "add", ".")
	git(r.t, dir, "commit", "-q", "-m", message)
}

func (r *resultRig) view() workstate.ResultView {
	r.t.Helper()
	v, err := r.g.Result(r.t.Context(), r.place)
	if err != nil {
		r.t.Fatal(err)
	}
	return v
}

func (r *resultRig) apply(version string) workstate.ResultStep {
	r.t.Helper()
	s, err := r.g.ApplyResult(r.t.Context(), r.place, version)
	if err != nil {
		r.t.Fatal(err)
	}
	return s
}

func (r *resultRig) giveBack(version string) workstate.ResultStep {
	r.t.Helper()
	s, err := r.g.ReturnResult(r.t.Context(), r.place, version)
	if err != nil {
		r.t.Fatal(err)
	}
	return s
}

// TestTheFirstFilesOfANewProjectAreItsResult (D-224 item 3): a project the computer made holds an empty commit, so its index knows no file at all.
func TestTheFirstFilesOfANewProjectAreItsResult(t *testing.T) {
	r := newResultRig(t)
	for _, dir := range []string{r.box, r.repo} {
		git(t, dir, "rm", "-rq", ".")
		git(t, dir, "commit", "-q", "-m", "empty")
	}
	git(t, r.repo, "reset", "-q", "--hard", "box/x")
	r.place.BaseCommit = git(t, r.repo, "rev-parse", "HEAD")
	r.put(r.box, "index.html", "<p>first</p>")
	v := r.view()
	if v.State != work.ResultReady || v.Files != 1 {
		t.Fatalf("the first files: %+v", v)
	}
	if s := r.apply(v.Version); s.Reason != "" || r.read("index.html") != "<p>first</p>" {
		t.Fatalf("%+v, the folder has %q", s, r.read("index.html"))
	}
}

func (r *resultRig) commits() string { return git(r.t, r.repo, "rev-list", "--count", "HEAD") }

// TestAResultGoesToTheFolderOnceAndComesBackWithoutTheLaterWorkOfTheOwner (D-224 item 6) is the whole life of a result: files the team saved and did
// not save, a transfer asked for twice, the owner's own work after it, the return, and the same result transferred again.
func TestAResultGoesToTheFolderOnceAndComesBackWithoutTheLaterWorkOfTheOwner(t *testing.T) {
	r := newResultRig(t)
	if v := r.view(); v.State != work.ResultNone {
		t.Fatalf("a copy with nothing new has a result: %+v", v)
	}
	r.put(r.box, "a.txt", "team")
	r.save(r.box, "team")
	r.put(r.box, "page/index.html", "<p>new</p>")
	r.put(r.box, "server.key", "secret")
	ready := r.view()
	if ready.State != work.ResultReady || ready.Files != 2 || !ready.CanApply || ready.CanReturn {
		t.Fatalf("ready: %+v", ready)
	}
	changes, err := r.g.ResultChanges(t.Context(), r.place, "")
	if err != nil {
		t.Fatal(err)
	}
	byPath := map[string]workstate.ResultFile{}
	for _, f := range changes.Files {
		byPath[f.Path] = f
	}
	if f := byPath["server.key"]; f.Kind != workstate.ResultFileLeftOut || !f.Secret || f.Patch != "" {
		t.Fatalf("a secret of the copy: %+v", f)
	}
	if f := byPath["page/index.html"]; f.Kind != workstate.ResultFileAdded || !strings.Contains(f.Patch, "+<p>new</p>") {
		t.Fatalf("a new page: %+v", f)
	}

	// The owner has a change that is not saved in a file the result does not touch: it stays as it is.
	r.put(r.repo, "lines.txt", "0\n2\n3\n4\n5\n6\n7\n8\n9\n")
	if s := r.apply(ready.Version); s.Reason != "" || s.Already {
		t.Fatalf("transfer: %+v", s)
	}
	if r.read("a.txt") != "team" || r.read("page/index.html") != "<p>new</p>" || r.read("server.key") != "<none>" || !strings.HasPrefix(r.read("lines.txt"), "0\n") {
		t.Fatal("the folder does not hold the result beside the change of the owner")
	}
	if who := git(t, r.repo, "log", "-1", "--format=%an"); who != "Breans" {
		t.Fatalf("author of the transfer: %q", who)
	}
	after := r.commits()
	if s := r.apply(ready.Version); !s.Already {
		t.Fatalf("a second transfer of one version: %+v", s)
	}
	if r.commits() != after {
		t.Fatal("a repeated transfer made a commit")
	}
	// Everything but git is lost, as after a restart: the state comes from the history.
	applied := r.view()
	if applied.State != work.ResultApplied || !applied.CanReturn || applied.CanApply || applied.Files != 2 {
		t.Fatalf("applied: %+v", applied)
	}

	r.save(r.repo, "the owner goes on")
	r.put(r.repo, "own.txt", "own")
	r.save(r.repo, "a file of the owner")
	if s := r.giveBack(applied.Version); s.Reason != "" || s.Already {
		t.Fatalf("return: %+v", s)
	}
	if r.read("a.txt") != "a" || r.read("page/index.html") != "<none>" || r.read("own.txt") != "own" || !strings.HasPrefix(r.read("lines.txt"), "0\n") {
		t.Fatal("the return took more or less than the transfer")
	}
	after = r.commits()
	if s := r.giveBack(applied.Version); !s.Already || r.commits() != after {
		t.Fatalf("a second return: %+v", s)
	}
	returned := r.view()
	if returned.State != work.ResultReturned || !returned.CanApply || returned.CanReturn || returned.Files != 2 {
		t.Fatalf("returned: %+v", returned)
	}
	if s := r.apply(ready.Version); s.Reason != work.ResultChanged {
		t.Fatalf("a command given before the return: %+v", s)
	}

	// The team goes on, and the whole result is transferred again.
	if err := os.Remove(filepath.Join(r.box, "server.key")); err != nil {
		t.Fatal(err)
	}
	r.put(r.box, "a.txt", "team twice")
	r.save(r.box, "again")
	again := r.view()
	if again.State != work.ResultReady || again.Files != 2 {
		t.Fatalf("after more work: %+v", again)
	}
	if s := r.apply(again.Version); s.Reason != "" {
		t.Fatalf("transfer after a return: %+v", s)
	}
	if r.read("a.txt") != "team twice" || r.read("page/index.html") != "<p>new</p>" || r.read("own.txt") != "own" {
		t.Fatal("a transfer after a return lost a part of the result")
	}
}

// TestATransferNeverTouchesWhatTheOwnerDidNotSave: a file with changes, a new file and an ignored file in the way stop the transfer whole.
func TestATransferNeverTouchesWhatTheOwnerDidNotSave(t *testing.T) {
	r := newResultRig(t)
	r.put(r.box, "a.txt", "team")
	r.put(r.box, "new.txt", "team")
	r.put(r.box, "other.txt", "team")
	r.save(r.box, "team")
	r.put(r.repo, "a.txt", "unsaved")
	r.put(r.repo, "new.txt", "mine")
	head := git(t, r.repo, "rev-parse", "HEAD")
	s := r.apply(r.view().Version)
	slices.Sort(s.Paths)
	if s.Reason != work.ResultLocalChanges || !slices.Equal(s.Paths, []string{"a.txt", "new.txt"}) {
		t.Fatalf("refusal: %+v", s)
	}
	if r.read("a.txt") != "unsaved" || r.read("new.txt") != "mine" || r.read("other.txt") != "<none>" || git(t, r.repo, "rev-parse", "HEAD") != head {
		t.Fatal("a refused transfer changed the folder")
	}
}

// TestAConflictIsNamedAndTheFolderStays: the owner changed the same line.
func TestAConflictIsNamedAndTheFolderStays(t *testing.T) {
	r := newResultRig(t)
	r.put(r.box, "a.txt", "team")
	r.save(r.box, "team")
	r.put(r.repo, "a.txt", "owner")
	r.save(r.repo, "owner")
	v := r.view()
	if v.State != work.ResultBlocked || v.Reason != work.ResultConflict || !slices.Equal(v.Paths, []string{"a.txt"}) || v.CanApply {
		t.Fatalf("conflict: %+v", v)
	}
	if s := r.apply(v.Version); s.Reason != work.ResultConflict || r.read("a.txt") != "owner" || git(t, r.repo, "status", "--porcelain") != "" {
		t.Fatalf("transfer: %+v", s)
	}

	// The return of a transfer the owner then changed in the same place is refused as well.
	free := newResultRig(t)
	free.put(free.box, "a.txt", "team")
	free.save(free.box, "team")
	free.apply(free.view().Version)
	free.put(free.repo, "a.txt", "owner after")
	free.save(free.repo, "owner")
	if s := free.giveBack(free.view().Version); s.Reason != work.ResultConflict || free.read("a.txt") != "owner after" {
		t.Fatalf("return: %+v", s)
	}
}

// TestATransferCutShortIsFinishedByItsRepeat covers both stops: after the copy was saved, and after git wrote the files but not the branch.
func TestATransferCutShortIsFinishedByItsRepeat(t *testing.T) {
	r := newResultRig(t)
	r.put(r.box, "a.txt", "team")
	v := r.view()
	git(t, r.box, "add", ".")
	git(t, r.box, "commit", "-q", "-m", "saved before the stop")
	if s := r.apply(v.Version); s.Reason != "" {
		t.Fatalf("after the copy was saved: %+v", s)
	}
	made := git(t, r.repo, "rev-parse", "HEAD")
	git(t, r.repo, "update-ref", "HEAD", made+"^")
	if s := r.apply(v.Version); s.Reason != "" || s.Already {
		t.Fatalf("after the files were written: %+v", s)
	}
	if git(t, r.repo, "status", "--porcelain") != "" || r.read("a.txt") != "team" || git(t, r.repo, "rev-parse", "HEAD^") != git(t, r.repo, "rev-parse", made+"^") {
		t.Fatal("the repeat did not finish the one transfer")
	}
}

// TestNoProgramOfTheOwnerRunsAndAnUnfinishedOperationStops: hooks of a directory and of the settings, a signing key, a file monitor and a filter are
// all set to a program that leaves a trace.
func TestNoProgramOfTheOwnerRunsAndAnUnfinishedOperationStops(t *testing.T) {
	r := newResultRig(t)
	trace := filepath.Join(t.TempDir(), "ran")
	program := filepath.Join(t.TempDir(), "program")
	if err := os.WriteFile(program, []byte("#!/bin/sh\necho \"$0 $*\" >> '"+trace+"'\ncat\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	r.put(r.box, "a.txt", "team")
	r.put(r.repo, ".git/info/attributes", "*.big filter=big\n")
	for _, hook := range []string{"post-merge", "post-checkout", "pre-commit", "commit-msg", "reference-transaction", "post-index-change", "prepare-commit-msg", "pre-merge-commit"} {
		if err := os.Symlink(program, filepath.Join(r.repo, ".git", "hooks", hook)); err != nil {
			t.Fatal(err)
		}
	}
	for _, kv := range [][2]string{
		{"core.fsmonitor", program},
		{"commit.gpgsign", "true"},
		{"gpg.program", program},
		{"merge.verifySignatures", "true"},
		{"diff.external", program},
		{"filter.big.clean", program},
		{"filter.big.smudge", program},
		{"filter.big.required", "true"},
		{"hook.trace.command", program},
		{"hook.trace.event", "reference-transaction"},
	} {
		git(t, r.repo, "config", kv[0], kv[1])
	}
	_ = os.Remove(trace)
	v := r.view()
	if s := r.apply(v.Version); s.Reason != "" {
		t.Fatalf("transfer: %+v", s)
	}
	if s := r.giveBack(r.view().Version); s.Reason != "" {
		t.Fatalf("return: %+v", s)
	}
	if ran, err := os.ReadFile(trace); err == nil {
		t.Fatalf("a program of the owner ran:\n%s", ran)
	}
	// A file the filter converts cannot be written without it.
	r.put(r.box, "movie.big", "bytes")
	if s := r.apply(r.view().Version); s.Reason != work.ResultFilteredFiles || !slices.Equal(s.Paths, []string{"movie.big"}) {
		t.Fatalf("a filtered file: %+v", s)
	}
	if err := os.Remove(filepath.Join(r.box, "movie.big")); err != nil {
		t.Fatal(err)
	}

	r.put(r.repo, ".git/MERGE_HEAD", git(t, r.repo, "rev-parse", "main")+"\n")
	if v := r.view(); v.State != work.ResultBlocked || v.Reason != work.ResultOperationOpen || r.apply(v.Version).Reason != work.ResultOperationOpen {
		t.Fatalf("a merge of the owner: %+v", v)
	}
	if err := os.Remove(filepath.Join(r.repo, ".git", "MERGE_HEAD")); err != nil {
		t.Fatal(err)
	}
	head := git(t, r.repo, "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(r.repo, ".git", "HEAD"), []byte(head+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if v := r.view(); v.Reason != work.ResultDetachedHead || r.apply(v.Version).Reason != work.ResultDetachedHead {
		t.Fatalf("a detached head: %+v", v)
	}
}

// TestAMergeProgramOfTheRepositoryNeverRuns: a repository that merges files with a program of its own is refused before anything is computed, on the
// way there and on the way back.
func TestAMergeProgramOfTheRepositoryNeverRuns(t *testing.T) {
	trace := filepath.Join(t.TempDir(), "ran")
	set := func(r *resultRig) {
		r.put(r.repo, ".git/info/attributes", "*.txt merge=own\n")
		git(t, r.repo, "config", "merge.own.driver", "echo ran >> '"+trace+"'")
	}
	r := newResultRig(t)
	r.put(r.box, "a.txt", "team")
	r.save(r.box, "team")
	r.put(r.repo, "a.txt", "owner")
	r.save(r.repo, "owner")
	version := r.view().Version
	set(r)
	if v := r.view(); v.State != work.ResultBlocked || v.Reason != work.ResultRepositoryUnsupported || v.CanApply {
		t.Fatalf("the view: %+v", v)
	}
	if _, err := r.g.ResultChanges(t.Context(), r.place, ""); !errors.Is(err, workstate.ErrResultUnavailable) {
		t.Fatalf("the changes: %v", err)
	}
	if s := r.apply(version); s.Reason != work.ResultRepositoryUnsupported {
		t.Fatalf("the transfer: %+v", s)
	}

	back := newResultRig(t)
	back.put(back.box, "a.txt", "team")
	back.save(back.box, "team")
	back.apply(back.view().Version)
	version = back.view().Version
	back.put(back.repo, "a.txt", "owner after")
	back.save(back.repo, "owner")
	set(back)
	if s := back.giveBack(version); s.Reason != work.ResultRepositoryUnsupported || back.read("a.txt") != "owner after" {
		t.Fatalf("the return: %+v", s)
	}
	if ran, err := os.ReadFile(trace); err == nil {
		t.Fatalf("the merge program ran: %s", ran)
	}
}

// TestASecretOfTheTeamNeverGoesWithTheResult: a secret in the index stays in the copy and is named, one in the commits stops the transfer, also when a
// later commit removed it. What the owner has in the project and a sample of settings go as any file.
func TestASecretOfTheTeamNeverGoesWithTheResult(t *testing.T) {
	r := newResultRig(t)
	r.put(r.box, ".gitignore", ".env\n")
	r.put(r.box, "page.html", "page")
	r.save(r.box, "team")
	r.put(r.box, ".env", "TOKEN=1")
	r.put(r.box, "server.key", "key")
	git(t, r.box, "add", "--force", ".env", "server.key")
	v := r.view()
	if v.State != work.ResultReady || !v.CanApply || v.Files != 2 {
		t.Fatalf("a staged secret: %+v", v)
	}
	changes, err := r.g.ResultChanges(t.Context(), r.place, "")
	if err != nil {
		t.Fatal(err)
	}
	var left []string
	for _, f := range changes.Files {
		if f.Kind == workstate.ResultFileLeftOut && f.Secret {
			left = append(left, f.Path)
		}
	}
	slices.Sort(left)
	if !slices.Equal(left, []string{".env", "server.key"}) {
		t.Fatalf("left out: %q", left)
	}
	if s := r.apply(v.Version); s.Reason != "" || r.read("page.html") != "page" || r.read(".env") != "<none>" || r.read("server.key") != "<none>" {
		t.Fatalf("the transfer: %+v", s)
	}
	if text, err := os.ReadFile(filepath.Join(r.box, ".env")); err != nil || string(text) != "TOKEN=1" || strings.Contains(git(t, r.repo, "log", "--name-only", "--format=", "main"), ".env") {
		t.Fatalf("the secret left the copy: %q %v", text, err)
	}

	saved := newResultRig(t)
	saved.put(saved.repo, "own.pem", "the owner's")
	saved.save(saved.repo, "own")
	git(t, saved.box, "merge", "-q", "main")
	saved.put(saved.box, "own.pem", "changed by the team")
	saved.put(saved.box, "conf/.env.example", "TOKEN=")
	saved.save(saved.box, "nothing secret")
	if v := saved.view(); v.State != work.ResultReady || v.Files != 2 {
		t.Fatalf("a file of the owner and a sample: %+v", v)
	}
	saved.put(saved.box, "src/credentials.ts", "export type Credentials = {}")
	saved.save(saved.box, "a source file")
	if v := saved.view(); v.State != work.ResultReady || v.Files != 3 {
		t.Fatalf("a source file named like a secret: %+v", v)
	}
	saved.put(saved.box, ".env.local.ts", "TOKEN=1")
	if v := saved.view(); v.Files != 3 {
		t.Fatalf("the extension of a source file opened a settings file: %+v", v)
	}
	if err := os.Remove(filepath.Join(saved.box, ".env.local.ts")); err != nil {
		t.Fatal(err)
	}
	saved.put(saved.box, "conf/prod.pem", "TOKEN=1")
	saved.save(saved.box, "a secret")
	for _, step := range []string{"in the last commit", "removed later"} {
		v := saved.view()
		if v.State != work.ResultBlocked || v.Reason != work.ResultSecretFiles || v.CanApply || !slices.Equal(v.Paths, []string{"conf/prod.pem"}) {
			t.Fatalf("%s: %+v", step, v)
		}
		if s := saved.apply(v.Version); s.Reason != work.ResultSecretFiles || !slices.Equal(s.Paths, []string{"conf/prod.pem"}) || saved.read("own.pem") != "the owner's" {
			t.Fatalf("%s: %+v", step, s)
		}
		if step == "in the last commit" {
			git(t, saved.box, "rm", "-q", "conf/prod.pem")
			git(t, saved.box, "commit", "-q", "-m", "remove it")
		}
	}
}

// TestABranchTheOwnerSwitchedToIsNotTakenForTheTransfer: the owner goes to another branch at the same commit while the transfer is made. The program
// that stands for git switches right before the command it is told.
func TestABranchTheOwnerSwitchedToIsNotTakenForTheTransfer(t *testing.T) {
	for command, moves := range map[string]bool{"commit-tree": false, "merge": true} {
		r := newResultRig(t)
		r.put(r.box, "a.txt", "team")
		r.save(r.box, "team")
		git(t, r.repo, "branch", "other")
		version, head := r.view().Version, git(t, r.repo, "rev-parse", "main")
		program := filepath.Join(t.TempDir(), "git")
		script := "#!/bin/sh\nfor a; do if [ \"$a\" = " + command + " ]; then git -C '" + r.repo + "' symbolic-ref HEAD refs/heads/other; fi; done\nexec git \"$@\"\n"
		if err := os.WriteFile(program, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		r.g.WithProgram(program)
		if s := r.apply(version); s.Reason != work.ResultChanged {
			t.Errorf("%s: %+v", command, s)
		}
		if git(t, r.repo, "rev-parse", "main") != head || (git(t, r.repo, "rev-parse", "other") != head) != moves {
			t.Errorf("%s: a branch was moved before the look", command)
		}
	}
}
