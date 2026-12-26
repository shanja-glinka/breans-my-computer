package projectkit

import (
	"cmp"
	"context"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
)

// ProjectNameAllowed excludes private names from all sources, including the job journal and script names.
func (*Kit) ProjectNameAllowed(name string) bool {
	if !workbridgev1.ValidFolderDisplayName(name) || secretName(name) {
		return false
	}
	switch strings.ToLower(name) {
	case ".", "..", ".git", ".breans", ".breans-boxes", ".npmrc", "node_modules", "vendor", ".venv":
		return false
	}
	return true
}

// InspectProject reads the project through the same command table and guarded Git reader used by jobs.
// The two-level inventory may be partial when it runs out of time or names.
func (k *Kit) InspectProject(ctx context.Context, folder string) (workbridgev1.ProjectBrief, error) {
	var p workbridgev1.ProjectBrief
	root, err := os.OpenRoot(folder)
	if err != nil {
		return p, err
	}
	defer func() { _ = root.Close() }()
	dir, err := root.Open(".")
	if err != nil {
		return p, err
	}
	defer func() { _ = dir.Close() }()
	if info, err := root.Lstat(".git"); err == nil && (info.IsDir() || info.Mode().IsRegular()) {
		if err := k.projectHistory(ctx, folder, &p); err != nil {
			return p, err
		}
	}
	walk, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	left := workbridgev1.MaxProjectEntries
	entries, err := stackEntries(dir, &left)
	if err != nil {
		return p, err
	}
	slices.SortFunc(entries, func(a, b os.DirEntry) int { return cmp.Compare(a.Name(), b.Name()) })
	var children view
	for _, e := range entries {
		if left == 0 || walk.Err() != nil || len(p.Parts) == workbridgev1.MaxProjectFacts && len(p.Checks) == workbridgev1.MaxProjectFacts {
			break
		}
		if e.IsDir() && k.ProjectNameAllowed(e.Name()) {
			children.names = append(children.names, e.Name())
			k.projectPart(walk, dir, e.Name(), &left, &p, &children)
		}
	}
	checks := k.projectChecks(walk, dir, ".", k.projectFiles(walk, entries), children)
	p.Checks = append(checks, p.Checks[:min(len(p.Checks), workbridgev1.MaxProjectFacts-len(checks))]...)
	return p, nil
}

func (k *Kit) projectHistory(ctx context.Context, folder string, p *workbridgev1.ProjectBrief) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	prefix, err := k.git(ctx, folder, "rev-parse", "--show-prefix")
	if err != nil || strings.TrimSpace(prefix) != "" {
		return nil
	}
	p.Repo = true
	head, err := k.git(ctx, folder, "rev-parse", "--verify", "--quiet", "HEAD^{commit}")
	p.Commits = err == nil && strings.TrimSpace(head) != ""
	status, err := k.git(ctx, folder, "status", "--porcelain=v1", "-z", "--untracked-files=normal", "--no-renames", "--ignore-submodules=dirty")
	if err != nil {
		return err
	}
	p.Uncommitted = status != ""
	return nil
}

func (k *Kit) projectPart(ctx context.Context, parent *os.File, name string, left *int, p *workbridgev1.ProjectBrief, children *view) {
	dir, err := openStackEntry(parent, name, unix.O_DIRECTORY)
	if err != nil {
		return
	}
	defer func() { _ = dir.Close() }()
	entries, err := stackEntries(dir, left)
	if err != nil {
		return
	}
	files := k.projectFiles(ctx, entries)
	for _, file := range files {
		children.names = append(children.names, name+"/"+file)
	}
	if len(p.Parts) < workbridgev1.MaxProjectFacts {
		part := workbridgev1.ProjectPart{Dir: name, Files: len(files)}
		counts := make(map[string]int)
		for _, file := range files {
			if ctx.Err() != nil {
				break
			}
			ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(file), "."))
			if len(ext) <= 16 && workbridgev1.ValidProjectCommand(ext) && k.ProjectNameAllowed(ext) {
				counts[ext]++
			}
		}
		kinds := slices.SortedFunc(maps.Keys(counts), func(a, b string) int {
			return cmp.Or(cmp.Compare(counts[b], counts[a]), cmp.Compare(a, b))
		})
		part.Kinds = kinds[:min(len(kinds), workbridgev1.MaxProjectKinds)]
		p.Parts = append(p.Parts, part)
	}
	if room := workbridgev1.MaxProjectFacts - len(p.Checks); room > 0 {
		checks := k.projectChecks(ctx, dir, name, files, view{})
		p.Checks = append(p.Checks, checks[:min(room, len(checks))]...)
	}
}

func (k *Kit) projectFiles(ctx context.Context, entries []os.DirEntry) []string {
	var files []string
	for _, e := range entries {
		if ctx.Err() != nil {
			break
		}
		if e.Type().IsRegular() && k.ProjectNameAllowed(e.Name()) {
			files = append(files, e.Name())
		}
	}
	slices.Sort(files)
	return files
}

// projectChecks allows the command table to recognize children such as tests/test*.py but only open direct files.
func (k *Kit) projectChecks(ctx context.Context, dir *os.File, from string, files []string, children view) []workbridgev1.ProjectCheck {
	if ctx.Err() != nil {
		return nil
	}
	v := view{names: files}
	v.has = func(pattern string) bool { return v.file(pattern) != "" || children.file(pattern) != "" }
	v.read = func(name string) ([]byte, error) {
		_, found := slices.BinarySearch(v.names, name)
		if !found || ctx.Err() != nil {
			return nil, fs.ErrNotExist
		}
		return readStackFile(dir, name)
	}
	var checks []workbridgev1.ProjectCheck
	for _, n := range k.called(v) {
		if workbridgev1.ValidProjectCommand(n.name) && k.ProjectNameAllowed(n.name) {
			checks = append(checks, workbridgev1.ProjectCheck{Name: n.name, From: from})
			if len(checks) == workbridgev1.MaxProjectFacts {
				break
			}
		}
	}
	return checks
}
