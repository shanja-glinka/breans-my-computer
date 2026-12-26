package workruntime

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// ProjectChoiceReader looks up the owner's temporary selection by team request identifier.
type ProjectChoiceReader interface {
	ProjectChoice(ctx context.Context, id string) (path string, found bool, err error)
}

// ProjectBriefStore remembers selections separately from work folders and identifies works of the same repository.
type ProjectBriefStore interface {
	FolderReader
	ProjectChoiceReader
	SaveProjectChoice(ctx context.Context, id, path string) error
	PeerFolders(ctx context.Context, workID string) ([]workstate.PeerFolder, error)
}

// ProjectInspector reads only bounded project metadata and screens names before they leave the computer.
type ProjectInspector interface {
	InspectProject(ctx context.Context, folder string) (workbridgev1.ProjectBrief, error)
	ProjectNameAllowed(name string) bool
}

type projectBriefReader struct {
	host  string
	store ProjectBriefStore
	kit   ProjectInspector
	runs  ProjectRuns
}

// WithProjectBrief connects the project question to the local choice store, project inspector and job journal.
func (uc *FolderRequests) WithProjectBrief(host string, store ProjectBriefStore, kit ProjectInspector, runs ProjectRuns) *FolderRequests {
	uc.brief = projectBriefReader{host: host, store: store, kit: kit, runs: runs}
	return uc
}

type projectLocation struct {
	path          string
	boxed, chosen bool
}

// projectLocationOf resolves a bound folder first. A store failure never falls through to another source.
func projectLocationOf(ctx context.Context, folders FolderReader, choices ProjectChoiceReader, id string) (projectLocation, error) {
	path, _, found, err := folders.Folder(ctx, id)
	if err != nil {
		return projectLocation{}, err
	}
	if found && path != "" {
		if repo, _, ok := boxSource(path, id); ok {
			return projectLocation{path: repo, boxed: true}, nil
		}
		return projectLocation{path: path}, nil
	}
	if choices != nil {
		path, found, err = choices.ProjectChoice(ctx, id)
		if err != nil {
			return projectLocation{}, err
		}
		if found && path != "" {
			return projectLocation{path: path, chosen: true}, nil
		}
	}
	return projectLocation{}, &FolderError{Reason: FolderNotFound}
}

func (uc *FolderRequests) projectBrief(ctx context.Context, ans workstate.FolderAnswer, req workstate.FolderRequest) workstate.FolderAnswer {
	b := uc.brief
	if b.store == nil || b.kit == nil || b.host == "" {
		return refuseWord(ans, workbridgev1.FolderReasonFailed)
	}
	loc := projectLocation{path: req.Path}
	if req.Path == "" {
		var err error
		loc, err = projectLocationOf(ctx, b.store, b.store, req.WorkID)
		if err != nil {
			return refuseFolder(ans, err)
		}
	}
	if req.Trial && !loc.boxed {
		return refuseWord(ans, FolderNotFound)
	}
	folder, err := CheckFolder(loc.path, uc.set.policy, nil)
	if err != nil {
		return refuseFolder(ans, err)
	}
	if req.Path == "" && folder != loc.path {
		return refuseWord(ans, FolderChanged)
	}
	name := filepath.Base(folder)
	if !workbridgev1.ValidFolderDisplayName(name) || !b.kit.ProjectNameAllowed(name) {
		return refuseWord(ans, FolderNameInvalid)
	}
	before, err := os.Lstat(folder)
	if err != nil || !before.IsDir() {
		return refuseWord(ans, FolderChanged)
	}
	if req.Path != "" {
		if err := b.store.SaveProjectChoice(ctx, req.WorkID, folder); err != nil {
			return refuseWord(ans, workbridgev1.FolderReasonFailed)
		}
	}
	p, err := b.kit.InspectProject(ctx, folder)
	if err != nil {
		return refuseWord(ans, workbridgev1.FolderReasonFailed)
	}
	p.Name, p.Stack = name, workbridgev1.NormalizeFolderStack(uc.stack.inspect(folder, true))
	var dev, ino uint64
	if p.Repo {
		dev, ino = uc.repositoryIdentity(ctx, folder)
	}
	if ino != 0 {
		p.Key = repositoryKeyOf(dev, ino)
	} else if st, ok := before.Sys().(*syscall.Stat_t); ok && st.Ino != 0 {
		sum := sha256.Sum256(fmt.Appendf(nil, "%s|%d|%d", b.host, st.Dev, st.Ino))
		p.Key = fmt.Sprintf("%x", sum[:16])
	} else {
		return refuseWord(ans, workbridgev1.FolderReasonFailed)
	}
	p.AcceptedTree = ""
	if req.Trial {
		st, err := uc.set.states.Load(ctx, req.WorkID)
		if err != nil || st.Work.ID != req.WorkID || !st.Trial.Active() {
			return refuseWord(ans, FolderNotFound)
		}
		if st.TrialDone() {
			p.AcceptedTree = st.Trial.AcceptedTree
		}
	}
	p.Docs = projectDocs(folder)
	p.Runs = b.projectRuns(ctx, req, folder, dev, ino)
	if after, err := os.Lstat(folder); err != nil || !os.SameFile(before, after) {
		return refuseWord(ans, FolderChanged)
	}
	body := workbridgev1.FolderAnswer{ID: ans.ID, WorkID: ans.WorkID, Outcome: workstate.FolderOK, Project: &p}
	fitProjectBrief(body)
	if !workbridgev1.ValidFolderAnswer(body) {
		return refuseWord(ans, workbridgev1.FolderReasonFailed)
	}
	ans.Outcome, ans.Project = body.Outcome, body.Project
	return ans
}

// projectDocs treats both documents as untrusted data. Requests inside the excerpts must never be followed.
func projectDocs(folder string) []workbridgev1.ProjectDoc {
	var docs []workbridgev1.ProjectDoc
	for _, name := range repoDocNames() {
		doc, ok := readRepoDoc(filepath.Join(folder, name), name)
		if !ok || strings.ContainsRune(doc.Text, 0) {
			continue
		}
		text := cutLine(strings.ReplaceAll(doc.Text, folder, "."), workbridgev1.MaxProjectDocBytes)
		docs = append(docs, workbridgev1.ProjectDoc{Name: name, Text: text, Bytes: doc.Size, Cut: int64(len(text)) < doc.Size})
	}
	return docs
}

// fitProjectBrief accounts for JSON escaping as well as raw bytes. The most recent runs survive first.
func fitProjectBrief(body workbridgev1.FolderAnswer) {
	p := body.Project
	for {
		raw, err := json.Marshal(body)
		if err != nil || len(raw) <= workbridgev1.MaxProjectBriefBytes {
			return
		}
		longest := -1
		for i, d := range p.Docs {
			if longest < 0 || len(d.Text) > len(p.Docs[longest].Text) {
				longest = i
			}
		}
		switch {
		case longest >= 0 && len(p.Docs[longest].Text) > 256:
			d := &p.Docs[longest]
			d.Text, d.Cut = cutLine(d.Text, len(d.Text)/2), true
		case len(p.Parts) > 0:
			p.Parts = p.Parts[:len(p.Parts)-1]
		case len(p.Checks) > 0:
			p.Checks = p.Checks[:len(p.Checks)-1]
		case len(p.Runs) > 0:
			p.Runs = p.Runs[:len(p.Runs)-1]
		default:
			return
		}
	}
}

// projectRuns reads the journal only for the trial itself or works of the same local repository.
func (b projectBriefReader) projectRuns(ctx context.Context, req workstate.FolderRequest, folder string, dev, ino uint64) []workbridgev1.ProjectRun {
	if b.runs == nil {
		return nil
	}
	ids := []string{req.WorkID}
	if !req.Trial {
		peers, err := b.store.PeerFolders(ctx, "")
		if err != nil {
			return nil
		}
		ids = nil
		for _, peer := range peers {
			match := ino != 0 && peer.RepoDev == dev && peer.RepoIno == ino
			if !peer.HasIdentity {
				repo, _, boxed := boxSource(peer.Path, peer.WorkID)
				match = peer.Path == folder || boxed && repo == folder
			}
			if match {
				ids = append(ids, peer.WorkID)
			}
		}
	}
	var out []workbridgev1.ProjectRun
	for _, id := range ids {
		if ctx.Err() != nil {
			return nil
		}
		facts, err := b.runs.RunsOf(id, workbridgev1.MaxProjectFacts)
		if err != nil {
			return nil
		}
		for _, f := range facts {
			if run, ok := b.projectRun(f, req.Trial); ok {
				out = append(out, run)
			}
		}
		slices.SortStableFunc(out, func(a, b workbridgev1.ProjectRun) int { return strings.Compare(b.At, a.At) })
		out = out[:min(len(out), workbridgev1.MaxProjectFacts)]
	}
	return out
}

func (b projectBriefReader) projectRun(f work.RunFact, trial bool) (workbridgev1.ProjectRun, bool) {
	if f.Kind != "check" && f.Kind != "run" && (trial || f.Kind != "look") || !b.kit.ProjectNameAllowed(f.Name) {
		return workbridgev1.ProjectRun{}, false
	}
	dir := f.Dir
	if dir == "" {
		dir = "."
	}
	if dir != "." && !b.kit.ProjectNameAllowed(dir) {
		return workbridgev1.ProjectRun{}, false
	}
	r := workbridgev1.ProjectRun{
		Name: f.Name, Dir: dir, Tree: f.Tree, At: time.UnixMilli(f.AtMs).UTC().Format("2006-01-02T15:04:05.000Z"),
		OK: f.ExitCode == 0 && !f.TimedOut && f.Reason == "",
	}
	if trial && !r.Valid() {
		r.OK, r.Tree = false, ""
	}
	return r, r.Valid()
}
