package gitbox

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	slashpath "path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/projectdeps"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

var (
	_ workstate.ChangeReader = (*Git)(nil)
	_ workstate.IndexLocks   = (*Git)(nil)
)

// Bounds of the text ChangesSince returns.
const (
	changesTextMax    = 4 << 10
	changesFilesMax   = 40
	changesCommitsMax = 20
	changesNameMax    = 200
	changesCountMax   = 1 << 20
)

// hiddenName stands for a file whose name is not told.
const hiddenName = "hidden file"

// ChangesSince implements [workstate.ChangeReader]. Everything goes through [Git.InCopy], so nothing of the repository runs.
func (g *Git) ChangesSince(ctx context.Context, dir string, sinceMs int64) (string, error) {
	status, err := g.InCopy(ctx, dir, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--no-renames", "--ignore-submodules=all")
	if err != nil {
		return "", err
	}
	var commits, lines string
	switch _, err := g.InCopy(ctx, dir, "rev-parse", "--verify", "--quiet", "HEAD^{commit}"); {
	case err == nil:
		// The first parents alone: what a merge brought is not the work of the attempt.
		commits, err = g.InCopy(ctx, dir, "log", "--first-parent", "-n", strconv.Itoa(changesCommitsMax+1), "--max-age="+strconv.FormatInt(sinceMs/1000, 10), "--format=%h %s", "HEAD", "--")
		if err != nil {
			return "", err
		}
		if lines, err = g.InCopy(ctx, dir, "diff", "--numstat", "-z", "--no-renames", "--ignore-submodules=all", "HEAD", "--"); err != nil {
			return "", err
		}
	case !errors.Is(err, ErrGit):
		return "", err
	}
	var text changesText
	if list := strings.FieldsFunc(commits, func(r rune) bool { return r == '\n' }); len(list) > 0 {
		text.add("Commits made since then:", list, changesCommitsMax)
	}
	counted := map[string]string{}
	for rec := range strings.SplitSeq(lines, "\x00") {
		if parts := strings.SplitN(rec, "\t", 3); len(parts) == 3 {
			counted[parts[2]] = "+" + parts[0] + " -" + parts[1] + " lines"
			if parts[0] == "-" {
				counted[parts[2]] = "binary"
			}
		}
	}
	installed := projectdeps.Folders(dir)
	var files []string
	for rec := range strings.SplitSeq(status, "\x00") {
		if len(rec) < 4 || projectdeps.Holds(installed, rec[3:]) {
			continue
		}
		if len(files) >= changesFilesMax {
			files = append(files, "")
			continue
		}
		name, kind := rec[3:], "changed"
		switch {
		case rec[:2] == "??":
			kind, counted[name] = "new", countLines(filepath.Join(dir, filepath.FromSlash(name)))
		case strings.Contains(rec[:2], "U"):
			kind = "in conflict"
		case strings.Contains(rec[:2], "D"):
			kind = "deleted"
		case rec[0] == 'A':
			kind = "new"
		}
		shown := name
		if g.hiddenFile(name) {
			shown = hiddenName
		}
		entry := kind + ": " + shown
		if counted[name] != "" {
			entry += " (" + counted[name] + ")"
		}
		files = append(files, entry)
	}
	if len(files) > 0 {
		text.add("Files changed and not committed:", files, changesFilesMax)
	}
	return text.text.String(), nil
}

// changesText is a text that never grows over changesTextMax bytes.
type changesText struct{ text strings.Builder }

// add writes a title and at most limit lines, and says how many did not fit.
func (t *changesText) add(title string, entries []string, limit int) {
	const more = "- and more: 1234567890\n"
	if t.text.Len()+len(title)+1+len(more) > changesTextMax {
		return
	}
	t.text.WriteString(title + "\n")
	for i, entry := range entries {
		entry = "- " + oneLine(entry) + "\n"
		if i >= limit || t.text.Len()+len(entry)+len(more) > changesTextMax {
			fmt.Fprintf(&t.text, "- and more: %d\n", len(entries)-i)
			return
		}
		t.text.WriteString(entry)
	}
}

// oneLine makes a name or a subject written by somebody fit one line.
func oneLine(s string) string {
	s = strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return '?'
		}
		return r
	}, s)
	if len(s) > changesNameMax {
		s = strings.ToValidUTF8(s[:changesNameMax], "") + "…"
	}
	return s
}

// countLines describes the size of a new file that is not known to git; it is empty for one that is not counted.
func countLines(file string) string {
	info, err := os.Lstat(file)
	if err != nil || !info.Mode().IsRegular() || info.Size() > changesCountMax {
		return ""
	}
	raw, err := os.ReadFile(file) //nolint:gosec // a regular file git named inside the folder of the attempt
	if err != nil {
		return ""
	}
	text := string(raw)
	if strings.Contains(text, "\x00") {
		return "binary"
	}
	n := strings.Count(text, "\n")
	if text != "" && !strings.HasSuffix(text, "\n") {
		n++
	}
	return strconv.Itoa(n) + " lines"
}

// hiddenFile reports a file the readers of a project do not see: one that looks like a secret here, or one the sandbox closes by its name.
func (g *Git) hiddenFile(file string) bool {
	if g.secretFile(file) {
		return true
	}
	globs := orchestration.WorkspaceSecretGlobs()
	for segment := range strings.SplitSeq(strings.ToLower(file), "/") {
		if slices.ContainsFunc(globs, func(glob string) bool { ok, _ := slashpath.Match(glob, segment); return ok }) {
			return true
		}
	}
	return false
}

// ResumableChildHead implements [workstate.ProjectBoxDisk]. [Git.CleanProjectChildHead] stays the rule for a first attempt. The index is put back to
// the commit, because [Git.SnapshotProjectBox] takes the files of the checkout alone and refuses an index somebody else prepared.
func (g *Git) ResumableChildHead(ctx context.Context, parent, key string) (string, error) {
	reg, err := g.projectRegistration(ctx, parent, key)
	if err != nil {
		return "", err
	}
	tip, err := g.idleChildTip(ctx, reg)
	if err != nil {
		return "", err
	}
	if clean, err := g.cleanProjectTree(ctx, reg.path); err != nil {
		return "", err
	} else if clean {
		return tip, nil
	}
	if _, err := g.runProject(ctx, reg.path, "read-tree", tip); err != nil {
		return "", err
	}
	return tip, nil
}

// idleChildTip is childTip for a child in which no operation of git is open. A rebase takes the branch away from the checkout, so the operation is
// looked for before the registration is proved.
func (g *Git) idleChildTip(ctx context.Context, reg projectRegistration) (string, error) {
	if busy, err := g.operationIn(ctx, reg.path); err != nil {
		return "", err
	} else if busy {
		return "", workstate.ErrProjectBoxDirty
	}
	return reg.childTip(ctx, g)
}

// indexLockAge is how old the lock of an index must be to belong to a git that is gone: no command of git the team or an editor runs keeps it so long.
const indexLockAge = 30 * time.Second

// ClearIndexLock implements [workstate.IndexLocks].
func (g *Git) ClearIndexLock(ctx context.Context, dir string) (busy bool, err error) {
	id, err := g.Identify(ctx, dir)
	if err != nil {
		return false, err
	}
	lock := filepath.Join(id.GitDir, "index.lock")
	info, err := os.Lstat(lock)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, err
	case !info.Mode().IsRegular():
		return false, fmt.Errorf("gitbox: the lock of an index is not a file")
	case time.Since(info.ModTime()) < indexLockAge:
		return true, nil
	}
	if err := os.Remove(lock); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	return false, nil
}

// operationIn reports an operation of git that is open in a copy, or that holds its index.
func (g *Git) operationIn(ctx context.Context, dir string) (bool, error) {
	id, err := g.Identify(ctx, dir)
	if err != nil {
		return false, err
	}
	if open, err := operationOpen(id.GitDir); err != nil || open {
		return open, err
	}
	switch _, err := os.Lstat(filepath.Join(id.GitDir, "index.lock")); {
	case err == nil:
		return true, nil
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	default:
		return false, err
	}
}
