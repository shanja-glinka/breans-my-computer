package worknote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/safefile"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// Names and bounds of the directory of the notes.
const (
	// GitDirName is the directory of the notes inside the common git directory of a repository.
	GitDirName = "breans"
	// FolderDirName is the directory of the notes inside a folder that is no repository.
	FolderDirName = ".breans"
	// ContinuationsFile records which work continued the note of which, as a hint for the window of the owner.
	ContinuationsFile = "continuations.json"
	// MaxCandidates is how many notes a listing returns.
	MaxCandidates = 5
	// maxNames bounds the entries of the directory a listing reads.
	maxNames = 200
	// maxContinuationsBytes and maxContinuationEntries bound the file of continuations a reader accepts and a writer keeps.
	maxContinuationsBytes  = 256 << 10
	maxContinuationEntries = 1000
	noteFileMode           = 0o600
	noteDirMode            = 0o700
	// IgnoreFile keeps the directory of the notes of a folder that is no repository out of git: when the agents of a work or the owner make the
	// folder a repository later and commit all of it, the notes and the records next to them stay out of the project (live check of 17 November,
	// defect 3). It lies inside that directory, so the .gitignore of the owner's project is never touched, and its pattern ignores the file itself.
	IgnoreFile = ".gitignore"
	// ignoreText is the text of IgnoreFile: every name of the directory.
	ignoreText      = "# Written by Breans: the notes of the works of this folder are no part of the project.\n*\n"
	noteFilePattern = "^work-([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})\\.md$"
)

var noteFileRe = regexp.MustCompile(noteFilePattern)

// FileName returns the name of the note of a work.
func FileName(workID string) string { return "work-" + workID + ".md" }

// Candidate is a note of an earlier work found in a folder, as the window of the owner shows it.
type Candidate = workstate.NoteCandidate

var _ workstate.NoteBook = (*Notes)(nil)

// Branch states of a candidate, the words of the port.
const (
	BranchNone    = workstate.NoteBranchNone
	BranchOK      = workstate.NoteBranchOK
	BranchMissing = workstate.NoteBranchMissing
	BranchInvalid = workstate.NoteBranchInvalid
)

// Notes reads and writes the notes of the folders of this computer. git is the read side of the git program; nil makes every folder a
// folder without a repository.
type Notes struct {
	git workstate.RepoGit
	now func() time.Time
}

// New returns the notes of this computer over git, with now as its clock.
func New(git workstate.RepoGit, now func() time.Time) *Notes {
	if now == nil {
		now = time.Now
	}
	return &Notes{git: git, now: now}
}

// place returns the directory that holds the notes of the folder: where it lies (parent) and its name, and whether the folder is a repository.
func (n *Notes) place(ctx context.Context, folder string) (parent, name string, repo bool, err error) {
	if n.git != nil {
		common, ok, err := n.git.CommonDir(ctx, folder)
		if err != nil {
			return "", "", false, fmt.Errorf("worknote: the repository of the folder could not be read")
		}
		if ok {
			return common, GitDirName, true, nil
		}
	}
	return folder, FolderDirName, false, nil
}

// open opens the directory of the notes of the folder, making it (mode 0700) when create is set. A link in place of the directory, or of
// anything on the way from the pinned parent, is refused.
func (n *Notes) open(ctx context.Context, folder string, create bool) (*safefile.Dir, bool, error) {
	parent, name, repo, err := n.place(ctx, folder)
	if err != nil {
		return nil, false, err
	}
	d, err := openIn(ctx, parent, name, create)
	return d, repo, err
}

// openIn opens the directory name under the pinned parent, making it (mode 0700) when create is set; a link on the way is refused.
func openIn(ctx context.Context, parent, name string, create bool) (*safefile.Dir, error) {
	pd, err := safefile.Open(ctx, parent)
	if err != nil {
		return nil, err
	}
	defer func() { _ = pd.Close() }()
	if create {
		if ok, err := pd.Exists(ctx, name); err != nil {
			return nil, err
		} else if !ok {
			if err := pd.Mkdir(ctx, name, noteDirMode); err != nil && !errors.Is(err, fs.ErrExist) {
				return nil, err
			}
		}
	}
	return pd.Subdir(ctx, name)
}

// Write puts the note text of the work into the directory of the notes of the folder. It is the one writer of the file work-<id>.md.
func (n *Notes) Write(ctx context.Context, folder, workID, text string) error {
	if !work.ValidNoteID(workID) || len(text) > work.MaxNoteBytes {
		return errors.New("worknote: not a note")
	}
	d, repo, err := n.open(ctx, folder, true)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	if !repo {
		if err := keepOutOfGit(ctx, d); err != nil {
			return err
		}
	} else if legacy, err := openIn(ctx, folder, FolderDirName, false); err == nil {
		// A directory of notes written while the folder was no repository stays in its tree: it is kept out of git too. Its absence, or a
		// link in its place, leaves the note of the repository to be written as before.
		_ = keepOutOfGit(ctx, legacy)
		_ = legacy.Close()
	}
	return d.Replace(ctx, FileName(workID), []byte(text), noteFileMode)
}

// keepOutOfGit writes IgnoreFile into the directory of the notes d when it holds none; a file the owner put there is kept as it is.
func keepOutOfGit(ctx context.Context, d *safefile.Dir) error {
	ok, err := d.Exists(ctx, IgnoreFile)
	if err != nil || ok {
		return err
	}
	return d.Replace(ctx, IgnoreFile, []byte(ignoreText), noteFileMode)
}

// WriteCommon is Write for a work whose copy of the folder is gone (released): the note goes into the directory of the notes of the common git
// directory of the repository, which the caller has proven to be the repository of the resource of the work. No directory of the copy is touched.
func (n *Notes) WriteCommon(ctx context.Context, commonDir, workID, text string) error {
	if !work.ValidNoteID(workID) || len(text) > work.MaxNoteBytes || !filepath.IsAbs(commonDir) {
		return errors.New("worknote: not a note")
	}
	d, err := openIn(ctx, commonDir, GitDirName, true)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return d.Replace(ctx, FileName(workID), []byte(text), noteFileMode)
}

// Read returns the checked header and the whole text of the note of a work, and the branch check of its header against the repository of
// the folder. A note that fails any check of the contract of untrusted reading is an error.
func (n *Notes) Read(ctx context.Context, folder, workID string) (cand Candidate, text string, err error) {
	if !work.ValidNoteID(workID) {
		return Candidate{}, "", errors.New("worknote: not a note")
	}
	d, repo, err := n.open(ctx, folder, false)
	if err != nil {
		return Candidate{}, "", err
	}
	defer func() { _ = d.Close() }()
	return n.readOne(ctx, d, folder, repo, workID, nil)
}

// readOne reads one note file of the pinned directory: the name is the one form, the size is checked before the read, the header is checked
// and its id equals the id of the name, and the branch is judged by git.
func (n *Notes) readOne(ctx context.Context, d *safefile.Dir, folder string, repo bool, workID string, successors map[string]string) (cand Candidate, text string, err error) {
	raw, err := d.Read(ctx, FileName(workID), work.MaxNoteBytes)
	if err != nil {
		return Candidate{}, "", err
	}
	text = string(raw)
	h, _, err := work.ParseNote(text)
	if err != nil {
		return Candidate{}, "", err
	}
	if h.ID != workID {
		return Candidate{}, "", errors.New("worknote: the id in the header is not the id in the name")
	}
	c := Candidate{ID: h.ID, Title: h.Title, State: h.State, Ref: h.Ref, Commit: h.Commit, UpdatedAt: h.UpdatedAt, LastSeq: h.LastSeq, Tasks: h.Tasks, BranchState: BranchNone, ContinuedBy: successors[workID]}
	if h.Ref != "" {
		c.BranchState, c.Tip = n.judgeBranch(ctx, folder, repo, h)
	}
	return c, text, nil
}

// judgeBranch checks the branch of a header by git: a name git accepts, a branch that exists, and a commit of the note that is the tip or its ancestor.
func (n *Notes) judgeBranch(ctx context.Context, folder string, repo bool, h work.NoteHeader) (state, tip string) {
	if !repo || n.git == nil {
		return BranchMissing, ""
	}
	if ok, err := n.git.ValidRef(ctx, folder, h.Ref); err != nil || !ok {
		return BranchInvalid, ""
	}
	tip, ok, err := n.git.ResolveRef(ctx, folder, h.Ref)
	switch {
	case err != nil:
		return BranchInvalid, ""
	case !ok:
		return BranchMissing, ""
	}
	if h.Commit != tip {
		if anc, err := n.git.IsAncestor(ctx, folder, h.Commit, tip); err != nil || !anc {
			return BranchInvalid, ""
		}
	}
	return BranchOK, tip
}

// continuationsFile is the file of continuations as it is written.
type continuationsFile struct {
	Version int                 `json:"v"`
	Entries []continuationEntry `json:"entries"`
}

// continuationEntry records that the work To continued the note of the work From.
type continuationEntry struct {
	From string `json:"from"`
	To   string `json:"to"`
	At   string `json:"at"`
}

// readContinuations reads the file of continuations as a hint: an absent, oversized or malformed file is an empty one.
func readContinuations(ctx context.Context, d *safefile.Dir) continuationsFile {
	raw, err := d.Read(ctx, ContinuationsFile, maxContinuationsBytes)
	if err != nil {
		return continuationsFile{Version: 1}
	}
	var f continuationsFile
	if json.Unmarshal(raw, &f) != nil || f.Version != 1 {
		return continuationsFile{Version: 1}
	}
	return f
}

// RecordContinuation appends to continuations.json that the work to continued the note of the work from. It is the creating core that writes
// it; the core that keeps the older note never touches this file.
func (n *Notes) RecordContinuation(ctx context.Context, folder, from, to string) error {
	if !work.ValidNoteID(from) || !work.ValidNoteID(to) {
		return errors.New("worknote: not a note")
	}
	d, _, err := n.open(ctx, folder, true)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	f := readContinuations(ctx, d)
	for _, e := range f.Entries {
		if e.From == from && e.To == to {
			return nil
		}
	}
	f.Entries = append(f.Entries, continuationEntry{From: from, To: to, At: n.now().UTC().Format(time.RFC3339)})
	if len(f.Entries) > maxContinuationEntries {
		f.Entries = f.Entries[len(f.Entries)-maxContinuationEntries:]
	}
	raw, err := json.Marshal(f)
	if err != nil {
		return err
	}
	return d.Replace(ctx, ContinuationsFile, raw, noteFileMode)
}

// Candidates lists the notes of earlier works in the folder, newest first by the time in their header, at most MaxCandidates, without the
// note of the work exclude (the work being created). A file that fails the contract of reading is skipped, never shown. A folder without a
// directory of notes has none.
func (n *Notes) Candidates(ctx context.Context, folder, exclude string) ([]Candidate, error) {
	d, repo, err := n.open(ctx, folder, false)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, safefile.ErrNotDirectory) {
			return nil, nil
		}
		return nil, err
	}
	defer func() { _ = d.Close() }()
	names, err := d.Names(ctx)
	if err != nil {
		return nil, err
	}
	successors := map[string]string{}
	for _, e := range readContinuations(ctx, d).Entries {
		if work.ValidNoteID(e.From) && work.ValidNoteID(e.To) {
			successors[e.From] = e.To
		}
	}
	slices.Sort(names)
	var out []Candidate
	for i, name := range names {
		if i >= maxNames {
			break
		}
		m := noteFileRe.FindStringSubmatch(name)
		if len(m) != 2 || m[1] == exclude {
			continue
		}
		c, _, err := n.readOne(ctx, d, folder, repo, m[1], successors)
		if err != nil {
			continue
		}
		out = append(out, c)
	}
	slices.SortFunc(out, func(a, b Candidate) int {
		switch {
		case a.UpdatedAt.After(b.UpdatedAt):
			return -1
		case b.UpdatedAt.After(a.UpdatedAt):
			return 1
		}
		return strings.Compare(a.ID, b.ID)
	})
	if len(out) > MaxCandidates {
		out = out[:MaxCandidates]
	}
	return out, nil
}
