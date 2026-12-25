package gitbox_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/projectdeps"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

func completedProjectBox(t *testing.T) *scen {
	t.Helper()
	s := newScen(t, done("project"))
	if err := s.uc.EnsureRecorded(t.Context(), scenWork); err != nil {
		t.Fatal(err)
	}
	return s
}

func projectTestBox(t *testing.T, s *scen, key string) string {
	t.Helper()
	child, err := s.g.ProjectBox(t.Context(), s.box, key, true)
	if err != nil {
		t.Fatal(err)
	}
	return child
}

func composeTestBox(t *testing.T, s *scen, key string) {
	t.Helper()
	if err := s.g.ComposeProjectBox(t.Context(), s.box, key, func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
}

func requireMissing(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected removed project resource, got %v", err)
	}
}

func TestProjectReleasePreservesDirtyUnmergedAndForeignWorktrees(t *testing.T) {
	s := completedProjectBox(t)
	key := strings.Repeat("a", 64)
	cleanPeer := projectTestBox(t, s, strings.Repeat("0", 64))
	child := projectTestBox(t, s, key)
	base := git(t, s.repo, "rev-parse", "HEAD")
	committed := commitProjectFile(t, child, "project.txt", "deliver this")
	foreign := filepath.Join(filepath.Dir(s.box), "unrelated")
	if err := s.g.AddWorktree(t.Context(), s.repo, foreign, "unrelated"); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(foreign, "mine.txt"), "keep the other worktree", 0o600)
	if word := release(t, s, false); word != workruntime.ReasonProjectBoxUnmerged {
		t.Fatalf("release with unmerged commits = %q", word)
	}
	if _, err := os.Stat(cleanPeer); err != nil {
		t.Fatalf("preflight removed the clean sibling before finding an unmerged child: %v", err)
	}
	composeTestBox(t, s, key)
	writeFile(t, filepath.Join(child, "project.txt"), "uncommitted local work", 0o600)
	if word := release(t, s, false); word != work.ReleaseTreeNotClean {
		t.Fatalf("release with child's dirty tree = %q", word)
	}
	writeFile(t, filepath.Join(child, "project.txt"), "deliver this", 0o600)
	ignored := filepath.Join(child, "node_modules")
	if err := os.Mkdir(ignored, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(ignored, "cache"), "keep the child's local data", 0o600)
	entries, total, err := s.uc.Preview(t.Context(), scenWork)
	if err != nil || total != 3 || len(entries) != 3 || entries[1].Name != filepath.Base(child) || !entries[2].Ignored {
		t.Fatalf("release preview missed the child and its local files: %+v, total %d, err %v", entries, total, err)
	}
	if word := release(t, s, true); word != work.ReleaseDirtyIgnored {
		t.Fatalf("automatic release of a child with ignored data = %q", word)
	}
	if word := release(t, s, false); word != work.ReleaseDirtyIgnored {
		t.Fatalf("manual release of a child with ignored data = %q", word)
	}
	if got, err := os.ReadFile(filepath.Join(ignored, "cache")); err != nil || string(got) != "keep the child's local data" {
		t.Fatalf("child dirty data was changed: %q, %v", got, err)
	}
	if err := os.Remove(filepath.Join(ignored, "cache")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(ignored); err != nil {
		t.Fatal(err)
	}
	if err := s.uc.SetAutoRelease(t.Context(), scenWork, true); err != nil {
		t.Fatal(err)
	}
	if count, err := s.uc.Recover(t.Context()); count != 1 || err != nil {
		t.Fatalf("automatic recovery = %d, %v", count, err)
	}
	if state := s.state(t).Resource.State; state != work.ResourceReleased {
		t.Fatalf("resource state = %s", state)
	}
	requireMissing(t, child)
	requireMissing(t, cleanPeer)
	requireMissing(t, s.box)
	if got := git(t, s.repo, "for-each-ref", "--format=%(refname)", "refs/heads/breans-project", "refs/breans-project-boxes"); got != "" {
		t.Fatalf("the released children still hold refs: %q", got)
	}
	if got := git(t, s.repo, "rev-parse", "box/x"); got != committed {
		t.Fatalf("release discarded the integrated commit: %q", got)
	}
	if got, err := os.ReadFile(filepath.Join(foreign, "mine.txt")); err != nil || string(got) != "keep the other worktree" {
		t.Fatalf("unknown worktree was changed: %q, %v", got, err)
	}
	if got := git(t, s.repo, "rev-parse", "HEAD"); got != base || git(t, s.repo, "status", "--porcelain") != "" {
		t.Fatal("release touched the owner's checkout")
	}
}

// The dependencies this computer installed are no change, no result and no data of the owner in a copy of a task and in the copy of the
// work: they stay out of the snapshot and go away with the copies, while the same folder made by anybody else still holds the copy
// (D-223 item 5; the test above).
func TestInstalledDependenciesAreNoResultAndNoObstacle(t *testing.T) {
	s := completedProjectBox(t)
	git(t, s.repo, "config", "user.name", "Fixture Owner")
	git(t, s.repo, "config", "user.email", "owner@example.com")
	key := strings.Repeat("a", 64)
	child := projectTestBox(t, s, key)
	for _, dir := range []string{s.box, child} {
		if err := os.MkdirAll(filepath.Join(dir, "web", "node_modules", "pkg"), 0o700); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(dir, "web", "node_modules", "pkg", "index.js"), "installed", 0o600)
		record := projectdeps.Record{Work: scenWork, Sets: []projectdeps.Set{{Dir: "web", Manager: "npm", State: projectdeps.StateReady, Folders: []string{"web/node_modules"}}}}
		if err := projectdeps.Save(dir, record); err != nil {
			t.Fatal(err)
		}
	}
	base, err := s.g.CleanProjectChildHead(t.Context(), s.box, key)
	if err != nil {
		t.Fatalf("a prepared copy is not clean: %v", err)
	}
	writeFile(t, filepath.Join(child, "cart.txt"), "clear", 0o600)
	in := workstate.ProjectSnapshot{Parent: s.box, Box: key, Base: base, Attempt: strings.Repeat("b", 64), Paths: []string{"cart.txt"}}
	if err := s.g.SnapshotProjectBox(t.Context(), in, func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if got := git(t, child, "show", "--name-only", "--format=", "HEAD"); got != "cart.txt" {
		t.Fatalf("the result holds %q", got)
	}
	composeTestBox(t, s, key)
	if _, total, err := s.uc.Preview(t.Context(), scenWork); err != nil || total != 1 {
		t.Fatalf("the owner is shown %d entries, want the copy of the task alone: %v", total, err)
	}
	if word := release(t, s, true); word != "" {
		t.Fatalf("release of prepared copies = %q", word)
	}
	requireMissing(t, child)
	requireMissing(t, s.box)
}

func TestProjectBoxRejectsANewParentAtTheSamePathAndBranch(t *testing.T) {
	s := completedProjectBox(t)
	key := strings.Repeat("a", 64)
	child := projectTestBox(t, s, key)
	result := commitProjectFile(t, child, "pending.txt", "the old parent did not accept this")
	if err := s.g.Release(t.Context(), filepath.Join(s.repo, ".git"), s.box); err != nil {
		t.Fatal(err)
	}
	git(t, s.repo, "worktree", "add", s.box, "box/x")
	if _, err := s.g.ProjectBox(t.Context(), s.box, key, true); err == nil {
		t.Fatal("an unrelated parent lifecycle adopted an existing child")
	}
	if got := git(t, child, "rev-parse", "HEAD"); got != result {
		t.Fatalf("previous parent's child changed: %q", got)
	}
}

func TestProjectReleasePreservesAWorktreeMovedByTheOwner(t *testing.T) {
	s := completedProjectBox(t)
	key := strings.Repeat("a", 64)
	child := projectTestBox(t, s, key)
	tip := git(t, child, "rev-parse", "HEAD")
	moved := filepath.Join(filepath.Dir(s.box), "owner-moved")
	git(t, s.repo, "worktree", "unlock", child)
	git(t, s.repo, "worktree", "move", child, moved)
	writeFile(t, filepath.Join(moved, "untouched.txt"), "preserve this", 0o600)
	if word := release(t, s, false); word != workruntime.ReasonReleaseRefused {
		t.Fatalf("release with moved child = %q", word)
	}
	if got := git(t, moved, "rev-parse", "HEAD"); got != tip {
		t.Fatalf("release damaged the moved child's ref: %q", got)
	}
	if got, err := os.ReadFile(filepath.Join(moved, "untouched.txt")); err != nil || string(got) != "preserve this" {
		t.Fatalf("release touched the moved checkout: %q, %v", got, err)
	}
}

func TestProjectBoxCreationResumesAfterDirectoryReservation(t *testing.T) {
	s := completedProjectBox(t)
	for _, tc := range []struct{ command, digit string }{{"update-ref", "d"}, {"read-tree", "e"}} {
		t.Run(tc.command, func(t *testing.T) {
			key := strings.Repeat(tc.digit, 64)
			shim := filepath.Join(t.TempDir(), "git-stop")
			writeFile(t, shim, "#!/bin/sh\ncase \" $* \" in *' "+tc.command+" '*) exit 42;; esac\nexec git \"$@\"\n", 0o700)
			s.g.WithProgram(shim)
			if _, err := s.g.ProjectBox(t.Context(), s.box, key, true); err == nil {
				t.Fatal("the simulated interruption did not stop creation")
			}
			before := filepath.Join(filepath.Dir(s.box), "project-"+key)
			old, err := os.Stat(before)
			if err != nil {
				t.Fatal(err)
			}
			s.g.WithProgram("git")
			child := projectTestBox(t, s, key)
			now, err := os.Stat(child)
			if err != nil || child != before || !os.SameFile(old, now) || git(t, child, "status", "--porcelain") != "" {
				t.Fatalf("the durable reservation was not continued: %v", err)
			}
		})
	}
}

func interruptBeforeProjectBacklink(t *testing.T, s *scen, key string) (child, admin string) {
	t.Helper()
	child = filepath.Join(filepath.Dir(s.box), "project-"+key)
	admin = filepath.Join(s.repo, ".git", "worktrees", filepath.Base(child))
	quoted := "'" + strings.ReplaceAll(admin, "'", "'\\''") + "'"
	shim := filepath.Join(t.TempDir(), "git-stop")
	writeFile(t, shim, "#!/bin/sh\nadmin="+quoted+"\nif [ -d \"$admin\" ] && [ ! -e \"$admin/gitdir\" ]; then kill -KILL $$; fi\nexec git \"$@\"\n", 0o700)
	s.g.WithProgram(shim)
	defer s.g.WithProgram("git")
	if _, err := s.g.ProjectBox(t.Context(), s.box, key, true); err == nil {
		t.Fatal("creation returned a workspace after the interruption")
	}
	if files, err := os.ReadDir(admin); err != nil || len(files) != 0 {
		t.Fatalf("expected the published empty admin directory: %v, %v", files, err)
	}
	if reg, err := s.g.Registered(t.Context(), filepath.Join(s.repo, ".git"), child); err != nil || reg.Registered {
		t.Fatalf("the interrupted directory should lack a Git backlink: %+v, %v", reg, err)
	}
	requireMissing(t, filepath.Join(child, ".git"))
	return child, admin
}

func TestProjectBoxRecoversTheProvenAdminDirectoryBeforeItsBacklink(t *testing.T) {
	for _, operation := range []string{"reopen", "release"} {
		t.Run(operation, func(t *testing.T) {
			s := completedProjectBox(t)
			key := strings.Repeat("d", 64)
			child, admin := interruptBeforeProjectBacklink(t, s, key)
			before, err := os.Stat(admin)
			if err != nil {
				t.Fatal(err)
			}
			if operation == "release" {
				if word := release(t, s, false); word != "" {
					t.Fatalf("release before the backlink = %q", word)
				}
				requireMissing(t, child)
				requireMissing(t, admin)
				return
			}
			if got := projectTestBox(t, s, key); got != child || git(t, child, "status", "--porcelain") != "" {
				t.Fatal("a proven admin directory was not recovered")
			}
			after, err := os.Stat(admin)
			if err != nil || !os.SameFile(before, after) {
				t.Fatalf("recovery replaced the owned admin directory: %v", err)
			}
		})
	}
}

func TestProjectBoxRejectsAnUnprovedAdminDirectoryWithTheRightName(t *testing.T) {
	s := completedProjectBox(t)
	key := strings.Repeat("f", 64)
	child := filepath.Join(filepath.Dir(s.box), "project-"+key)
	admin := filepath.Join(s.repo, ".git", "worktrees", filepath.Base(child))
	shim := filepath.Join(t.TempDir(), "git-stop")
	writeFile(t, shim, "#!/bin/sh\ncase \" $* \" in *' update-ref '*) exit 42;; esac\nexec git \"$@\"\n", 0o700)
	s.g.WithProgram(shim)
	if _, err := s.g.ProjectBox(t.Context(), s.box, key, true); err == nil {
		t.Fatal("the fixture did not stop after persisting the intent")
	}
	s.g.WithProgram("git")
	if err := os.Mkdir(admin, 0o700); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(admin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.g.ProjectBox(t.Context(), s.box, key, true); err == nil {
		t.Fatal("creation adopted an unproved empty admin directory")
	}
	if word := release(t, s, false); word != workruntime.ReasonReleaseRefused {
		t.Fatalf("release with unproved admin directory = %q", word)
	}
	if after, err := os.Stat(admin); err != nil || !os.SameFile(before, after) {
		t.Fatalf("the unproved directory was changed: %v", err)
	}
	if files, err := os.ReadDir(admin); err != nil || len(files) != 0 {
		t.Fatalf("the unproved directory was initialized: %v, %v", files, err)
	}
}

func TestProjectBoxPreservesUnknownDataInAProvenAdminDirectory(t *testing.T) {
	for _, name := range []string{"local-note.txt", "index"} {
		t.Run(name, func(t *testing.T) {
			s := completedProjectBox(t)
			key := strings.Repeat("e", 64)
			_, admin := interruptBeforeProjectBacklink(t, s, key)
			local := filepath.Join(admin, name)
			writeFile(t, local, "keep this data", 0o600)
			if _, err := s.g.ProjectBox(t.Context(), s.box, key, true); err == nil {
				t.Fatal("recovery continued over unknown administrative data")
			}
			if word := release(t, s, false); word != workruntime.ReasonReleaseRefused {
				t.Fatalf("release with unknown administrative data = %q", word)
			}
			if got, err := os.ReadFile(local); err != nil || string(got) != "keep this data" {
				t.Fatalf("unknown administrative data was changed: %q, %v", got, err)
			}
			requireMissing(t, filepath.Join(admin, "gitdir"))
		})
	}
}

func interruptProjectCreation(t *testing.T, s *scen, key, command, run string) (child, admin string) {
	t.Helper()
	shim := filepath.Join(t.TempDir(), "git-stop")
	writeFile(t, shim, "#!/bin/sh\ncase \" $* \" in *' "+command+" '*) "+run+" && kill -KILL $$; exit 42;; esac\nexec git \"$@\"\n", 0o700)
	s.g.WithProgram(shim)
	defer s.g.WithProgram("git")
	if _, err := s.g.ProjectBox(t.Context(), s.box, key, true); err == nil {
		t.Fatal("creation returned a workspace after the interruption")
	}
	child = filepath.Join(filepath.Dir(s.box), "project-"+key)
	reg, err := s.g.Registered(t.Context(), filepath.Join(s.repo, ".git"), child)
	if err != nil || !reg.Registered {
		t.Fatalf("Git did not write the actual registration before stopping: %+v, %v", reg, err)
	}
	return child, reg.Admin
}

func TestProjectBoxRecoversTheOwnedRegistrationBeforeCheckout(t *testing.T) {
	for _, operation := range []string{"reopen", "release"} {
		t.Run(operation, func(t *testing.T) {
			s := completedProjectBox(t)
			key := strings.Repeat("d", 64)
			child, admin := interruptProjectCreation(t, s, key, "read-tree", `git "$@"`)
			requireMissing(t, filepath.Join(child, "a.txt"))
			// Use the real admin directory Git created, and retain only the early initialization fields.
			for _, p := range []string{filepath.Join(child, ".git"), filepath.Join(admin, "commondir"), filepath.Join(admin, "HEAD"), filepath.Join(admin, "locked")} {
				if err := os.Remove(p); err != nil {
					t.Fatal(err)
				}
			}
			if operation == "release" {
				if word := release(t, s, false); word != "" {
					t.Fatalf("release with a proven partial registration = %q", word)
				}
				requireMissing(t, s.box)
				requireMissing(t, child)
				requireMissing(t, admin)
				return
			}
			if got := projectTestBox(t, s, key); got != child || git(t, child, "status", "--porcelain") != "" {
				t.Fatal("the early administrative registration was not completed in place")
			}
			if got, err := os.ReadFile(filepath.Join(child, "a.txt")); err != nil || string(got) != "a" {
				t.Fatalf("checkout did not recover the tracked content: %q, %v", got, err)
			}
		})
	}
}

func TestProjectBoxRecoversAnInterruptedCheckoutWithoutReplacingFiles(t *testing.T) {
	s := completedProjectBox(t)
	key := strings.Repeat("b", 64)
	child, _ := interruptProjectCreation(t, s, key, "checkout-index", `git -C "$2" checkout-index -- a.txt`)
	file := filepath.Join(child, "a.txt")
	old, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	requireMissing(t, filepath.Join(child, ".gitignore"))
	if got := projectTestBox(t, s, key); got != child || git(t, child, "status", "--porcelain") != "" {
		t.Fatal("checkout did not resume in place")
	}
	if now, err := os.Stat(file); err != nil || !os.SameFile(old, now) {
		t.Fatalf("resuming the checkout replaced an existing tracked file: %v", err)
	}
}

func TestProjectBoxPreservesUserChangesInARegisteredIncompleteCheckout(t *testing.T) {
	s := completedProjectBox(t)
	key := strings.Repeat("c", 64)
	child, _ := interruptProjectCreation(t, s, key, "read-tree", `git "$@"`)
	file := filepath.Join(child, "a.txt")
	writeFile(t, file, "added while checkout was incomplete", 0o600)
	if _, err := s.g.ProjectBox(t.Context(), s.box, key, true); !errors.Is(err, workstate.ErrProjectBoxDirty) {
		t.Fatalf("resume with user changes yielded %v", err)
	}
	if word := release(t, s, false); word != work.ReleaseTreeNotClean {
		t.Fatalf("release with user changes = %q", word)
	}
	if got, err := os.ReadFile(file); err != nil || string(got) != "added while checkout was incomplete" {
		t.Fatalf("recovery altered a user file: %q, %v", got, err)
	}
	requireMissing(t, filepath.Join(child, ".gitignore"))
}

func TestProjectBoxLeavesAForeignPointerInAnIncompleteCheckoutAlone(t *testing.T) {
	s := completedProjectBox(t)
	key := strings.Repeat("e", 64)
	child, _ := interruptProjectCreation(t, s, key, "read-tree", `git "$@"`)
	pointer := filepath.Join(child, ".git")
	to := "gitdir: " + filepath.Join(s.repo, ".git") + "\n"
	writeFile(t, pointer, to, 0o600)
	if _, err := s.g.ProjectBox(t.Context(), s.box, key, true); err == nil {
		t.Fatal("recovery accepted a pointer into the owner's checkout")
	}
	if word := release(t, s, false); word != workruntime.ReasonReleaseRefused {
		t.Fatalf("release with a foreign pointer = %q", word)
	}
	if got, err := os.ReadFile(pointer); err != nil || string(got) != to {
		t.Fatalf("recovery changed the foreign pointer: %q, %v", got, err)
	}
}

func TestProjectReleaseResumesAfterGitRemovedChild(t *testing.T) {
	s := completedProjectBox(t)
	key := strings.Repeat("f", 64)
	child := projectTestBox(t, s, key)
	composeTestBox(t, s, key)
	shim := filepath.Join(t.TempDir(), "git-stop")
	writeFile(t, shim, "#!/bin/sh\ncase \" $* \" in *' worktree remove '*) git \"$@\" && exit 42;; esac\nexec git \"$@\"\n", 0o700)
	s.g.WithProgram(shim)
	if word := release(t, s, false); word != workruntime.ReasonReleaseRefused {
		t.Fatalf("interrupted release = %q", word)
	}
	requireMissing(t, child)
	if _, err := os.Stat(s.box); err != nil {
		t.Fatalf("parent disappeared before its child release completed: %v", err)
	}
	s.g.WithProgram("git")
	if word := release(t, s, false); word != "" {
		t.Fatalf("repeat release = %q", word)
	}
	requireMissing(t, s.box)
	if got := git(t, s.repo, "for-each-ref", "--format=%(refname)", "refs/heads/breans-project", "refs/breans-project-boxes"); got != "" {
		t.Fatalf("interrupted release retained child refs: %q", got)
	}
}

func interruptProjectReleaseWhileRemovingAdmin(t *testing.T, s *scen) string {
	t.Helper()
	key := strings.Repeat("d", 64)
	child := projectTestBox(t, s, key)
	commitProjectFile(t, child, "result.txt", "composed project result")
	composeTestBox(t, s, key)
	admin := filepath.Join(s.repo, ".git", "worktrees", filepath.Base(child))
	quote := func(path string) string { return "'" + strings.ReplaceAll(path, "'", "'\\''") + "'" }
	shim := filepath.Join(t.TempDir(), "git-stop")
	writeFile(t, shim, "#!/bin/sh\ncase \" $* \" in *' worktree remove '*) rm -r -- "+quote(child)+
		" && rm -- "+quote(filepath.Join(admin, "gitdir"))+"; exit 42;; esac\nexec git \"$@\"\n", 0o700)
	s.g.WithProgram(shim)
	defer s.g.WithProgram("git")
	if word := release(t, s, false); word != workruntime.ReasonReleaseRefused {
		t.Fatalf("interrupted release = %q", word)
	}
	requireMissing(t, child)
	requireMissing(t, filepath.Join(admin, "gitdir"))
	if _, err := os.Stat(admin); err != nil {
		t.Fatalf("the real Git admin directory must still exist: %v", err)
	}
	return admin
}

func TestProjectReleaseResumesWithoutGitdirAndAfterPartialRecovery(t *testing.T) {
	s := completedProjectBox(t)
	admin := interruptProjectReleaseWhileRemovingAdmin(t, s)
	// This is the same on-disk subset a stop after an additional verified unlink would leave. Removing the
	// reflog also changes its directory timestamp, without replacing the recorded directory.
	for _, local := range []string{"logs/HEAD", "HEAD"} {
		if err := os.Remove(filepath.Join(admin, local)); err != nil {
			t.Fatal(err)
		}
	}
	if word := release(t, s, false); word != "" {
		t.Fatalf("release replay after an additional interruption = %q", word)
	}
	requireMissing(t, admin)
	requireMissing(t, s.box)
	if got := git(t, s.repo, "for-each-ref", "--format=%(refname)", "refs/heads/breans-project", "refs/breans-project-boxes"); got != "" {
		t.Fatalf("incomplete release retained child refs: %q", got)
	}
	if got := git(t, s.repo, "show", "box/x:result.txt"); got != "composed project result" {
		t.Fatalf("Work branch lost the result: %q", got)
	}
}

func TestProjectReleasePreservesChangedAdminResidueAndLinks(t *testing.T) {
	for _, mode := range []string{"extra file", "changed Git file", "symlink"} {
		t.Run(mode, func(t *testing.T) {
			s := completedProjectBox(t)
			admin := interruptProjectReleaseWhileRemovingAdmin(t, s)
			path := filepath.Join(admin, "index")
			const data = "keep this data"
			switch mode {
			case "extra file":
				path = filepath.Join(admin, "local-note.txt")
				writeFile(t, path, data, 0o600)
			case "changed Git file":
				writeFile(t, path, data, 0o600)
			case "symlink":
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Join(s.repo, "a.txt"), path); err != nil {
					t.Fatal(err)
				}
			}
			if word := release(t, s, false); word != workruntime.ReasonReleaseRefused {
				t.Fatalf("release of changed residue = %q", word)
			}
			if mode == "symlink" {
				if target, err := os.Readlink(path); err != nil || target != filepath.Join(s.repo, "a.txt") {
					t.Fatalf("release changed a symlink: %q, %v", target, err)
				}
			} else if got, err := os.ReadFile(path); err != nil || string(got) != data {
				t.Fatalf("release changed local data: %q, %v", got, err)
			}
			if got := git(t, s.repo, "status", "--porcelain"); got != "" {
				t.Fatalf("release touched the owner's checkout: %q", got)
			}
		})
	}
}
