package workstate

import (
	"context"
	"errors"
	"time"
)

// ErrResultUnavailable reports a result whose changes cannot be read now: the folder or the copy is gone.
var ErrResultUnavailable = errors.New("the result of the work cannot be read now")

// ResultPlace is where the result of a work lies on this computer (D-224 items 5 and 6): the copy of the project the team worked in and the
// folder of the owner the result goes to. No path of it leaves the computer.
type ResultPlace struct {
	WorkID string
	// Copy is the directory of the copy; empty when the copy was taken away and only its branch remains.
	Copy string
	// Branch is the short name of the branch of the copy, BaseCommit the commit the copy started from.
	Branch, BaseCommit string
	// Folder is the folder of the owner the copy was made of.
	Folder string
	// RepoDev and RepoIno are the identity of the repository both belong to.
	RepoDev, RepoIno uint64
}

// ResultView is what git says of the result of a work now. State and Reason are words of the domain (work.Result*).
type ResultView struct {
	State, Reason string
	// Version names exactly this result; a command that was given for another one is refused.
	Version               string
	Files, Added, Removed int
	CanApply, CanReturn   bool
	// Paths are the files Reason speaks of, inside the project, at most MaxResultPaths.
	Paths []string
}

// MaxResultPaths bounds the files a refusal names.
const MaxResultPaths = 20

// ResultStep is the outcome of one transfer or one return: Reason is empty when it was done, and Already tells that it had been done before.
type ResultStep struct {
	Already bool
	Reason  string
	Paths   []string
}

// Kinds of the change of a file in a result.
const (
	ResultFileAdded    = "added"
	ResultFileModified = "modified"
	ResultFileRemoved  = "removed"
	// ResultFileLeftOut is a file of the copy that is not part of the result: it looks like a secret, is too large or is a repository of its own.
	ResultFileLeftOut = "left_out"
)

// ResultFile is one file of a result. Patch is the unified diff of the file, empty for a binary file, for one that looks like a secret and for
// one that did not fit (Truncated).
type ResultFile struct {
	Path, Kind                string
	Added, Removed            int
	Binary, Secret, Truncated bool
	Patch                     string
}

// ResultChanges is the list of the files of a result with their patches, within the bounds of one answer. Total counts every file.
type ResultChanges struct {
	Version string
	Files   []ResultFile
	Total   int
}

// ResultShot is a reduced picture of a page a check of the team looked at.
type ResultShot struct {
	JPEG []byte
	At   time.Time
}

// ResultGit computes, transfers and returns the result of a work through git (D-224 item 6). What was transferred is read from the history of the
// owner's branch each time, so a restart loses nothing. No program of the repository runs, and nothing is sent to a server.
type ResultGit interface {
	// ResultMark is a cheap mark of everything the view rests on but the files of the copy: it changes when the owner's branch, the branch of the
	// copy or an operation of git in the folder does.
	ResultMark(ctx context.Context, p ResultPlace) (string, error)
	// Result computes the result and changes neither folder.
	Result(ctx context.Context, p ResultPlace) (ResultView, error)
	// ApplyResult transfers the result of the version into the current branch of the folder. The changes of the owner that are not saved are never
	// touched: when they are in the way git refuses and the step names the files.
	ApplyResult(ctx context.Context, p ResultPlace, version string) (ResultStep, error)
	// ReturnResult takes the last transfer back with a new commit; what the owner did after it stays.
	ReturnResult(ctx context.Context, p ResultPlace, version string) (ResultStep, error)
	// ResultChanges lists the files of the result; path asks for that one file alone.
	ResultChanges(ctx context.Context, p ResultPlace, path string) (ResultChanges, error)
}

// DesktopOpener opens a folder or a page with the means of the system of this computer.
type DesktopOpener interface {
	Open(ctx context.Context, path string) error
}
