package workruntime

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"
)

// Bounds of the folder picker (IMPL-070, D-127).
const (
	// MaxBrowseEntries bounds the directories one listing returns; More tells that others matched.
	MaxBrowseEntries = 50
	// maxFolderNameBytes bounds the name of a directory the picker creates or lists.
	maxFolderNameBytes = 255
)

// Reasons a listing or a new directory is refused besides the reasons of CheckFolder. Like them, a reason is a fixed word
// and never carries a path.
const (
	FolderBadName    = "bad_name"
	FolderExists     = "already_exists"
	FolderOutside    = "outside_home"
	FolderUnreadable = "unreadable"
)

// BrowseRequest is what a person typed into the path line of the folder picker for a work, as a shell path: "" is the
// home directory, a leading "~" stands for it, and the last segment may be the start of a name.
type BrowseRequest struct {
	WorkID string
	Input  string
}

// BrowseEntry is one directory of a listing. Reason is empty when the directory may be the folder of the work and a
// reason of CheckFolder otherwise. Repo tells that it holds a git repository and Docs names the instruction files found
// at its root (IMPL-070, D-127), so a person sees a project before choosing it.
type BrowseEntry struct {
	Name   string
	Reason string
	Repo   bool
	Docs   []string
}

// BrowseResult is a listing of the folder picker: Dir is the directory whose children are listed, Current describes Dir
// itself, Prefix is the start of a name the request ended with, and Entries are the child directories whose name starts
// with Prefix, in name order. The paths in it are shown to the owner of the computer who asked; nothing of it is stored.
type BrowseResult struct {
	Dir     string
	Current BrowseEntry
	Prefix  string
	Entries []BrowseEntry
	More    bool
}

// BrowseFolder lists directories for the folder picker of a work (IMPL-070, D-127): the completion of a typed path, as a
// shell completes `cd`. It lists only inside the home directory of the user, which is where a work folder may lie
// (CheckFolder), and it never lists a protected directory, so the picker cannot be used to look around the directories of
// the CLIs and of the credentials. Every entry carries the answer of CheckFolder for it, so the picker offers only what a
// choice would accept.
type BrowseFolder struct {
	folders FolderChooser
	policy  FolderPolicy
}

// NewBrowseFolder wires the scenario to the folder store, which knows the folders of the other works, and to the policy
// of the check.
func NewBrowseFolder(folders FolderChooser, policy FolderPolicy) *BrowseFolder {
	return &BrowseFolder{folders: folders, policy: policy}
}

// Execute lists the directories the request names. A request outside the home directory, inside a protected directory or
// naming a directory that cannot be read is a *FolderError.
func (uc *BrowseFolder) Execute(ctx context.Context, req BrowseRequest) (BrowseResult, error) {
	dir, prefix, err := uc.split(req.Input)
	if err != nil {
		return BrowseResult{}, err
	}
	others, err := uc.folders.OtherFolders(ctx, req.WorkID)
	if err != nil {
		return BrowseResult{}, err
	}
	listed, err := os.ReadDir(dir)
	if err != nil {
		return BrowseResult{}, &FolderError{Reason: FolderUnreadable}
	}
	out := BrowseResult{Dir: dir, Prefix: prefix, Current: uc.entry(dir, filepath.Base(dir), others)}
	fold := strings.ToLower(prefix)
	for _, e := range listed {
		name := e.Name()
		if !e.IsDir() || len(name) > maxFolderNameBytes || !utf8.ValidString(name) {
			// A symbolic link is not followed here: the folder of a work is a real directory, and a link is typed in full.
			continue
		}
		if !strings.HasPrefix(strings.ToLower(name), fold) || (prefix == "" && strings.HasPrefix(name, ".")) {
			continue
		}
		if uc.protected(filepath.Join(dir, name)) {
			continue
		}
		if len(out.Entries) == MaxBrowseEntries {
			out.More = true
			break
		}
		out.Entries = append(out.Entries, uc.entry(filepath.Join(dir, name), name, others))
	}
	return out, nil
}

// split resolves the typed path into the directory to list and the start of a name. A path that ends with a separator,
// and a path that names a directory, lists that directory; any other path lists its parent with its last segment as the
// start of a name.
func (uc *BrowseFolder) split(input string) (dir, prefix string, err error) {
	if uc.policy.HomeUnknown || uc.policy.Home == "" {
		return "", "", &FolderError{Reason: FolderNoHome}
	}
	if len(input) > maxFolderPathBytes || !utf8.ValidString(input) || strings.ContainsRune(input, 0) {
		return "", "", &FolderError{Reason: FolderNotAbsolute}
	}
	path := strings.TrimSpace(input)
	switch {
	case path == "" || path == "~":
		path = uc.policy.Home + string(filepath.Separator)
	case strings.HasPrefix(path, "~/"):
		// The typed text is appended as it is, not joined: joining cleans the path and loses its last segment.
		path = uc.policy.Home + string(filepath.Separator) + path[2:]
	case !filepath.IsAbs(path):
		// A relative path is read from the home directory, where a person starts.
		path = uc.policy.Home + string(filepath.Separator) + path
	}
	dir, prefix = filepath.Clean(path), ""
	// The last segment is read from the typed text, before the path is cleaned: a lone "." is the start of a hidden name,
	// which cleaning would drop, and ".." is the parent directory.
	if last := path[strings.LastIndexByte(path, filepath.Separator)+1:]; last != "" && last != ".." {
		if info, statErr := os.Stat(dir); last == "." || statErr != nil || !info.IsDir() {
			dir, prefix = filepath.Clean(path[:len(path)-len(last)]), last
		}
	}
	realDir, evalErr := filepath.EvalSymlinks(dir)
	if evalErr != nil {
		return "", "", &FolderError{Reason: FolderNotFound}
	}
	if rel := overlapping(realDir, resolved(uc.policy.Home)); rel != overlapEqual && rel != overlapInside {
		return "", "", &FolderError{Reason: FolderOutside}
	}
	if uc.protected(realDir) {
		return "", "", &FolderError{Reason: FolderProtected}
	}
	return realDir, prefix, nil
}

// protected reports whether dir equals or lies in a protected directory.
func (uc *BrowseFolder) protected(dir string) bool {
	return slices.ContainsFunc(uc.policy.Protected, func(p string) bool {
		rel := overlapping(dir, resolved(p))
		return rel == overlapEqual || rel == overlapInside
	})
}

// entry describes one directory: whether it may be the folder of the work and what marks it as a project.
func (uc *BrowseFolder) entry(dir, name string, others []string) BrowseEntry {
	e := BrowseEntry{Name: name}
	if _, err := CheckFolder(dir, uc.policy, others); err != nil {
		e.Reason = FolderNotFound
		if fe, ok := errAsFolder(err); ok {
			e.Reason = fe.Reason
		}
	}
	if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
		e.Repo = true
	}
	for _, doc := range repoDocNames() {
		if info, err := os.Lstat(filepath.Join(dir, doc)); err == nil && info.Mode().IsRegular() {
			e.Docs = append(e.Docs, doc)
		}
	}
	return e
}

// errAsFolder returns err as a *FolderError.
func errAsFolder(err error) (*FolderError, bool) {
	fe, ok := err.(*FolderError) //nolint:errorlint // CheckFolder returns the error itself, never wrapped
	return fe, ok
}

// CreateRequest names a new directory for the folder of a work: Parent is an existing directory, as BrowseResult.Dir
// names it, and Name is one new name inside it.
type CreateRequest struct {
	WorkID string
	Parent string
	Name   string
}

// CreateFolder makes one new directory for the folder picker (IMPL-070, D-127) and returns its real path. Only one level
// is created, inside the home directory of the user and outside every protected directory; an existing name is refused, so
// nothing a person has is ever changed. The new directory then passes CheckFolder like any chosen folder.
type CreateFolder struct {
	folders FolderChooser
	policy  FolderPolicy
}

// NewCreateFolder wires the scenario to the folder store and to the policy of the check.
func NewCreateFolder(folders FolderChooser, policy FolderPolicy) *CreateFolder {
	return &CreateFolder{folders: folders, policy: policy}
}

// Execute creates the directory. A refusal is a *FolderError and nothing is created.
func (uc *CreateFolder) Execute(ctx context.Context, req CreateRequest) (string, error) {
	name := req.Name
	if name == "" || name == "." || name == ".." || len(name) > maxFolderNameBytes || !utf8.ValidString(name) ||
		strings.ContainsAny(name, "/\\\x00") || strings.TrimSpace(name) != name {
		return "", &FolderError{Reason: FolderBadName}
	}
	browse := BrowseFolder{folders: uc.folders, policy: uc.policy}
	parent, prefix, err := browse.split(req.Parent + string(filepath.Separator))
	if err != nil {
		return "", err
	}
	if prefix != "" {
		return "", &FolderError{Reason: FolderNotFound}
	}
	others, err := uc.folders.OtherFolders(ctx, req.WorkID)
	if err != nil {
		return "", err
	}
	target := filepath.Join(parent, name)
	if err := os.Mkdir(target, 0o750); err != nil {
		if os.IsExist(err) {
			return "", &FolderError{Reason: FolderExists}
		}
		return "", &FolderError{Reason: FolderUnreadable}
	}
	realPath, err := CheckFolder(target, uc.policy, others)
	if err != nil {
		// The directory was made by this call and is empty, so taking it back loses nothing.
		_ = os.Remove(target)
		return "", err
	}
	return realPath, nil
}
