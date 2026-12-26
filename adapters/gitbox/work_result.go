package gitbox

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	slashpath "path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/projectdeps"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

var _ workstate.ResultGit = (*Git)(nil)

// The transfer of the result of a work into the folder of its owner (D-224 item 6). The merge is computed on objects alone (git merge-tree), and the
// folder is moved by one fast-forward, which git refuses by itself when files the owner did not save are in the way. A transfer and a return are
// commits on the owner's branch that name the work in their message, so what was done is read from the history and survives any restart.
const (
	resultMergeTimeout = 10 * time.Minute
	resultFileMax      = 100 << 20

	trailerWork     = "Breans-Work: "
	trailerChange   = "Breans-Change: "
	trailerResult   = "Breans-Result: "
	trailerBase     = "Breans-Base: "
	trailerReturned = "Breans-Returned: "

	changeApply  = "apply"
	changeReturn = "return"
)

// resultIdentity is the author of the commits this program makes in the folder of the owner.
var resultIdentity = []string{ //nolint:gochecknoglobals // a constant list of variables, never written
	"GIT_AUTHOR_NAME=Breans", "GIT_AUTHOR_EMAIL=noreply@breans.local", "GIT_COMMITTER_NAME=Breans", "GIT_COMMITTER_EMAIL=noreply@breans.local",
}

// WithSecrets adds the rule that names the files whose content is never shown and never taken from the copy by itself. It returns the receiver.
func (g *Git) WithSecrets(secret func(path string) bool) *Git {
	g.secret = secret
	return g
}

// secretFile reports a path that looks like a secret. The sample of a settings file, such as .env.example, is made to be shared, and a source
// file such as credentials.ts is the project itself.
func (g *Git) secretFile(file string) bool {
	if dir, name := slashpath.Split(file); sampleFile(strings.ToLower(name)) || sourceFile(strings.ToLower(name)) {
		if file = strings.TrimSuffix(dir, "/"); file == "" {
			return false
		}
	}
	for segment := range strings.SplitSeq(file, "/") {
		if privateSegment(strings.ToLower(segment)) {
			return true
		}
	}
	return g.secret != nil && g.secret(file)
}

func sampleFile(name string) bool {
	return strings.HasPrefix(name, ".env") && slices.ContainsFunc([]string{".example", ".sample", ".template", ".dist"}, func(end string) bool { return strings.HasSuffix(name, end) })
}

func sourceFile(name string) bool {
	return !strings.HasPrefix(name, ".") && slices.Contains([]string{".ts", ".tsx", ".js", ".jsx", ".mjs", ".vue", ".svelte", ".go", ".py", ".rb", ".php", ".java", ".kt", ".swift", ".rs", ".cs", ".css", ".html", ".md"}, slashpath.Ext(name))
}

// resultRun is one question about the result of a work: the options that keep every program of the repository from running.
type resultRun struct {
	g       *Git
	p       workstate.ResultPlace
	safe    []string
	filters []string
	// drivers tells that the repository names a merge program of its own.
	drivers bool
}

// openResult reads the settings of the folder and of the copy and turns off what they would run: the filters of files, the hooks of the settings.
func (g *Git) openResult(ctx context.Context, p workstate.ResultPlace) (*resultRun, error) {
	r := &resultRun{g: g, p: p}
	for _, dir := range []string{p.Folder, p.Copy} {
		if dir == "" {
			continue
		}
		out, err := g.runProject(ctx, dir, "config", "--null", "--name-only", "--list")
		if err != nil {
			return nil, err
		}
		for key := range strings.SplitSeq(out, "\x00") {
			dot, last := strings.Index(key, "."), strings.LastIndex(key, ".")
			if dot < 0 || dot == last {
				continue
			}
			name := key[dot+1 : last]
			switch strings.ToLower(key[:dot]) + "." + strings.ToLower(key[last+1:]) {
			case "filter.clean", "filter.smudge", "filter.process", "filter.required":
				if !slices.Contains(r.filters, name) {
					r.filters = append(r.filters, name)
				}
			case "hook.command", "hook.event":
				r.safe = append(r.safe, "-c", "hook."+name+".enabled=false")
			case "merge.driver":
				r.drivers = true
			default:
				continue
			}
			if strings.Contains(name, "=") {
				r.drivers = true // a name that cannot be overridden on the command line
			}
		}
	}
	for _, f := range r.filters {
		r.safe = append(r.safe, "-c", "filter."+f+".clean=", "-c", "filter."+f+".smudge=", "-c", "filter."+f+".process=", "-c", "filter."+f+".required=false")
	}
	r.safe = append(r.safe, "-c", "commit.gpgsign=false", "-c", "merge.verifySignatures=false", "-c", "log.showSignature=false",
		"-c", "i18n.commitEncoding=UTF-8", "-c", "i18n.logOutputEncoding=UTF-8", "-c", "advice.addEmbeddedRepo=false", "--no-optional-locks")
	return r, nil
}

func (r *resultRun) code(ctx context.Context, dir string, env []string, input io.Reader, limit int, args ...string) (output string, code int, err error) {
	return r.g.runCode(ctx, dir, append(slices.Clone(resultIdentity), env...), input, limit, projectGitArgs(append(slices.Clone(r.safe), args...))...)
}

func (r *resultRun) with(ctx context.Context, dir string, env []string, input io.Reader, args ...string) (string, error) {
	out, code, err := r.code(ctx, dir, env, input, 0, args...)
	if err == nil && code != 0 {
		return "", ErrGit
	}
	return out, err
}

func (r *resultRun) run(ctx context.Context, args ...string) (string, error) {
	return r.with(ctx, r.p.Folder, nil, nil, args...)
}

// object returns the full name of the object a revision names.
func (r *resultRun) object(ctx context.Context, rev string) (string, error) {
	out, err := r.run(ctx, "rev-parse", "--verify", "--quiet", "--end-of-options", rev)
	if err != nil {
		return "", err
	}
	if name := line(out); hexName(name) {
		return name, nil
	}
	return "", ErrGit
}

// resultRecord is a transfer or a return as the history of the owner's branch names it.
type resultRecord struct {
	commit, kind, version string
	// before is the commit the owner's branch had, tip the commit of the copy that came with a transfer.
	before, tip string
	// base is what the transfer was computed from: a transfer after a return starts there again.
	base string
}

// lastRecord reads the newest transfer or return of the work on the owner's own line of history: commits of the copy never count.
func (r *resultRun) lastRecord(ctx context.Context, head string) (resultRecord, error) {
	args := []string{"log", "-n", "1", "--first-parent", "--fixed-strings", "--grep=" + trailerWork + r.p.WorkID, "--format=%H%x00%P%x00%B", head}
	if hexName(r.p.BaseCommit) {
		args = append(args, "^"+r.p.BaseCommit)
	}
	out, err := r.run(ctx, append(args, "--")...)
	if err != nil || out == "" {
		return resultRecord{}, err
	}
	fields := strings.SplitN(line(out), "\x00", 3)
	if len(fields) != 3 {
		return resultRecord{}, ErrGit
	}
	parents := strings.Fields(fields[1])
	rec := resultRecord{commit: fields[0]}
	mine := false
	for l := range strings.SplitSeq(fields[2], "\n") {
		if v, ok := strings.CutPrefix(l, trailerWork); ok {
			mine = v == r.p.WorkID
		} else if v, ok := strings.CutPrefix(l, trailerChange); ok {
			rec.kind = v
		} else if v, ok := strings.CutPrefix(l, trailerResult); ok {
			rec.version = v
		} else if v, ok := strings.CutPrefix(l, trailerBase); ok {
			rec.base = v
		} else if v, ok := strings.CutPrefix(l, trailerReturned); ok {
			rec.tip = v
		}
	}
	switch {
	case mine && rec.kind == changeApply && len(parents) == 2 && hexName(rec.base):
		rec.before, rec.tip = parents[0], parents[1]
	case mine && rec.kind == changeReturn && len(parents) == 1 && hexName(rec.base) && hexName(rec.tip):
		rec.before = parents[0]
	default:
		return resultRecord{}, nil
	}
	return rec, nil
}

// resultFacts is everything a view, a transfer and a list of the changes are made of.
type resultFacts struct {
	head, headTree string
	// ref is the branch the folder is on.
	ref string
	// tip is the commit of the branch of the copy, tree what the copy holds with the files that are not committed (dirty).
	tip, tree string
	dirty     bool
	left      []string
	last      resultRecord
	// base is what the next transfer is computed from; merged is the tree of the folder after it, empty while conflict names files.
	base, merged string
	conflict     []string
	// secrets are the files that look like secrets in the commits of the copy the owner does not have.
	secrets []string
	// unfinished are the files of a merge into the copy the team has not decided yet.
	unfinished []string
	// hold is a word for a folder that takes nothing now; the rest of the facts stands beside it.
	hold    string
	version string
}

func (f resultFacts) pending() bool { return len(f.conflict) > 0 || f.merged != f.headTree }

// resultVersion names a result by the last record of the branch and the content of the copy. The first half alone names the record.
func resultVersion(last, tree string) string {
	half := func(s string) string {
		sum := sha256.Sum256([]byte(s))
		return hex.EncodeToString(sum[:8])
	}
	return half(last) + half(tree)
}

func sameRecord(a, b string) bool { return len(a) == 32 && len(b) == 32 && a[:16] == b[:16] }

// facts computes the facts, or returns a word when there is nothing to compute them from.
func (r *resultRun) facts(ctx context.Context) (f resultFacts, word string, err error) {
	id, err := r.g.Identify(ctx, r.p.Folder)
	switch {
	case errors.Is(err, workstate.ErrBoxMissing), errors.Is(err, workstate.ErrBoxNotRepository):
		return f, work.ResultFolderMissing, nil
	case err != nil:
		return f, "", err
	case id.RepoDev != r.p.RepoDev || id.RepoIno != r.p.RepoIno:
		return f, work.ResultFolderMissing, nil
	case r.drivers:
		// Every computation of a merge would run the program, so nothing at all is computed.
		return f, work.ResultRepositoryUnsupported, nil
	case id.Head == "":
		f.hold = work.ResultDetachedHead
	}
	f.ref = id.Head
	if open, err := operationOpen(id.GitDir); err != nil {
		return f, "", err
	} else if open {
		f.hold = work.ResultOperationOpen
	}
	if f.head, err = r.object(ctx, "HEAD^{commit}"); err != nil {
		return f, work.ResultFolderMissing, runFailure(err)
	}
	if f.headTree, err = r.object(ctx, f.head+"^{tree}"); err != nil {
		return f, "", err
	}
	if f.tip, err = r.object(ctx, "refs/heads/"+r.p.Branch+"^{commit}"); err != nil {
		return f, work.ResultNoCopy, runFailure(err)
	}
	tipTree, err := r.object(ctx, f.tip+"^{tree}")
	if err != nil {
		return f, "", err
	}
	f.tree = tipTree
	if r.p.Copy != "" {
		if f.tree, f.left, err = r.copyTree(ctx, f.head, f.tip); err != nil {
			return f, work.ResultCopyUnfinished, runFailure(err)
		}
	}
	f.dirty = f.tree != tipTree
	if f.last, err = r.lastRecord(ctx, f.head); err != nil {
		return f, "", err
	}
	f.version = resultVersion(f.last.commit, f.tree)
	if f.secrets, err = r.savedSecrets(ctx, f.head, f.tip); err != nil {
		return f, "", err
	}
	if err = r.compute(ctx, &f); err != nil || !f.pending() {
		return f, "", err
	}
	_, f.unfinished, err = r.openMerge(ctx, f.tip, r.p.BaseCommit, r.inTree(f.tree))
	return f, "", err
}

// savedSecrets names the files that look like secrets and that the team put into the commits of the copy. A transfer joins those commits to the
// history of the owner, so a file the team removed later counts too.
func (r *resultRun) savedSecrets(ctx context.Context, head, tip string) ([]string, error) {
	commits, err := r.run(ctx, "rev-list", tip, "^"+head, "--")
	if err != nil || commits == "" {
		return nil, err
	}
	out, err := r.with(ctx, r.p.Folder, nil, strings.NewReader(commits), "diff-tree", "--stdin", "--root", "-r", "-m", "--no-commit-id", "--no-ext-diff", "--no-textconv",
		"--no-renames", "--diff-filter=A", "--name-only", "-z")
	if err != nil {
		return nil, err
	}
	return r.foreignSecrets(ctx, head, out)
}

// foreignSecrets leaves of the NUL separated names the ones that look like secrets and that the project of the owner does not have, now or when the
// copy was made.
func (r *resultRun) foreignSecrets(ctx context.Context, head, names string) ([]string, error) {
	var secrets []string
	for name := range strings.SplitSeq(names, "\x00") {
		if name != "" && r.g.secretFile(name) && !slices.Contains(secrets, name) {
			secrets = append(secrets, name)
		}
	}
	for _, rev := range []string{head, r.p.BaseCommit} {
		if len(secrets) == 0 || !hexName(rev) {
			continue
		}
		has, err := r.run(ctx, append([]string{"--literal-pathspecs", "ls-tree", "-r", "-z", "--name-only", "--full-tree", rev, "--"}, secrets...)...)
		if err != nil {
			return nil, err
		}
		owned := strings.Split(has, "\x00")
		secrets = slices.DeleteFunc(secrets, func(name string) bool { return slices.Contains(owned, name) })
	}
	return secrets, nil
}

// runFailure keeps a git that could not be run as an error; a refusal of git is the word beside it.
func runFailure(err error) error {
	if errors.Is(err, ErrGit) {
		return nil
	}
	return err
}

// compute merges the content of the copy into the owner's branch on objects alone. After a return the base is the one of the returned transfer:
// git by itself would count its commits as merged already.
func (r *resultRun) compute(ctx context.Context, f *resultFacts) error {
	theirs := f.tip
	var err error
	if f.dirty {
		if theirs, err = r.commit(ctx, f.tree, "copy", true, f.tip); err != nil {
			return err
		}
	}
	if returned, err := r.returnedApart(ctx, *f); err != nil {
		return err
	} else if returned {
		f.base = f.last.base
		f.merged, f.conflict, err = r.mergeTrees(ctx, f.base, f.head, theirs)
		return err
	}
	base, code, err := r.code(ctx, r.p.Folder, nil, nil, 0, "merge-base", f.head, theirs)
	if err != nil {
		return err
	}
	if f.base = line(base); code != 0 || !hexName(f.base) {
		return ErrGit
	}
	f.merged, f.conflict, err = r.merge(ctx, f.head, theirs)
	return err
}

// returnedApart reports a return the copy does not know. When the version of the owner with that return was merged into the copy, git counts right by
// itself: the merge already answered it.
func (r *resultRun) returnedApart(ctx context.Context, f resultFacts) (bool, error) {
	if f.last.kind != changeReturn {
		return false, nil
	}
	known, err := r.g.IsAncestor(ctx, r.p.Folder, f.last.commit, f.tip)
	return !known, err
}

// merge computes the tree of the merge of two commits, or the files both changed in the same places.
func (r *resultRun) merge(ctx context.Context, ours, theirs string) (tree string, conflict []string, err error) {
	out, err := r.mergeTree(ctx, ours, theirs)
	if err != nil || !out.disputed {
		return out.tree, nil, err
	}
	var paths []string
	for _, s := range out.stages {
		paths = append(paths, s.path)
	}
	if len(paths) == 0 {
		for _, m := range out.messages {
			if m.disputes() {
				paths = append(paths, m.paths...)
			}
		}
	}
	for _, path := range paths {
		if !slices.Contains(conflict, path) {
			conflict = append(conflict, path)
		}
	}
	return "", conflict, nil
}

// mergeTrees merges the contents of two commits from a base that is no ancestor of theirs. Three commits outside every branch carry them.
func (r *resultRun) mergeTrees(ctx context.Context, base, ours, theirs string) (tree string, conflict []string, err error) {
	a, b, err := r.sidesFrom(ctx, base, ours, theirs)
	if err != nil {
		return "", nil, err
	}
	return r.merge(ctx, a, b)
}

// sidesFrom makes the two commits mergeTrees merges.
func (r *resultRun) sidesFrom(ctx context.Context, base, ours, theirs string) (a, b string, err error) {
	names := make([]string, 0, 3)
	for _, rev := range []string{base, ours, theirs} {
		t, err := r.object(ctx, rev+"^{tree}")
		if err != nil {
			return "", "", err
		}
		c, err := r.commit(ctx, t, "side", true, names[:min(len(names), 1)]...)
		if err != nil {
			return "", "", err
		}
		names = append(names, c)
	}
	return names[1], names[2], nil
}

// commit writes a commit object and moves no branch. A fixed one has no time of its own, so the same content gives the same object.
func (r *resultRun) commit(ctx context.Context, tree, message string, fixed bool, parents ...string) (string, error) {
	args := []string{"commit-tree", "--no-gpg-sign", tree}
	for _, p := range parents {
		args = append(args, "-p", p)
	}
	var env []string
	if fixed {
		env = []string{"GIT_AUTHOR_DATE=@0 +0000", "GIT_COMMITTER_DATE=@0 +0000"}
	}
	out, err := r.with(ctx, r.p.Folder, env, strings.NewReader(message), append(args, "-F", "-")...)
	if err != nil {
		return "", err
	}
	if name := line(out); hexName(name) {
		return name, nil
	}
	return "", ErrGit
}

// copyTree writes the content of the copy as a tree through an index of its own: the saved files and the new ones git does not ignore. Files that look
// like secrets, staged or not, very large ones and repositories inside the copy are left out and named.
func (r *resultRun) copyTree(ctx context.Context, head, tip string) (tree string, left []string, err error) {
	id, err := r.g.Identify(ctx, r.p.Copy)
	if errors.Is(err, workstate.ErrBoxMissing) || errors.Is(err, workstate.ErrBoxNotRepository) {
		return "", nil, ErrGit
	}
	if err != nil {
		return "", nil, err
	}
	if id.Head != "refs/heads/"+r.p.Branch || id.RepoDev != r.p.RepoDev || id.RepoIno != r.p.RepoIno {
		return "", nil, ErrGit
	}
	projectdeps.Shield(r.p.Copy)
	temp, err := os.MkdirTemp(id.GitDir, "breans-index-")
	if err != nil {
		return "", nil, err
	}
	defer func() { _ = os.RemoveAll(temp) }()
	index := filepath.Join(temp, "index")
	env := []string{"GIT_INDEX_FILE=" + index}
	if err := copyFile(filepath.Join(id.GitDir, "index"), index); err != nil {
		if _, err := r.with(ctx, r.p.Copy, env, nil, "read-tree", tip); err != nil {
			return "", nil, err
		}
	}
	if _, err := r.with(ctx, r.p.Copy, env, nil, "add", "--update"); err != nil {
		return "", nil, err
	}
	staged, err := r.with(ctx, r.p.Copy, env, nil, "diff-index", "--cached", "--no-renames", "--diff-filter=A", "--name-only", "-z", tip, "--")
	if err != nil {
		return "", nil, err
	}
	if left, err = r.foreignSecrets(ctx, head, staged); err != nil {
		return "", nil, err
	}
	if len(left) > 0 {
		if _, err := r.with(ctx, r.p.Copy, env, strings.NewReader(strings.Join(left, "\x00")), "update-index", "--force-remove", "-z", "--stdin"); err != nil {
			return "", nil, err
		}
	}
	others, err := r.with(ctx, r.p.Copy, env, nil, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return "", nil, err
	}
	var fresh []string
	for file := range strings.SplitSeq(others, "\x00") {
		if file == "" || slices.Contains(left, file) {
			continue
		}
		if r.takes(file) {
			fresh = append(fresh, file)
		} else {
			left = append(left, file)
		}
	}
	if len(fresh) > 0 {
		if _, err := r.with(ctx, r.p.Copy, env, strings.NewReader(strings.Join(fresh, "\x00")), "--literal-pathspecs", "add", "--pathspec-from-file=-", "--pathspec-file-nul"); err != nil {
			return "", nil, err
		}
	}
	out, err := r.with(ctx, r.p.Copy, env, nil, "write-tree")
	if err != nil {
		return "", nil, err
	}
	return line(out), left, nil
}

// takes reports whether a new file of the copy goes with the result.
func (r *resultRun) takes(file string) bool {
	if strings.HasSuffix(file, "/") || r.g.secretFile(file) {
		return false
	}
	info, err := os.Lstat(filepath.Join(r.p.Copy, filepath.FromSlash(file)))
	return err == nil && (info.Mode()&fs.ModeSymlink != 0 || info.Mode().IsRegular() && info.Size() <= resultFileMax)
}

func copyFile(from, to string) error {
	data, err := os.ReadFile(from) //nolint:gosec // the index in the administrative directory of the copy
	if err != nil {
		return err
	}
	return os.WriteFile(to, data, 0o600) //nolint:gosec // a new file in the private directory the caller has just made
}

// operationOpen reports a merge, a rebase, a bisect or another operation of git that is not finished in the work tree of gitDir.
func operationOpen(gitDir string) (bool, error) {
	for _, name := range []string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "rebase-merge", "rebase-apply", "sequencer", "BISECT_LOG"} {
		if _, err := os.Lstat(filepath.Join(gitDir, name)); err == nil {
			return true, nil
		} else if !errors.Is(err, fs.ErrNotExist) {
			return false, err
		}
	}
	return false, nil
}

// ResultMark implements [workstate.ResultGit].
func (g *Git) ResultMark(ctx context.Context, p workstate.ResultPlace) (string, error) {
	id, err := g.Identify(ctx, p.Folder)
	if err != nil {
		if errors.Is(err, workstate.ErrBoxMissing) || errors.Is(err, workstate.ErrBoxNotRepository) {
			return work.ResultFolderMissing, nil
		}
		return "", err
	}
	open, err := operationOpen(id.GitDir)
	if err != nil {
		return "", err
	}
	out, err := g.runProject(ctx, p.Folder, "rev-parse", "HEAD", "refs/heads/"+p.Branch)
	if err != nil {
		return "", runFailure(err)
	}
	return strings.Join([]string{id.Head, strconv.FormatBool(open), out}, "\n"), nil
}

// Result implements [workstate.ResultGit].
func (g *Git) Result(ctx context.Context, p workstate.ResultPlace) (workstate.ResultView, error) {
	v, err := g.result(ctx, p)
	if errors.Is(err, ErrGit) {
		return workstate.ResultView{State: work.ResultBlocked, Reason: work.ResultGitRefused}, nil
	}
	return v, err
}

func (g *Git) result(ctx context.Context, p workstate.ResultPlace) (workstate.ResultView, error) {
	blocked := func(word string) workstate.ResultView {
		return workstate.ResultView{State: work.ResultBlocked, Reason: word}
	}
	if _, err := g.Identify(ctx, p.Folder); errors.Is(err, workstate.ErrBoxMissing) || errors.Is(err, workstate.ErrBoxNotRepository) {
		return blocked(work.ResultFolderMissing), nil
	}
	r, err := g.openResult(ctx, p)
	if err != nil {
		return workstate.ResultView{}, err
	}
	f, word, err := r.facts(ctx)
	if err != nil {
		return workstate.ResultView{}, err
	}
	if word != "" {
		return blocked(word), nil
	}
	v := workstate.ResultView{Version: f.version, CanReturn: f.last.kind == changeApply}
	from, to := f.headTree, f.merged
	switch {
	case f.pending() && len(f.secrets) > 0:
		v.State, v.Reason, v.Paths = work.ResultBlocked, work.ResultSecretFiles, f.secrets
		if len(f.conflict) > 0 {
			from, to = f.base, f.tree
		}
	case len(f.unfinished) > 0:
		v.State, v.Reason, v.Paths = work.ResultBlocked, work.ResultCopyUnfinished, f.unfinished
		if len(f.conflict) > 0 {
			from, to = f.base, f.tree
		}
	case len(f.conflict) > 0:
		v.State, v.Reason, v.Paths = work.ResultBlocked, work.ResultConflict, f.conflict
		from, to = f.base, f.tree
	case !f.pending():
		switch {
		case f.last.kind == changeApply:
			v.State = work.ResultApplied
			from, to = f.last.before, f.last.commit
		case f.last.kind == changeReturn:
			v.State = work.ResultReturned
		case f.tip != p.BaseCommit:
			// The owner merged the branch of the copy by hand.
			v.State = work.ResultApplied
		default:
			return workstate.ResultView{}, nil
		}
	default:
		v.State, v.CanApply = work.ResultReady, true
		if f.last.kind == changeReturn {
			if returned, err := r.object(ctx, f.last.tip+"^{tree}"); err == nil && returned == f.tree {
				v.State = work.ResultReturned
			}
		}
		if f.hold != "" {
			v.State, v.Reason = work.ResultBlocked, f.hold
		}
	}
	files, err := r.changed(ctx, from, to)
	if err != nil {
		return workstate.ResultView{}, err
	}
	v.Files = len(files)
	for _, file := range files {
		v.Added += file.Added
		v.Removed += file.Removed
	}
	v.Paths = v.Paths[:min(len(v.Paths), workstate.MaxResultPaths)]
	return v, nil
}

// changed lists the files that differ between two versions, with the lines added and removed.
func (r *resultRun) changed(ctx context.Context, from, to string) ([]workstate.ResultFile, error) {
	options := []string{"diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--no-color", "-z"}
	kinds, err := r.run(ctx, append(slices.Clone(options), "--name-status", from, to, "--")...)
	if err != nil {
		return nil, err
	}
	stats, err := r.run(ctx, append(slices.Clone(options), "--numstat", from, to, "--")...)
	if err != nil {
		return nil, err
	}
	var files []workstate.ResultFile
	at := map[string]int{}
	words := strings.Split(kinds, "\x00")
	for i := 0; i+1 < len(words); i += 2 {
		f := workstate.ResultFile{Path: words[i+1], Kind: workstate.ResultFileModified, Secret: r.g.secretFile(words[i+1])}
		switch words[i] {
		case "A":
			f.Kind = workstate.ResultFileAdded
		case "D":
			f.Kind = workstate.ResultFileRemoved
		}
		at[f.Path] = len(files)
		files = append(files, f)
	}
	for rec := range strings.SplitSeq(stats, "\x00") {
		parts := strings.SplitN(rec, "\t", 3)
		if len(parts) != 3 {
			continue
		}
		i, ok := at[parts[2]]
		if !ok {
			continue
		}
		added, addErr := strconv.Atoi(parts[0])
		removed, removeErr := strconv.Atoi(parts[1])
		files[i].Added, files[i].Removed, files[i].Binary = added, removed, addErr != nil || removeErr != nil
	}
	return files, nil
}

// ApplyResult implements [workstate.ResultGit].
func (g *Git) ApplyResult(ctx context.Context, p workstate.ResultPlace, version string) (workstate.ResultStep, error) {
	return refusedStep(g.applyResult(ctx, p, version))
}

func (g *Git) applyResult(ctx context.Context, p workstate.ResultPlace, version string) (workstate.ResultStep, error) {
	r, f, step, err := g.resultStep(ctx, p, func(f resultFacts) bool { return f.last.kind == changeApply && f.last.version == version })
	if err != nil || step.Already || step.Reason != "" {
		return step, err
	}
	switch {
	case f.version != version:
		return workstate.ResultStep{Reason: work.ResultChanged}, nil
	case !f.pending():
		return workstate.ResultStep{Reason: work.ResultNothing}, nil
	case len(f.secrets) > 0:
		return workstate.ResultStep{Reason: work.ResultSecretFiles, Paths: f.secrets[:min(len(f.secrets), workstate.MaxResultPaths)]}, nil
	case len(f.unfinished) > 0:
		return workstate.ResultStep{Reason: work.ResultCopyUnfinished, Paths: f.unfinished[:min(len(f.unfinished), workstate.MaxResultPaths)]}, nil
	case len(f.conflict) > 0:
		return workstate.ResultStep{Reason: work.ResultConflict, Paths: f.conflict[:min(len(f.conflict), workstate.MaxResultPaths)]}, nil
	}
	if step, err := r.admits(ctx, f, f.merged); err != nil || step.Reason != "" {
		return step, err
	}
	tip := f.tip
	if f.dirty {
		if tip, err = r.saveCopy(ctx, f); err != nil {
			return workstate.ResultStep{}, err
		}
	}
	message := "Breans: перенос результата Работы\n\n" + trailerWork + p.WorkID + "\n" + trailerChange + changeApply + "\n" +
		trailerResult + version + "\n" + trailerBase + f.base + "\n"
	commit, err := r.commit(ctx, f.merged, message, false, f.head, tip)
	if err != nil {
		return workstate.ResultStep{}, err
	}
	return r.forward(ctx, f, commit)
}

// ReturnResult implements [workstate.ResultGit].
func (g *Git) ReturnResult(ctx context.Context, p workstate.ResultPlace, version string) (workstate.ResultStep, error) {
	return refusedStep(g.returnResult(ctx, p, version))
}

func (g *Git) returnResult(ctx context.Context, p workstate.ResultPlace, version string) (workstate.ResultStep, error) {
	r, f, step, err := g.resultStep(ctx, p, func(f resultFacts) bool { return f.last.kind == changeReturn && f.last.version == version })
	if err != nil || step.Already || step.Reason != "" {
		return step, err
	}
	switch {
	case f.last.kind != changeApply:
		return workstate.ResultStep{Reason: work.ResultNothing}, nil
	case !sameRecord(f.version, version):
		return workstate.ResultStep{Reason: work.ResultChanged}, nil
	}
	merged, conflict, err := r.mergeTrees(ctx, f.last.commit, f.head, f.last.before)
	if err != nil {
		return workstate.ResultStep{}, err
	}
	if len(conflict) > 0 {
		return workstate.ResultStep{Reason: work.ResultConflict, Paths: conflict[:min(len(conflict), workstate.MaxResultPaths)]}, nil
	}
	if step, err := r.admits(ctx, f, merged); err != nil || step.Reason != "" {
		return step, err
	}
	message := "Breans: возврат результата Работы\n\n" + trailerWork + p.WorkID + "\n" + trailerChange + changeReturn + "\n" +
		trailerResult + version + "\n" + trailerBase + f.last.base + "\n" + trailerReturned + f.last.tip + "\n"
	commit, err := r.commit(ctx, merged, message, false, f.head)
	if err != nil {
		return workstate.ResultStep{}, err
	}
	return r.forward(ctx, f, commit)
}

// refusedStep turns a refusal of git into a reason of the step; a git that could not be run stays an error.
func refusedStep(step workstate.ResultStep, err error) (workstate.ResultStep, error) {
	if errors.Is(err, ErrGit) {
		return workstate.ResultStep{Reason: work.ResultGitRefused}, nil
	}
	return step, err
}

// resultStep reads the facts of a transfer or a return. done tells that the history shows it was made already.
func (g *Git) resultStep(ctx context.Context, p workstate.ResultPlace, done func(resultFacts) bool) (*resultRun, resultFacts, workstate.ResultStep, error) {
	if strings.ContainsAny(p.WorkID, "\r\n\x00") || p.WorkID == "" {
		return nil, resultFacts{}, workstate.ResultStep{}, ErrGit
	}
	if _, err := g.Identify(ctx, p.Folder); errors.Is(err, workstate.ErrBoxMissing) || errors.Is(err, workstate.ErrBoxNotRepository) {
		return nil, resultFacts{}, workstate.ResultStep{Reason: work.ResultFolderMissing}, nil
	}
	r, err := g.openResult(ctx, p)
	if err != nil {
		return nil, resultFacts{}, workstate.ResultStep{}, err
	}
	f, word, err := r.facts(ctx)
	switch {
	case err != nil:
		return nil, f, workstate.ResultStep{}, err
	case word != "":
		return nil, f, workstate.ResultStep{Reason: word}, nil
	case done(f):
		return r, f, workstate.ResultStep{Already: true}, nil
	case f.hold != "":
		return r, f, workstate.ResultStep{Reason: f.hold}, nil
	}
	return r, f, workstate.ResultStep{}, nil
}

// admits refuses files a program of the owner would convert on their way to the disk: this program never runs it.
func (r *resultRun) admits(ctx context.Context, f resultFacts, target string) (workstate.ResultStep, error) {
	if len(r.filters) == 0 {
		return workstate.ResultStep{}, nil
	}
	names, err := r.run(ctx, "diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--name-only", "-z", f.head, target, "--")
	if err != nil || names == "" {
		return workstate.ResultStep{}, err
	}
	out, err := r.with(ctx, r.p.Folder, nil, strings.NewReader(names), "check-attr", "-z", "--stdin", "filter")
	if err != nil {
		return workstate.ResultStep{}, err
	}
	var paths []string
	words := strings.Split(out, "\x00")
	for i := 0; i+2 < len(words) && len(paths) < workstate.MaxResultPaths; i += 3 {
		if slices.Contains(r.filters, words[i+2]) {
			paths = append(paths, words[i])
		}
	}
	if len(paths) > 0 {
		return workstate.ResultStep{Reason: work.ResultFilteredFiles, Paths: paths}, nil
	}
	return workstate.ResultStep{}, nil
}

// SaveTrialCopy preserves unfinished changes on the verified trial branch before releasing its worktree.
// The owner's checkout and its index are never updated.
func (g *Git) SaveTrialCopy(ctx context.Context, p workstate.ResultPlace) error {
	if p.Copy == "" || sameDir(p.Copy, p.Folder) {
		return ErrGit
	}
	r, f, step, err := g.resultStep(ctx, p, func(resultFacts) bool { return false })
	if err != nil {
		return err
	}
	if step.Reason != "" || !f.dirty || len(f.left) != 0 || len(f.secrets) != 0 || len(f.unfinished) != 0 || f.ref == "refs/heads/"+p.Branch {
		return ErrGit
	}
	if _, code, err := r.code(ctx, p.Copy, nil, nil, 0, "diff-index", "--quiet", "--cached", f.tip, "--"); err != nil || code != 0 {
		return ErrGit
	}
	_, err = r.saveCopy(ctx, f)
	return err
}

// saveCopy commits what the copy holds beside its last commit. The files stay as they are; the index comes first, so a stop between the two steps
// leaves ordinary staged changes.
func (r *resultRun) saveCopy(ctx context.Context, f resultFacts) (string, error) {
	commit, err := r.commit(ctx, f.tree, "Breans: несохранённые файлы копии\n", false, f.tip)
	if err != nil {
		return "", err
	}
	if _, err := r.with(ctx, r.p.Copy, nil, nil, "read-tree", commit); err != nil {
		return "", err
	}
	if _, err := r.with(ctx, r.p.Copy, nil, nil, "update-ref", "refs/heads/"+r.p.Branch, commit, f.tip); err != nil {
		return "", err
	}
	_, _, err = r.code(ctx, r.p.Copy, nil, nil, 0, "update-index", "-q", "--refresh")
	return commit, err
}

// standing returns the branch the folder is on now, "" for none, and its commit.
func (r *resultRun) standing(ctx context.Context) (ref, commit string, err error) {
	out, code, err := r.code(ctx, r.p.Folder, nil, nil, 0, "symbolic-ref", "--quiet", "HEAD")
	if err != nil {
		return "", "", err
	}
	if code == 0 {
		ref = line(out)
	}
	commit, err = r.object(ctx, "HEAD^{commit}")
	return ref, commit, err
}

// forward moves the branch the facts were read on and the files of the folder to the commit. Git decides: nothing changes when a file of the owner is
// in the way. git moves whatever branch is current, so an owner who switched meanwhile is looked for right before and told of right after. The step
// is not cut short by the end of the program that asked for it.
func (r *resultRun) forward(ctx context.Context, f resultFacts, commit string) (workstate.ResultStep, error) {
	ctx = context.WithoutCancel(ctx)
	if ref, now, err := r.standing(ctx); err != nil {
		return workstate.ResultStep{}, err
	} else if ref != f.ref || now != f.head {
		return workstate.ResultStep{Reason: work.ResultChanged}, nil
	}
	code, err := r.fastForward(ctx, r.p.Folder, commit)
	if err != nil {
		return workstate.ResultStep{}, err
	}
	if moved, err := r.object(ctx, f.ref+"^{commit}"); err != nil {
		return workstate.ResultStep{}, err
	} else if moved == commit {
		return workstate.ResultStep{}, nil
	}
	ref, now, err := r.standing(ctx)
	switch {
	case err != nil:
		return workstate.ResultStep{}, err
	case ref != f.ref || now != f.head:
		return workstate.ResultStep{Reason: work.ResultChanged}, nil
	case code == 0:
		return workstate.ResultStep{Reason: work.ResultGitRefused}, nil
	}
	paths, err := r.inTheWay(ctx, f.head, commit)
	if err != nil {
		return workstate.ResultStep{}, err
	}
	if len(paths) == 0 {
		return workstate.ResultStep{Reason: work.ResultGitRefused}, nil
	}
	return workstate.ResultStep{Reason: work.ResultLocalChanges, Paths: paths}, nil
}

// fastForward moves the branch checked out in dir and its files to the commit, or changes nothing. A large checkout takes its time.
func (r *resultRun) fastForward(ctx context.Context, dir, commit string) (code int, err error) {
	long := *r.g
	long.timeout = max(resultMergeTimeout, r.g.timeout)
	slow := *r
	slow.g = &long
	_, code, err = slow.code(ctx, dir, nil, nil, 0, "merge", "--ff-only", "--no-overwrite-ignore", "--no-autostash", "--no-verify", "--no-stat", "--quiet", commit)
	return code, err
}

// inTheWay names the files of the owner that stopped git: changed and not saved, or new ones where the result has a file too.
func (r *resultRun) inTheWay(ctx context.Context, head, commit string) ([]string, error) {
	files, err := r.changed(ctx, head, commit)
	if err != nil {
		return nil, err
	}
	status, err := r.run(ctx, "status", "--porcelain=v1", "-z", "--untracked-files=no", "--no-renames", "--ignore-submodules=all")
	if err != nil {
		return nil, err
	}
	unsaved := map[string]bool{}
	for rec := range strings.SplitSeq(status, "\x00") {
		if len(rec) > 3 {
			unsaved[rec[3:]] = true
		}
	}
	var paths []string
	for _, f := range files {
		if len(paths) == workstate.MaxResultPaths {
			break
		}
		stands := unsaved[f.Path]
		if !stands && f.Kind == workstate.ResultFileAdded {
			_, err := os.Lstat(filepath.Join(r.p.Folder, filepath.FromSlash(f.Path)))
			stands = !errors.Is(err, fs.ErrNotExist) // a file where the result needs a directory answers with another error
		}
		if stands {
			paths = append(paths, f.Path)
		}
	}
	return paths, nil
}

// Bounds of the patches one list of changes carries.
const (
	resultPatchBytes  = 64 << 10
	resultPatchesAll  = 72 << 10
	resultPatchLines  = 20000
	resultFilesListed = 200
)

// ResultChanges implements [workstate.ResultGit].
func (g *Git) ResultChanges(ctx context.Context, p workstate.ResultPlace, path string) (workstate.ResultChanges, error) {
	r, err := g.openResult(ctx, p)
	if err != nil {
		return workstate.ResultChanges{}, err
	}
	f, word, err := r.facts(ctx)
	if err != nil {
		return workstate.ResultChanges{}, err
	}
	if word != "" {
		return workstate.ResultChanges{}, workstate.ErrResultUnavailable
	}
	from, to := f.headTree, f.merged
	switch {
	case len(f.conflict) > 0:
		from, to = f.base, f.tree
	case !f.pending() && f.last.kind == changeApply:
		from, to = f.last.before, f.last.commit
	}
	files, err := r.changed(ctx, from, to)
	if err != nil {
		return workstate.ResultChanges{}, err
	}
	for _, name := range f.left {
		files = append(files, workstate.ResultFile{Path: name, Kind: workstate.ResultFileLeftOut, Secret: r.g.secretFile(name)})
	}
	out := workstate.ResultChanges{Version: f.version, Total: len(files)}
	if path != "" {
		files = slices.DeleteFunc(files, func(f workstate.ResultFile) bool { return f.Path != path })
	}
	room := resultPatchesAll
	for _, file := range files[:min(len(files), resultFilesListed)] {
		if file.Kind != workstate.ResultFileLeftOut && !file.Binary && !file.Secret {
			if room <= 0 || file.Added+file.Removed > resultPatchLines {
				file.Truncated = true
			} else {
				limit := min(room, resultPatchBytes)
				patch, _, err := r.code(ctx, p.Folder, nil, nil, limit+1, "--literal-pathspecs", "diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--no-color",
					"--src-prefix=a/", "--dst-prefix=b/", from, to, "--", file.Path)
				if err != nil {
					return workstate.ResultChanges{}, err
				}
				if len(patch) > limit {
					patch, file.Truncated = patch[:strings.LastIndexByte(patch[:limit], '\n')+1], true
				}
				file.Patch = strings.ToValidUTF8(patch, "\uFFFD")
				room -= len(patch)
			}
		}
		out.Files = append(out.Files, file)
	}
	return out, nil
}
