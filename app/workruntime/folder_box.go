package workruntime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// Names of a box (IMPL-071 step P4). The box of a folder lies beside it, in a directory of its own, so it never lies inside the
// folder of the owner and never overlaps it.
const (
	// BoxDirName is the directory, beside the chosen folder, that holds the boxes made from the folders of its parent.
	BoxDirName = ".breans-boxes"
	// BoxBranchPrefix starts the branch of every box; the box skill tells a role it is in a box by it.
	BoxBranchPrefix = workbridgev1.BoxBranchPrefix
	// boxHashChars is how many characters of the hash of the work id end the name of a box.
	boxHashChars = 8
	// boxDirMode is the mode of the directories this scenario makes: the owner's alone.
	boxDirMode = 0o700
)

// WithBox lets the scenario answer a choose request that asks for a box: the work is bound to a git worktree of the chosen
// repository on a branch of its own, made by git. Without it such a request is refused as box_failed. It returns the receiver.
func (uc *FolderRequests) WithBox(git workstate.BoxGit) *FolderRequests {
	uc.box = git
	return uc
}

// WithLogger sets the log of this computer, where a box that could not be taken back is named with its path: the path never goes to
// Core, so the owner learns here why every later choice of that folder is refused. Without one nothing is logged. It returns the
// receiver.
func (uc *FolderRequests) WithLogger(log *slog.Logger) *FolderRequests {
	uc.log = log
	return uc
}

// BoxPlan is where the box of a folder for a work lies and the branch it works on.
type BoxPlan struct {
	// Path is the directory of the worktree: <parent of the folder>/.breans-boxes/<name of the folder>-<8 characters of the hash of the work id>.
	Path string
	// Branch is box/, the folder name cleaned to lower-case ascii letters, digits, dots, underscores and hyphens, and the hash; or
	// box/ and the hash alone when nothing of the name is left. It always has the form workbridgev1.ValidBoxBranch checks.
	Branch string
}

// PlanBox derives the box of the folder (its real path) for the work: the name is the name of the folder and the first characters of
// the hash of the work id, so one work has one box of a folder and two works never share one.
func PlanBox(folder, workID string) BoxPlan {
	sum := sha256.Sum256([]byte(workID))
	name, hash := filepath.Base(folder), hex.EncodeToString(sum[:])[:boxHashChars]
	branch := BoxBranchPrefix + hash
	if w := branchWord(name); w != "" {
		branch = BoxBranchPrefix + w + "-" + hash
	}
	if !workbridgev1.ValidBoxBranch(branch) {
		branch = BoxBranchPrefix + hash
	}
	return BoxPlan{Path: filepath.Join(filepath.Dir(folder), BoxDirName, name+"-"+hash), Branch: branch}
}

// branchWord keeps the lower-case ascii letters, the digits, the dots, the underscores and the hyphens of a folder name (an upper-case
// letter is made lower-case, every other character is dropped), so the word is part of a valid branch name whatever the folder is called.
// It has no two dots in a row, starts with a letter or a digit, and is cut to leave room for the hyphen and the hash; it is empty when
// nothing is left.
func branchWord(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_', r == '-':
			b.WriteRune(r)
		case r >= 'A' && r <= 'Z':
			b.WriteRune(r - 'A' + 'a')
		case r == '.' && !strings.HasSuffix(b.String(), "."):
			b.WriteRune(r)
		}
	}
	w := strings.TrimLeft(b.String(), "._-")
	if limit := workbridgev1.MaxBoxBranchWordBytes - 1 - boxHashChars; len(w) > limit {
		w = w[:limit]
	}
	return w
}

// reserved is what one choose of a box made on the disk: the directory of the boxes when this call made it, and the box itself.
type reserved struct {
	boxesDir     string
	madeBoxesDir bool
	boxPath      string
}

// chooseBox sets the folder of a work to a box of the repository the owner chose. The chosen folder passes the check of an ordinary
// choice; it must be a git repository with a commit (box_not_repository). Before git writes anything the place of the box is proven
// safe and reserved: the directory of the boxes is a real directory (no symbolic link), the box is a directory this call makes and no
// one had made, and the real path of the box passes the check of a folder of a work. Git then makes the worktree in that directory
// and the work is bound to it through the same scenario that binds an ordinary folder. What this call made is taken back when git or
// the binding fails; when it cannot be taken back the answer is box_failed and the log of this computer names the path. The answer
// names the folder the owner chose and the branch; no path is in it, and git's own words are never in it.
//
// A choose that continues a note (IMPL-071 step Z7) starts the new branch at the tip of the branch the note names, which git confirmed (boxStart);
// when git does not confirm it the choose is refused as note_branch_missing before the place of the box is reserved, so nothing is made, and only the
// owner's explicit word (cont.startFromCurrent) starts it from the current branch. The note is read from the folder the owner chose, before any write.
func (uc *FolderRequests) chooseBox(ctx context.Context, ans workstate.FolderAnswer, path, mode string, cont boxContinue, wantStack bool) workstate.FolderAnswer {
	if mode == "" {
		mode = workbridgev1.WorkspaceWrite
	}
	folder, err := uc.set.Check(ctx, FolderRequest{WorkID: ans.WorkID, Path: path, Mode: mode})
	switch {
	case errors.Is(err, ErrFolderWorkRegistered):
		return refuseWord(ans, workbridgev1.FolderReasonWorkRegistered)
	case err != nil:
		return refuseFolder(ans, err)
	}
	fail := refuseWord(ans, workbridgev1.FolderReasonBoxFailed)
	// A repository that is itself called like the directory of the boxes would hold its own boxes.
	if uc.box == nil || filepath.Base(folder) == BoxDirName {
		return fail
	}
	has, err := uc.box.HasCommit(ctx, folder)
	switch {
	case err != nil:
		return fail
	case !has:
		return refuseWord(ans, workbridgev1.FolderReasonBoxNotRepository)
	}
	start, refusal := uc.boxStart(ctx, folder, cont)
	if refusal != "" {
		return refuseWord(ans, refusal)
	}
	plan := PlanBox(folder, ans.WorkID)
	// A branch of that name is somebody's: it is never reused, and so a branch found after a failure was made by this call.
	if taken, err := uc.box.HasBranch(ctx, folder, plan.Branch); err != nil || taken {
		return fail
	}
	res, err := uc.reserveBox(ctx, folder, ans.WorkID, mode, plan)
	if err != nil {
		return fail
	}
	if err := uc.addWorktree(ctx, folder, plan, start); err != nil {
		// Git failed: whether it made the branch is not known, so the branch is taken back only if the worktree of this box is on it.
		// undoBox logs its own failure on this computer, so the returned error is not acted on here.
		_ = uc.undoBox(ctx, folder, plan, res, false)
		return fail
	}
	view, err := uc.set.Execute(ctx, FolderRequest{WorkID: ans.WorkID, Path: plan.Path, Mode: mode})
	if err != nil {
		if uc.undoBox(ctx, folder, plan, res, true) != nil {
			return fail
		}
		if errors.Is(err, ErrFolderWorkRegistered) {
			return refuseWord(ans, workbridgev1.FolderReasonWorkRegistered)
		}
		return refuseFolder(ans, err)
	}
	cur := uc.describe(view.Path)
	ans.Outcome = workstate.FolderOK
	ans.Folder = &workstate.FolderChoice{Name: filepath.Base(folder), Mode: view.Mode, Repo: true, RepositoryKey: uc.repositoryKey(ctx, folder), Docs: cur.Docs, BoxBranch: plan.Branch, Stack: uc.stack.inspect(view.Path, wantStack)}
	return ans
}

// addWorktree makes the worktree of the box: at the HEAD of the repository, or at the commit of the tip of the branch of a note.
func (uc *FolderRequests) addWorktree(ctx context.Context, folder string, plan BoxPlan, start string) error {
	if start == "" || start == "HEAD" {
		return uc.box.AddWorktree(ctx, folder, plan.Path, plan.Branch)
	}
	if uc.starter == nil {
		return errors.New("no starter of a box at a commit")
	}
	return uc.starter.AddWorktreeFrom(ctx, folder, plan.Path, plan.Branch, start)
}

// reserveBox proves the place of the box safe and takes it. The directory of the boxes is made when it is absent and must be a real
// directory, not a link and not a file; the box directory is made with os.Mkdir, which fails when anything of that name exists, an
// empty directory included, so it is never accepted; the real path of the box must be the path asked for (no link on the way) and
// not overlap the picked repository, and pass the check of a folder of a work, which refuses a place in a protected directory or in the
// folder of another work. It returns what it made; on a refusal it has taken back what it made itself.
func (uc *FolderRequests) reserveBox(ctx context.Context, folder, workID, mode string, plan BoxPlan) (reserved, error) {
	res := reserved{boxesDir: filepath.Dir(plan.Path), boxPath: plan.Path}
	info, err := os.Lstat(res.boxesDir)
	switch {
	case errors.Is(err, os.ErrNotExist):
		if err := os.Mkdir(res.boxesDir, boxDirMode); err != nil {
			return reserved{}, err
		}
		res.madeBoxesDir = true
	case err != nil:
		return reserved{}, err
	case !info.IsDir():
		// A link, a file or anything but a real directory.
		return reserved{}, errors.New("the directory of the boxes is not a directory")
	}
	if err := os.Mkdir(res.boxPath, boxDirMode); err != nil {
		uc.dropEmpty(res)
		return reserved{}, err
	}
	actual, err := filepath.EvalSymlinks(res.boxPath)
	if err == nil && actual == res.boxPath && overlapping(actual, folder) == overlapNone {
		var checked string
		if checked, err = uc.set.Check(ctx, FolderRequest{WorkID: workID, Path: res.boxPath, Mode: mode}); err == nil && checked == res.boxPath {
			return res, nil
		}
	}
	// The box directory was made by this call and holds nothing: it goes, and so does the directory of the boxes if this call made it.
	_ = os.Remove(res.boxPath)
	uc.dropEmpty(res)
	return reserved{}, errors.New("the place of the box is not safe")
}

// dropEmpty removes the directory of the boxes when this call made it and it is empty.
func (uc *FolderRequests) dropEmpty(res reserved) {
	if res.madeBoxesDir {
		_ = os.Remove(res.boxesDir)
	}
}

// undoBox takes back what one choose of a box made: the worktree through git, the branch when it is provably this call's (created: the
// add of this call succeeded; otherwise only when git shows the worktree of this box on it, and a branch of that name that is not
// checked out there is left alone), then the reserved directory (made by this call, so it is removed only after git has let go of
// it) and the directory of the boxes when this call made it. It runs on a context that is not cancelled with the request, which may be
// the very reason the choice failed. A failure, a stat that fails for any reason but the absence of the directory included, is
// logged on this computer with the path, because the path never goes to Core and every later choice of the folder is refused while
// the directory or the branch stays; the failure is returned.
func (uc *FolderRequests) undoBox(ctx context.Context, folder string, plan BoxPlan, res reserved, created bool) error {
	ctx = context.WithoutCancel(ctx)
	err := uc.box.RemoveWorktree(ctx, folder, plan.Path, plan.Branch, created)
	if err == nil {
		switch info, statErr := os.Lstat(res.boxPath); {
		case statErr == nil && info.IsDir() && created:
			err = os.RemoveAll(res.boxPath)
		case statErr == nil && info.IsDir():
			// The add of this call failed: what the directory holds now may be another process's, so only an empty
			// directory, as this call reserved it, is removed. A directory that is not empty stays and is a cleanup failure.
			err = os.Remove(res.boxPath)
		case statErr == nil:
			err = errors.New("the box path is not a directory")
		case !errors.Is(statErr, os.ErrNotExist):
			err = statErr
		}
	}
	if err != nil {
		uc.logBox(ctx, "box could not be taken back; remove the worktree and the branch by hand before choosing this folder again", folder, plan, err)
		return err
	}
	if !created {
		// A branch of the name that this call could not prove its own stays, and refuses every later choice of this folder for this
		// work: the log says so.
		if has, hasErr := uc.box.HasBranch(ctx, folder, plan.Branch); hasErr == nil && has {
			uc.logBox(ctx, "a branch of the box name exists and was left alone because this choice did not make it; remove it by hand or rename it before choosing this folder again", folder, plan, nil)
		}
	}
	uc.dropEmpty(res)
	return nil
}

// logBox writes a line of the log of this computer about a box, with its path, the repository and the branch.
func (uc *FolderRequests) logBox(ctx context.Context, message, folder string, plan BoxPlan, err error) {
	if uc.log == nil {
		return
	}
	attrs := []any{slog.String("box_path", plan.Path), slog.String("repository", folder), slog.String("branch", plan.Branch)}
	if err != nil {
		attrs = append(attrs, slog.String("error", err.Error()))
	}
	uc.log.WarnContext(ctx, message, attrs...)
}
