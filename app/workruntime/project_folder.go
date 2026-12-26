package workruntime

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

const (
	// projectsDir is the directory of the home folder where new projects are made (D-224 item 3).
	projectsDir = "Breans"
	// projectMark is the file in the git directory of a project this program made; it names the work the project was made for.
	projectMark = "breans-work"
	// stagingPrefix starts the name of a project that is still being made: it takes its name only when it is whole.
	stagingPrefix = ".new-"
	// maxProjectNumber bounds the numbers tried after a taken name.
	maxProjectNumber = 1000
)

// ProjectGit is what the preparation of a project folder asks of git; the gitbox adapter implements it.
type ProjectGit interface {
	workstate.BoxGit
	// InitProject makes an empty directory a repository with one empty commit, whatever the owner's git configuration says.
	InitProject(ctx context.Context, dir string) error
	// WorktreeWhole reports whether the worktree of the branch at path is there and finished; a half made one is taken away and its branch stays.
	// A branch or a place that belongs to another worktree is an error.
	WorktreeWhole(ctx context.Context, repo, path, branch string) (bool, error)
	// CheckOutWorktree makes the worktree of a branch that is there already in an empty directory.
	CheckOutWorktree(ctx context.Context, repo, path, branch string) error
}

// ProjectFolders prepares the folder of a new work by itself (IMPL-122, D-224 item 3): a new project with an empty history in the
// directory Breans of the home folder, or the project of an earlier work of the owner. The work gets a copy of the project on a branch of
// its own, as a folder the owner chose with a copy does. A repeat finds what an earlier pass made and makes no second project.
type ProjectFolders struct {
	policy   FolderPolicy
	folders  FolderReader
	choices  ProjectChoiceReader
	choose   *FolderRequests
	git      ProjectGit
	link     workstate.FolderLink
	log      *slog.Logger
	writer   *WorkNoteWriter
	audience ExchangeAudience
}

// NewProjectFolders wires the preparation to the folder store, the store of the works, the folder policy and git. link takes the display
// name of the prepared folder to Core; the path never leaves this computer.
func NewProjectFolders(folders FolderChooser, reader FolderReader, states workstate.Store, policy FolderPolicy, git ProjectGit, link workstate.FolderLink, log *slog.Logger) *ProjectFolders {
	return &ProjectFolders{
		policy: policy, folders: reader, git: git, link: link, log: log,
		choose: NewFolderRequests(nil, folders, states, policy, nil).WithBox(git).WithLogger(log),
	}
}

// WithStack sets the reader for the folder prepared by a creation. It returns the receiver.
func (uc *ProjectFolders) WithStack(read StackReader) *ProjectFolders {
	uc.choose.WithStack(read)
	return uc
}

// WithProjectChoices lets a new work start at the current commit of a project selected for a team.
func (uc *ProjectFolders) WithProjectChoices(choices ProjectChoiceReader) *ProjectFolders {
	uc.choices = choices
	return uc
}

// WithProjectFolders lets the creation prepare the folder it was asked for. It returns the receiver.
func (uc *CreateFromRevision) WithProjectFolders(p *ProjectFolders) *CreateFromRevision {
	uc.projects = p
	return uc
}

// Prepare binds the work to the folder the creation asks for, with the mode its team needs. A folder already bound, by an earlier pass or
// by the owner, stays. A folder that cannot be prepared is a *CreationRefusal the owner can act on: they choose a folder themselves.
func (uc *ProjectFolders) Prepare(ctx context.Context, workID, mode string, wish workbridgev1.ProjectFolder, wantStack bool) error {
	path, bound, found, err := uc.folders.Folder(ctx, workID)
	if err != nil {
		return fmt.Errorf("read the folder of work %q: %w", workID, err)
	}
	if wish.TrialOf != "" {
		if !wish.Valid() || workID == wish.TrialOf {
			return &CreationRefusal{Code: workbridgev1.CreationFailWorkspaceRequired}
		}
		if found && path != "" {
			repo, _, err := uc.project(ctx, workID, wish)
			plan := PlanBox(repo, workID)
			if err != nil || path != plan.Path {
				return &CreationRefusal{Code: workbridgev1.CreationFailWorkspaceRequired}
			}
			if !uc.trialCopy(ctx, repo, plan) {
				return &CreationRefusal{Code: workbridgev1.CreationFailWorkspaceRequired}
			}
		}
	}
	if !found || path == "" {
		if path, err = uc.bind(ctx, workID, mode, wish); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			// The reason can name a path, so it stays in the log of this computer.
			uc.log.WarnContext(ctx, "the project folder of a work was not prepared", slog.String("work", workID), slog.String("error", err.Error()))
			return &CreationRefusal{Code: workbridgev1.CreationFailWorkspaceRequired}
		}
		bound = mode
	}
	return uc.report(ctx, workID, path, bound, wantStack)
}

// bind makes or finds the project and gives the work its copy.
func (uc *ProjectFolders) bind(ctx context.Context, workID, mode string, wish workbridgev1.ProjectFolder) (string, error) {
	repo, previous, err := uc.project(ctx, workID, wish)
	if err != nil {
		return "", err
	}
	plan := PlanBox(repo, workID)
	// A pass that stopped after git made the branch goes on with the same copy: the name of the branch carries the id of this work.
	if made, err := uc.git.HasBranch(ctx, repo, plan.Branch); err != nil {
		return "", err
	} else if made {
		if wish.TrialOf != "" {
			if _, err := os.Lstat(plan.Path); !errors.Is(err, os.ErrNotExist) {
				if err != nil || !uc.trialCopy(ctx, repo, plan) {
					return "", errors.New("the trial copy cannot be identified")
				}
				view, err := uc.choose.set.Execute(ctx, FolderRequest{WorkID: workID, Path: plan.Path, Mode: mode})
				return view.Path, err
			}
		}
		return uc.resume(ctx, repo, workID, mode, plan)
	}
	// One that stopped before git ran left the reserved directory empty; os.Remove takes an empty directory alone.
	_ = os.Remove(plan.Path)
	var cont boxContinue
	if previous && uc.writer != nil {
		start, refusal := uc.choose.boxStartAt(ctx, repo, wish.SameAsWorkID, "")
		if refusal != "" {
			return "", errors.New("the previous project revision is unavailable")
		}
		cont.start = start
	}
	ans := uc.choose.chooseBox(ctx, workstate.FolderAnswer{WorkID: workID}, repo, mode, cont, false)
	if ans.Outcome != workstate.FolderOK {
		return "", errors.New("the copy of the project was not made: " + ans.Reason)
	}
	return plan.Path, nil
}

// resume finishes the copy whose branch an earlier pass made and gives it to the work.
func (uc *ProjectFolders) resume(ctx context.Context, repo, workID, mode string, plan BoxPlan) (string, error) {
	whole, err := uc.git.WorktreeWhole(ctx, repo, plan.Path, plan.Branch)
	if err != nil {
		return "", err
	}
	if !whole {
		_ = os.Remove(plan.Path) // the directory that was reserved for the copy, only while it is empty
		if _, err := uc.choose.reserveBox(ctx, repo, workID, mode, plan); err != nil {
			return "", err
		}
		if err := uc.git.CheckOutWorktree(ctx, repo, plan.Path, plan.Branch); err != nil {
			return "", err
		}
	}
	view, err := uc.choose.set.Execute(ctx, FolderRequest{WorkID: workID, Path: plan.Path, Mode: mode})
	return view.Path, err
}

// project returns the repository and whether an earlier work can supply a starting revision.
func (uc *ProjectFolders) project(ctx context.Context, workID string, wish workbridgev1.ProjectFolder) (repo string, previous bool, err error) {
	source := wish.SameAsWorkID
	if wish.TrialOf != "" {
		source = wish.TrialOf
	}
	if source == "" {
		path, err := uc.create(ctx, workID, workbridgev1.ProjectFolderName(wish.Name))
		return path, false, err
	}
	loc, err := projectLocationOf(ctx, uc.folders, uc.choices, source)
	if err != nil {
		return "", false, err
	}
	if loc.chosen || wish.TrialOf != "" {
		path, err := CheckFolder(loc.path, uc.policy, nil)
		if err != nil || path != loc.path {
			return "", false, &FolderError{Reason: FolderNotFound}
		}
	}
	return loc.path, !loc.chosen && wish.TrialOf == "", nil
}

// create makes a project folder that is whole from the moment it has its name: it is built under a hidden name of this work and renamed.
func (uc *ProjectFolders) create(ctx context.Context, workID, name string) (string, error) {
	if uc.policy.HomeUnknown || uc.policy.Home == "" {
		return "", &FolderError{Reason: FolderNoHome}
	}
	root := filepath.Join(uc.policy.Home, projectsDir)
	if err := os.Mkdir(root, 0o750); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", err
	}
	if info, err := os.Lstat(root); err != nil || !info.IsDir() {
		return "", errors.New("the directory of the projects is not a directory")
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return "", err
	}
	copyName := filepath.Base(PlanBox(root, workID).Path)
	staging := stagingPrefix + copyName[len(copyName)-boxHashChars:]
	for _, e := range entries {
		if e.IsDir() && e.Name() != staging && madeFor(filepath.Join(root, e.Name()), workID) {
			return filepath.Join(root, e.Name()), nil
		}
	}
	fresh := filepath.Join(root, staging)
	whole := false
	if madeFor(fresh, workID) {
		whole, _ = uc.git.HasBranch(ctx, fresh, "main") // the branch comes with the first commit, the last step of the making
	}
	if !whole {
		if err := dropUnfinished(fresh, workID); err != nil {
			return "", err
		}
		// The mark comes first, so what a stop leaves behind is known as this work's own.
		if err := errors.Join(os.Mkdir(fresh, 0o750), os.Mkdir(filepath.Join(fresh, ".git"), 0o750),
			os.WriteFile(filepath.Join(fresh, ".git", projectMark), []byte(workID), 0o600)); err != nil {
			return "", err
		}
		if err := uc.git.InitProject(ctx, fresh); err != nil {
			return "", err
		}
	}
	for n := 1; n <= maxProjectNumber; n++ {
		target := filepath.Join(root, name)
		if n > 1 {
			target += " " + strconv.Itoa(n)
		}
		if _, err := os.Lstat(target); !errors.Is(err, fs.ErrNotExist) {
			continue // whatever has the name keeps it
		}
		if err := os.Rename(fresh, target); err != nil {
			return "", err
		}
		return target, nil
	}
	return "", errors.New("no free name for the project folder")
}

// dropUnfinished removes a project an earlier pass did not finish: a directory with the mark of the work and nothing beside its git directory, or
// one that is still empty. Whatever else stands at the name, a link included, is not this program's to remove.
func dropUnfinished(dir, workID string) error {
	info, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	foreign := errors.New("the place of the new project is taken")
	if !info.IsDir() {
		return foreign
	}
	git := filepath.Join(dir, ".git")
	if inner, err := os.Lstat(git); err == nil && inner.IsDir() {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		if len(entries) != 1 {
			return foreign
		}
		if madeFor(dir, workID) {
			if err := os.RemoveAll(git); err != nil {
				return err
			}
		} else if err := os.Remove(git); err != nil { // an empty one alone
			return foreign
		}
	}
	if err := os.Remove(dir); err != nil {
		return foreign
	}
	return nil
}

// madeFor reports whether this program made the project in dir for the work.
func madeFor(dir, workID string) bool {
	mark, err := os.ReadFile(filepath.Join(dir, ".git", projectMark)) //nolint:gosec // a fixed file inside the directory of the projects
	return err == nil && string(mark) == workID
}

// boxSource names the project a copy was made of and the branch of the copy, from the place [PlanBox] gives it; false for any other path.
func boxSource(path, workID string) (repo, branch string, ok bool) {
	boxes, base := filepath.Split(path)
	boxes = filepath.Clean(boxes)
	cut := len(base) - boxHashChars - 1
	if filepath.Base(boxes) != BoxDirName || cut < 1 {
		return "", "", false
	}
	repo = filepath.Join(filepath.Dir(boxes), base[:cut])
	plan := PlanBox(repo, workID)
	return repo, plan.Branch, plan.Path == path
}

// report tells Core the display name of the folder, so the owner sees where the work is done.
func (uc *ProjectFolders) report(ctx context.Context, workID, path, mode string, wantStack bool) error {
	choice := &workstate.FolderChoice{Name: filepath.Base(path), Mode: mode, Stack: uc.choose.stack.inspect(path, wantStack)}
	if repo, branch, ok := boxSource(path, workID); ok {
		choice.Name, choice.Repo, choice.BoxBranch = filepath.Base(repo), true, branch
		choice.RepositoryKey = uc.choose.repositoryKey(ctx, repo)
	}
	err := uc.link.AnswerFolder(ctx, workstate.FolderAnswer{
		ID: workbridgev1.CreationFolderAnswerID(workID), WorkID: workID, Outcome: workstate.FolderOK, Folder: choice,
	})
	if err != nil {
		return fmt.Errorf("report the project folder of work %q: %w", workID, err)
	}
	return nil
}

// folderWish is the folder of a creation this computer prepares.
func folderWish(c ports.WorkCreation) workbridgev1.ProjectFolder {
	if !c.ProjectFolder.Valid() {
		return workbridgev1.ProjectFolder{}
	}
	return c.ProjectFolder
}

// WithContinuation connects the existing note writer and the git reader used by both ways of continuing a project.
func (uc *ProjectFolders) WithContinuation(writer *WorkNoteWriter, book workstate.NoteBook, starter workstate.BoxStarter, audience ExchangeAudience) *ProjectFolders {
	uc.writer, uc.audience = writer, audience
	uc.choose.WithNotes(book, writer.store, writer.store, starter)
	return uc
}

// repositoryKey names the common git directory by its local identity, without exposing a path.
func (uc *FolderRequests) repositoryKey(ctx context.Context, folder string) string {
	dev, ino := uc.repositoryIdentity(ctx, folder)
	if ino == 0 {
		return ""
	}
	return repositoryKeyOf(dev, ino)
}

func (uc *FolderRequests) repositoryIdentity(ctx context.Context, folder string) (dev, ino uint64) {
	disk, ok := uc.box.(interface {
		RepoIdentity(context.Context, string) (uint64, uint64, error)
	})
	if !ok {
		return 0, 0
	}
	dev, ino, err := disk.RepoIdentity(ctx, folder)
	if err != nil || ino == 0 {
		return 0, 0
	}
	return dev, ino
}

func repositoryKeyOf(dev, ino uint64) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%d:%d", dev, ino))
	return fmt.Sprintf("%x", sum[:16])
}

// previousNote offers a local note only between two personal Works of this host's owner.
func (uc *ProjectFolders) previousNote(ctx context.Context, workID, ownerID, source string) (*continuationNote, error) {
	if uc == nil || uc.writer == nil || ownerID == "" || !work.ValidNoteID(source) || source == workID {
		return nil, nil
	}
	earlier, err := uc.writer.store.Load(ctx, source)
	if errors.Is(err, workstate.ErrUnknownWork) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read previous work %q: %w", source, err)
	}
	if earlier.Work.ID != source || earlier.Work.OwnerID != ownerID || !personalWorks(ctx, uc.audience, workID, source) {
		return nil, nil
	}
	path, _, found, err := uc.folders.Folder(ctx, workID)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, nil
	}
	repo, _, ok := boxSource(path, workID)
	if !ok {
		return nil, nil
	}
	original, previous, err := uc.project(ctx, workID, workbridgev1.ProjectFolder{SameAsWorkID: source})
	if err != nil {
		return nil, err
	}
	if !previous || original != repo {
		return nil, nil
	}
	if earlier.Resource != nil && earlier.Resource.Facts.RepoIno != 0 {
		if uc.writer.boxes == nil {
			return nil, nil
		}
		dev, ino, e := uc.writer.boxes.RepoIdentity(ctx, repo)
		if e != nil || dev != earlier.Resource.Facts.RepoDev || ino != earlier.Resource.Facts.RepoIno {
			return nil, nil
		}
	}
	text, ref, commit, _, err := uc.writer.compose(ctx, earlier, uc.writer.clock.Now())
	if err != nil || text == "" || len(text) > work.MaxContinuationBytes || !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
		if uc.log != nil {
			uc.log.WarnContext(ctx, "previous project note unavailable", slog.String("work", source))
		}
		return nil, nil
	}
	if !strings.HasPrefix(ref, "refs/heads/") || !work.ValidNoteCommit(commit) || uc.writer.git == nil {
		ref, commit = "", ""
	} else if tip, ok, e := uc.writer.git.ResolveRef(ctx, repo, ref); e != nil || !ok || !work.ValidNoteCommit(tip) {
		ref, commit = "", ""
	}
	return &continuationNote{sourceID: source, title: work.NoteWorkTitle(earlier), text: text, ref: ref, commit: commit}, nil
}
