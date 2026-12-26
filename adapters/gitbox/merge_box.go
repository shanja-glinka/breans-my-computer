package gitbox

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	slashpath "path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

var _ workstate.OwnerMerger = (*Git)(nil)

// A merge with a dispute is a commit of the box whose files hold both versions (D-245). Its message names the files, so what is still to decide is
// read from the history after any restart, and a repeat finds the merge it made.
const (
	trailerMerge = "Breans-Merge: "
	trailerFile  = "Breans-Merge-File: "
	trailerOther = "Breans-Merge-Other: "

	// otherVersionMark is what the name of a second version of a file carries.
	otherVersionMark = ".другая-версия"
	// fileNameMax is the longest name of a file, in bytes, the file systems of the computer take.
	fileNameMax = 255
)

// errSecretConflict reports a dispute about a file the team never reads.
var errSecretConflict = errors.New("gitbox: a secret file is in dispute")

// mergeStage is one version of a path git could not decide: 1 is the common one, 2 ours, 3 theirs.
type mergeStage struct {
	mode, oid, path string
	stage           int
}

// mergeMessage is what git says of one dispute.
type mergeMessage struct {
	paths      []string
	kind, text string
}

// mergeOutput is what git merge-tree computed. Without a dispute the tree is the whole answer. A dispute about a directory, such as one that was split
// in two while the other side added a file to it, has messages and no stages.
type mergeOutput struct {
	tree     string
	disputed bool
	stages   []mergeStage
	messages []mergeMessage
}

// mergeTree merges two commits on objects alone. Everything that is neither a tree nor a dispute git explained is [ErrGit].
func (r *resultRun) mergeTree(ctx context.Context, ours, theirs string) (mergeOutput, error) {
	out, code, err := r.code(ctx, r.p.Folder, []string{"LC_ALL=C"}, nil, 0, "-c", "merge.conflictStyle=merge", "merge-tree", "--write-tree", "-z", "--messages", ours, theirs)
	if err != nil {
		return mergeOutput{}, err
	}
	return parseMergeTree(out, code)
}

func parseMergeTree(out string, code int) (mergeOutput, error) {
	fields := strings.Split(out, "\x00")
	merged := mergeOutput{tree: line(fields[0])}
	// Git ends with 1 for a dispute and also for some of its failures, which print no tree.
	if code < 0 || code > 1 || !hexName(merged.tree) {
		return mergeOutput{}, ErrGit
	}
	if code == 0 {
		return merged, nil
	}
	fields = fields[1:]
	for len(fields) > 0 && fields[0] != "" {
		facts, path, ok := strings.Cut(fields[0], "\t")
		words := strings.Fields(facts)
		if !ok || len(words) != 3 || !hexName(words[1]) {
			return mergeOutput{}, ErrGit
		}
		stage, err := strconv.Atoi(words[2])
		if err != nil {
			return mergeOutput{}, ErrGit
		}
		merged.stages = append(merged.stages, mergeStage{mode: words[0], oid: words[1], stage: stage, path: path})
		fields = fields[1:]
	}
	for fields = fields[min(len(fields), 1):]; len(fields) > 1; {
		n, err := strconv.Atoi(fields[0])
		if err != nil || n < 0 || len(fields) < n+3 {
			return mergeOutput{}, ErrGit
		}
		merged.messages = append(merged.messages, mergeMessage{paths: fields[1 : n+1], kind: fields[n+1], text: fields[n+2]})
		fields = fields[n+3:]
	}
	merged.disputed = len(merged.stages) > 0 || slices.ContainsFunc(merged.messages, mergeMessage.disputes)
	if !merged.disputed {
		return mergeOutput{}, ErrGit
	}
	return merged, nil
}

// disputes reports a message about something git could not decide; the others tell what it did.
func (m mergeMessage) disputes() bool {
	return strings.HasPrefix(m.kind, "CONFLICT") && len(m.paths) > 0
}

// treeEntry is a file of a tree.
type treeEntry struct{ mode, oid string }

// filesOf lists the files of a tree by their paths.
func (r *resultRun) filesOf(ctx context.Context, tree string) (map[string]treeEntry, error) {
	out, err := r.run(ctx, "ls-tree", "-r", "-z", "--full-tree", tree)
	if err != nil {
		return nil, err
	}
	files := map[string]treeEntry{}
	for rec := range strings.SplitSeq(out, "\x00") {
		facts, path, ok := strings.Cut(rec, "\t")
		if words := strings.Fields(facts); ok && len(words) == 3 {
			files[path] = treeEntry{mode: words[0], oid: words[2]}
		}
	}
	return files, nil
}

// gitlinkMode is the mode of a repository inside a tree, which has no content of its own there.
const gitlinkMode = "160000"

// contents reads the files of a tree that are among the paths.
func (r *resultRun) contents(ctx context.Context, files map[string]treeEntry, paths []string) (map[string]string, error) {
	texts := map[string]string{}
	var asked []string
	var input strings.Builder
	for _, path := range paths {
		if e, ok := files[path]; ok {
			texts[path] = ""
			if e.mode != gitlinkMode {
				asked = append(asked, path)
				input.WriteString(e.oid + "\n")
			}
		}
	}
	if len(asked) == 0 {
		return texts, nil
	}
	out, err := r.with(ctx, r.p.Folder, nil, strings.NewReader(input.String()), "cat-file", "--batch")
	if err != nil {
		return nil, err
	}
	for _, path := range asked {
		header, rest, _ := strings.Cut(out, "\n")
		words := strings.Fields(header)
		if len(words) != 3 {
			return nil, ErrGit
		}
		size, err := strconv.Atoi(words[2])
		if err != nil || size < 0 || len(rest) < size+1 {
			return nil, ErrGit
		}
		texts[path], out = rest[:size], rest[size+1:]
	}
	return texts, nil
}

// combined is the tree of a merge with every dispute visible in its files.
type combined struct {
	tree string
	// files are the paths in dispute and the second versions put beside them; others are the second versions alone.
	files, others []string
}

// combine merges theirs into ours for the checkout dir. A dispute git shows with markers stays as it is. For any other one the file keeps one
// version, and the second one is put beside it; where there is no second file (it was deleted, or renamed in two ways) a note says what happened.
func (r *resultRun) combine(ctx context.Context, dir, ours, theirs string) (combined, error) {
	merged, err := r.mergeTree(ctx, ours, theirs)
	if err != nil || !merged.disputed {
		return combined{tree: merged.tree}, err
	}
	files, err := r.filesOf(ctx, merged.tree)
	if err != nil {
		return combined{}, err
	}
	c := combining{r: r, dir: dir, ours: ours, theirs: theirs, files: files, seen: map[string]bool{}}
	byPath := map[string][4]treeEntry{}
	var order []string
	for _, s := range merged.stages {
		if own, _ := c.original(s.path); r.g.hiddenFile(own) {
			return combined{}, errSecretConflict
		}
		versions, known := byPath[s.path]
		if !known {
			order = append(order, s.path)
		}
		if s.stage > 0 && s.stage < len(versions) {
			versions[s.stage] = treeEntry{mode: s.mode, oid: s.oid}
		}
		byPath[s.path] = versions
	}
	texts, err := r.contents(ctx, files, order)
	if err != nil {
		return combined{}, err
	}
	for _, path := range order {
		c.place(path, byPath[path], texts[path])
	}
	if err := c.explain(ctx, merged.messages); err != nil {
		return combined{}, err
	}
	tree, err := r.treeWith(ctx, dir, merged.tree, c.edits)
	return combined{tree: tree, files: c.named, others: c.others}, err
}

// treeEdit puts an entry at a path of a tree, or takes the path away when the entry is empty.
type treeEdit struct {
	path string
	treeEntry
}

// combining is the work of one combine.
type combining struct {
	r                 *resultRun
	dir, ours, theirs string
	files             map[string]treeEntry
	// seen are the paths in dispute that the files already show.
	seen          map[string]bool
	named, others []string
	edits         []treeEdit
}

// original returns the path a file had before git gave it a name of its own, "path~commit", because the other version needs the place.
func (c *combining) original(path string) (string, bool) {
	for _, label := range []string{c.ours, c.theirs} {
		if i := strings.LastIndex(path, "~"+label); i > 0 {
			return path[:i], true
		}
	}
	return path, false
}

func (c *combining) name(path string) {
	if !slices.Contains(c.named, path) {
		c.named = append(c.named, path)
	}
}

// beside puts a second version under a name of its own.
func (c *combining) beside(name string, e treeEntry) {
	c.edits = append(c.edits, treeEdit{path: name, treeEntry: e})
	c.files[name] = e
	c.others = append(c.others, name)
	c.name(name)
}

// place names a path in dispute and puts its second version beside it, when there is one.
func (c *combining) place(path string, versions [4]treeEntry, text string) {
	own, moved := c.original(path)
	c.name(own)
	entry, there := c.files[path]
	switch {
	case !there:
	case moved:
		c.edits = append(c.edits, treeEdit{path: path})
		delete(c.files, path)
		c.beside(c.free(own, slashpath.Ext(own)), entry)
		c.seen[own] = true
	case strings.Contains(text, "<<<<<<< "+c.ours):
		c.seen[own] = true
	default:
		other := versions[3]
		if other == entry {
			other = versions[2]
		}
		if versions[2].oid != "" && versions[3].oid != "" && other.mode != gitlinkMode {
			c.beside(c.free(own, slashpath.Ext(own)), other)
			c.seen[own] = true
		}
	}
}

// explain leaves a note for every dispute the files do not show yet. Two names of one renamed file always need one: both files look finished.
func (c *combining) explain(ctx context.Context, messages []mergeMessage) error {
	note := func(paths []string, text string) error {
		at := paths[0]
		for _, path := range paths {
			if _, there := c.files[path]; there {
				at = path
				break
			}
		}
		text = strings.NewReplacer(c.ours, "this copy", c.theirs, "the other version").Replace(strings.TrimSpace(text))
		oid, err := c.r.with(ctx, c.r.p.Folder, nil, strings.NewReader("Две правки разошлись, и показать вторую версию файлом нельзя. Решите, что верно, и удалите эту записку.\n"+
			"Two changes disagree here, and there is no file to show the other one. Decide what is right, then delete this note.\n\n"+text+"\n"), "hash-object", "-w", "--stdin")
		if err != nil {
			return err
		}
		c.beside(c.free(at+otherVersionMark+".txt", ".txt"), treeEntry{mode: "100644", oid: line(oid)})
		for _, path := range paths {
			c.name(path)
			c.seen[path] = true
		}
		return nil
	}
	for _, m := range messages {
		if !m.disputes() {
			continue
		}
		var paths []string
		shown := false
		for _, path := range m.paths {
			own, _ := c.original(path)
			paths = append(paths, own)
			shown = shown || c.seen[own]
		}
		if shown && !strings.Contains(m.kind, "(rename/rename)") {
			continue
		}
		if err := note(paths, m.text); err != nil {
			return err
		}
	}
	for _, path := range slices.Clone(c.named) {
		if !c.seen[path] && !slices.Contains(c.others, path) {
			if err := note([]string{path}, "git could not decide about "+path); err != nil {
				return err
			}
		}
	}
	return nil
}

// free returns the first name for a second version that nothing in the tree or on the disk has.
func (c *combining) free(path, ext string) string {
	dir, base := slashpath.Split(path)
	stem := strings.TrimSuffix(base, ext)
	if stem == "" {
		stem, ext = base, "" // the name of a file like .gitignore is no extension
	}
	stem = strings.TrimSuffix(stem, otherVersionMark)
	for n := 1; ; n++ {
		end := otherVersionMark + ext
		if n > 1 {
			end = otherVersionMark + "-" + strconv.Itoa(n) + ext
		}
		cut := stem
		if len(cut)+len(end) > fileNameMax {
			cut = strings.ToValidUTF8(cut[:max(fileNameMax-len(end), 0)], "")
		}
		name := dir + cut + end
		_, err := os.Lstat(filepath.Join(c.dir, filepath.FromSlash(name)))
		if (errors.Is(err, fs.ErrNotExist) || err != nil && n > 1000) && !c.taken(name) {
			return name
		}
	}
}

// taken reports a name of the tree, a directory of it included. The disk of a Mac does not tell large letters from small ones.
func (c *combining) taken(name string) bool {
	for path := range c.files {
		if strings.EqualFold(path, name) || len(path) > len(name) && path[len(name)] == '/' && strings.EqualFold(path[:len(name)], name) {
			return true
		}
	}
	return false
}

// treeWith writes the tree with the edits through an index of its own.
func (r *resultRun) treeWith(ctx context.Context, dir, tree string, edits []treeEdit) (string, error) {
	if len(edits) == 0 {
		return tree, nil
	}
	id, err := r.g.Identify(ctx, dir)
	if err != nil {
		return "", err
	}
	temp, err := os.MkdirTemp(id.GitDir, "breans-index-")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(temp) }()
	env := []string{"GIT_INDEX_FILE=" + filepath.Join(temp, "index")}
	if _, err := r.with(ctx, dir, env, nil, "read-tree", tree); err != nil {
		return "", err
	}
	var input strings.Builder
	for _, e := range edits {
		if e.oid == "" {
			e.treeEntry = treeEntry{mode: "0", oid: strings.Repeat("0", len(tree))}
		}
		fmt.Fprintf(&input, "%s %s\t%s\x00", e.mode, e.oid, e.path)
	}
	if _, err := r.with(ctx, dir, env, strings.NewReader(input.String()), "update-index", "-z", "--index-info"); err != nil {
		return "", err
	}
	out, err := r.with(ctx, dir, env, nil, "write-tree")
	if err != nil {
		return "", err
	}
	if !hexName(line(out)) {
		return "", ErrGit
	}
	return line(out), nil
}

// mergeText is the message of the commit of a merge. The names are written in plain ASCII, so no setting of the encoding changes them.
func mergeText(subject, other string, c combined) string {
	var text strings.Builder
	text.WriteString(subject + "\n\n" + trailerMerge + other + "\n")
	for _, file := range c.files {
		key := trailerFile
		if slices.Contains(c.others, file) {
			key = trailerOther
		}
		text.WriteString(key + strconv.QuoteToASCII(file) + "\n")
	}
	return text.String()
}

// mergeRecord is a merge as the history of the box names it.
type mergeRecord struct {
	ours, theirs  string
	files, others []string
}

// mergeRecords reads the merges between the start of the box and its tip, the newest first.
func (r *resultRun) mergeRecords(ctx context.Context, tip, start string) ([]mergeRecord, error) {
	args := []string{"log", "-z", "--fixed-strings", "--grep=" + trailerMerge, "--format=%P%n%B", tip}
	if hexName(start) {
		args = append(args, "^"+start)
	}
	out, err := r.run(ctx, append(args, "--")...)
	if err != nil {
		return nil, err
	}
	var records []mergeRecord
	for entry := range strings.SplitSeq(out, "\x00") {
		head, body, _ := strings.Cut(entry, "\n")
		parents := strings.Fields(head)
		if len(parents) != 2 {
			continue
		}
		rec, mine := mergeRecord{ours: parents[0], theirs: parents[1]}, false
		for l := range strings.SplitSeq(body, "\n") {
			if v, ok := strings.CutPrefix(l, trailerMerge); ok {
				mine = v == rec.theirs
			} else if v, ok := strings.CutPrefix(l, trailerFile); ok {
				if name, err := strconv.Unquote(v); err == nil {
					rec.files = append(rec.files, name)
				}
			} else if v, ok := strings.CutPrefix(l, trailerOther); ok {
				if name, err := strconv.Unquote(v); err == nil {
					rec.files, rec.others = append(rec.files, name), append(rec.others, name)
				}
			}
		}
		if mine {
			records = append(records, rec)
		}
	}
	return records, nil
}

// versionReader returns the texts of the paths a version has.
type versionReader func(ctx context.Context, paths []string) (map[string]string, error)

// inTree reads a version from a tree or a commit.
func (r *resultRun) inTree(tree string) versionReader {
	return func(ctx context.Context, paths []string) (map[string]string, error) {
		files, err := r.filesOf(ctx, tree)
		if err != nil {
			return nil, err
		}
		return r.contents(ctx, files, paths)
	}
}

// onDisk reads the version a checkout holds now.
func onDisk(dir string) versionReader {
	return func(_ context.Context, paths []string) (map[string]string, error) {
		texts := map[string]string{}
		for _, path := range paths {
			file := filepath.Join(dir, filepath.FromSlash(path))
			info, err := os.Lstat(file)
			if err != nil {
				if _, isPath := errors.AsType[*fs.PathError](err); isPath && !errors.Is(err, fs.ErrPermission) {
					continue // the file is gone, or a directory of its path is a file now
				}
				return nil, err
			}
			texts[path] = ""
			if info.Mode().IsRegular() {
				raw, err := os.ReadFile(file) //nolint:gosec // a file of the merge this program made in the copy
				if err != nil {
					return nil, err
				}
				texts[path] = string(raw)
			}
		}
		return texts, nil
	}
}

// conflictLine is a line git writes between two versions, or what a careless hand left of it.
var conflictLine = regexp.MustCompile(`(?m)^(?:<{7,} .*|\|{7,} .*|={7}|>{7,} .*)\r?$`)

// unresolved names the files of the merge that hold a conflict line neither version had, and the second versions that are still there. A text may
// speak of conflicts or underline a title: a line one of the versions already had is no trace of the merge.
func (r *resultRun) unresolved(ctx context.Context, rec mergeRecord, now versionReader) ([]string, error) {
	if len(rec.files) == 0 {
		return nil, nil
	}
	texts, err := now(ctx, rec.files)
	if err != nil {
		return nil, err
	}
	var left, marked []string
	for _, file := range rec.files {
		text, there := texts[file]
		switch {
		case !there:
		case slices.Contains(rec.others, file):
			left = append(left, file)
		case conflictLine.MatchString(text):
			marked = append(marked, file)
		}
	}
	if len(marked) == 0 {
		return left, nil
	}
	had := map[string][]string{}
	for _, version := range []string{rec.ours, rec.theirs} {
		texts, err := r.inTree(version)(ctx, marked)
		if err != nil {
			return nil, err
		}
		for file, text := range texts {
			had[file] = append(had[file], conflictLines(text)...)
		}
	}
	for _, file := range marked {
		if slices.ContainsFunc(conflictLines(texts[file]), func(l string) bool { return !slices.Contains(had[file], l) }) {
			left = append(left, file)
		}
	}
	return left, nil
}

func conflictLines(text string) []string {
	lines := conflictLine.FindAllString(text, -1)
	for i := range lines {
		lines[i] = strings.TrimSuffix(lines[i], "\r")
	}
	return lines
}

// openMerge finds the newest merge of the box that is not finished.
func (r *resultRun) openMerge(ctx context.Context, tip, start string, now versionReader) (mergeRecord, []string, error) {
	records, err := r.mergeRecords(ctx, tip, start)
	if err != nil {
		return mergeRecord{}, nil, err
	}
	for _, rec := range records {
		if left, err := r.unresolved(ctx, rec, now); err != nil || len(left) > 0 {
			return rec, left, err
		}
	}
	return mergeRecord{}, nil, nil
}

// earlierMerge returns the merge that stands in the way of a new one: one that is not finished, or the one of other itself.
func (r *resultRun) earlierMerge(ctx context.Context, tip, start, other string, now versionReader) (workstate.BoxMerge, bool, error) {
	rec, left, err := r.openMerge(ctx, tip, start, now)
	if err != nil {
		return workstate.BoxMerge{}, false, err
	}
	if len(left) > 0 {
		return workstate.BoxMerge{PartHead: rec.ours, OtherHead: rec.theirs, Files: rec.files, Unresolved: left}, true, nil
	}
	if has, err := r.g.IsAncestor(ctx, r.p.Folder, other, tip); err != nil || !has {
		return workstate.BoxMerge{}, false, err
	}
	records, err := r.mergeRecords(ctx, tip, start)
	if err != nil {
		return workstate.BoxMerge{}, false, err
	}
	for _, rec := range records {
		if rec.theirs == other {
			return workstate.BoxMerge{PartHead: rec.ours, OtherHead: other, Files: rec.files}, true, nil
		}
	}
	return workstate.BoxMerge{PartHead: tip, OtherHead: other}, true, nil
}

// projectMergeFinished refuses a child whose merge still waits for a decision.
func (g *Git) projectMergeFinished(ctx context.Context, reg projectRegistration, tip string) error {
	intent, err := reg.intent()
	if err != nil {
		return err
	}
	r, err := g.openResult(ctx, workstate.ResultPlace{Folder: reg.path})
	if err != nil {
		return err
	}
	_, left, err := r.openMerge(ctx, tip, intent.Base, onDisk(reg.path))
	if err != nil {
		return err
	}
	if len(left) > 0 {
		return &workstate.ProjectMergeLeft{Files: left}
	}
	return nil
}

// ProjectMerge implements [workstate.ProjectBoxDisk].
func (g *Git) ProjectMerge(ctx context.Context, parent, key, other string) (workstate.BoxMerge, error) {
	reg, err := g.projectRegistration(ctx, parent, key)
	if err != nil {
		return workstate.BoxMerge{}, err
	}
	tip, err := reg.childTip(ctx, g)
	if err != nil {
		return workstate.BoxMerge{}, err
	}
	intent, err := reg.intent()
	if err != nil {
		return workstate.BoxMerge{}, err
	}
	r, err := g.openResult(ctx, workstate.ResultPlace{Folder: reg.path})
	if err != nil {
		return workstate.BoxMerge{}, err
	}
	records, err := r.mergeRecords(ctx, tip, intent.Base)
	if err != nil {
		return workstate.BoxMerge{}, err
	}
	for _, rec := range records {
		if rec.theirs == other {
			left, err := r.unresolved(ctx, rec, onDisk(reg.path))
			return workstate.BoxMerge{PartHead: rec.ours, OtherHead: other, Files: rec.files, Unresolved: left}, err
		}
	}
	return workstate.BoxMerge{}, errProjectBoxUnsafe
}

// MergeIntoBox implements [workstate.ProjectBoxDisk]. The commit is made before the checkout moves to it, so a stop between the two leaves the box
// as it was.
func (g *Git) MergeIntoBox(ctx context.Context, parent, key, other string, admit func(context.Context) error) (workstate.BoxMerge, error) {
	reg, err := g.projectRegistration(ctx, parent, key)
	if err != nil {
		return workstate.BoxMerge{}, err
	}
	tip, err := g.idleChildTip(ctx, reg)
	if err != nil {
		return workstate.BoxMerge{}, err
	}
	head, err := g.projectHead(ctx, parent)
	if err != nil {
		return workstate.BoxMerge{}, err
	}
	if known, err := g.IsAncestor(ctx, parent, other, head); err != nil || !known {
		return workstate.BoxMerge{}, errProjectBoxUnsafe
	}
	intent, err := reg.intent()
	if err != nil {
		return workstate.BoxMerge{}, err
	}
	r, err := g.openResult(ctx, workstate.ResultPlace{Folder: reg.path})
	if err != nil {
		return workstate.BoxMerge{}, err
	}
	if merge, found, err := r.earlierMerge(ctx, tip, intent.Base, other, onDisk(reg.path)); err != nil || found {
		return merge, err
	}
	if clean, err := g.cleanProjectTree(ctx, reg.path); err != nil || !clean {
		return workstate.BoxMerge{}, workstate.ErrProjectBoxDirty
	}
	plan, err := r.combine(ctx, reg.path, tip, other)
	if errors.Is(err, errSecretConflict) {
		return workstate.BoxMerge{}, &workstate.ProjectBoxConflict{PartHead: tip, OtherHead: other}
	}
	if err != nil {
		return workstate.BoxMerge{}, err
	}
	commit, err := g.projectCommit(ctx, reg.path, plan.tree, mergeText("Combine two finished changes", other, plan), tip, other)
	if err != nil {
		return workstate.BoxMerge{}, err
	}
	if err := admit(ctx); err != nil {
		return workstate.BoxMerge{}, err
	}
	if current, err := reg.childTip(ctx, g); err != nil || current != tip {
		return workstate.BoxMerge{}, errProjectBoxUnsafe
	}
	if err := r.moveBox(ctx, reg.path, commit); err != nil {
		return workstate.BoxMerge{}, err
	}
	return r.madeMerge(ctx, plan, tip, other, reg.path)
}

// moveBox puts the made commit into the checkout. It is not cut short by the end of the program that asked.
func (r *resultRun) moveBox(ctx context.Context, dir, commit string) error {
	ctx = context.WithoutCancel(ctx)
	if _, err := r.fastForward(ctx, dir, commit); err != nil {
		return err
	}
	if now, err := r.with(ctx, dir, nil, nil, "rev-parse", "--verify", "HEAD^{commit}"); err != nil {
		return err
	} else if line(now) != commit {
		return ErrGit
	}
	return nil
}

func (r *resultRun) madeMerge(ctx context.Context, plan combined, ours, theirs, dir string) (workstate.BoxMerge, error) {
	left, err := r.unresolved(ctx, mergeRecord{ours: ours, theirs: theirs, files: plan.files, others: plan.others}, onDisk(dir))
	return workstate.BoxMerge{PartHead: ours, OtherHead: theirs, Files: plan.files, Unresolved: left}, err
}

// MergeOwnerIntoBox implements [workstate.OwnerMerger].
func (g *Git) MergeOwnerIntoBox(ctx context.Context, p workstate.ResultPlace, admit func(context.Context) error) (workstate.BoxMerge, string, error) {
	merge, word, err := g.mergeOwnerIntoBox(ctx, p, admit)
	if errors.Is(err, ErrGit) {
		return workstate.BoxMerge{}, work.ResultGitRefused, nil
	}
	return merge, word, err
}

func (g *Git) mergeOwnerIntoBox(ctx context.Context, p workstate.ResultPlace, admit func(context.Context) error) (workstate.BoxMerge, string, error) {
	none := workstate.BoxMerge{}
	if p.Copy == "" {
		return none, work.ResultNoCopy, nil
	}
	if _, err := g.Identify(ctx, p.Folder); errors.Is(err, workstate.ErrBoxMissing) || errors.Is(err, workstate.ErrBoxNotRepository) {
		return none, work.ResultFolderMissing, nil
	}
	if busy, err := g.operationIn(ctx, p.Copy); errors.Is(err, workstate.ErrBoxMissing) || errors.Is(err, workstate.ErrBoxNotRepository) {
		return none, work.ResultNoCopy, nil
	} else if err != nil {
		return none, "", err
	} else if busy {
		return none, work.ResultCopyUnfinished, nil
	}
	r, err := g.openResult(ctx, p)
	if err != nil {
		return none, "", err
	}
	f, word, err := r.facts(ctx)
	switch {
	case err != nil || word != "":
		return none, word, err
	case f.hold != "":
		return none, f.hold, nil // what stands in the folder now is not a version the owner has finished
	}
	if merge, found, err := r.earlierMerge(ctx, f.tip, p.BaseCommit, f.head, r.inTree(f.tree)); err != nil || found {
		return merge, "", err
	}
	if len(f.conflict) == 0 {
		return workstate.BoxMerge{PartHead: f.tip, OtherHead: f.head}, "", nil
	}
	if err := admit(ctx); err != nil {
		return none, "", err
	}
	tip := f.tip
	if f.dirty {
		if tip, err = r.saveCopy(ctx, f); err != nil {
			return none, "", err
		}
	}
	ours, theirs := tip, f.head
	if apart, err := r.returnedApart(ctx, f); err != nil {
		return none, "", err
	} else if apart {
		// The owner took an earlier transfer back. Merged by its history alone, that return would take the work of the team out of the copy.
		if ours, theirs, err = r.sidesFrom(ctx, f.base, tip, f.head); err != nil {
			return none, "", err
		}
	}
	plan, err := r.combine(ctx, p.Copy, ours, theirs)
	if errors.Is(err, errSecretConflict) {
		return none, work.ResultConflict, nil
	}
	if err != nil {
		return none, "", err
	}
	if step, err := r.admits(ctx, resultFacts{head: tip}, plan.tree); err != nil || step.Reason != "" {
		return none, step.Reason, err
	}
	commit, err := r.commit(ctx, plan.tree, mergeText("Breans: закоммиченная версия папки внесена в копию команды", f.head, plan), false, tip, f.head)
	if err != nil {
		return none, "", err
	}
	if err := r.moveBox(ctx, p.Copy, commit); err != nil {
		return none, "", err
	}
	merge, err := r.madeMerge(ctx, plan, tip, f.head, p.Copy)
	return merge, "", err
}
