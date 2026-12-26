package hostworker

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/skillcatalogv1"
)

// The bounds of the discovery of the skills installed on a personal computer (IMPL-085, D-195 item 11). The owner's Mac holds about
// 5,000 skills today; the bounds leave room for four times that and keep one scan short.
const (
	// localSkillMaxRoots bounds the skill folders one scan walks.
	localSkillMaxRoots = 64
	// localSkillMaxDepth bounds how deep below a skill folder a SKILL.md is looked for.
	localSkillMaxDepth = 4
	// localSkillMaxEntries bounds the directory entries one scan visits.
	localSkillMaxEntries = 400_000
	// localSkillScanBudget bounds the time of one scan; what it did not reach is kept from the scan before.
	localSkillScanBudget = 30 * time.Second
	// localSkillMaxFileBytes bounds a SKILL.md the computer indexes and reads.
	localSkillMaxFileBytes = 256 << 10
	// LocalSkillFile is the name of the file that makes a folder a skill.
	LocalSkillFile = "SKILL.md"
)

// errLocalSkillGone means the skill is no longer where the index found it.
var errLocalSkillGone = errors.New("the skill is no longer on this computer")

// LocalSkillRoot names a provider's discovery directory before any links are resolved.
type LocalSkillRoot struct {
	Path   string
	Origin string
}

// localSkill is one skill the computer found: what it reports to the catalog, and where it lies, which never leaves the computer.
type localSkill struct {
	Origin      string
	Key         string
	Name        string
	Description string
	Digest      string
	// File is the SKILL.md, Dir the folder of the skill.
	File, Dir string
	size      int64
	modified  time.Time
}

// localSkillIndex is the index of the skills of the computer: the last scan, kept by key, and the files it read by path so that an
// unchanged file is not read again.
type localSkillIndex struct {
	mu     sync.Mutex
	skills map[string]localSkill
	// off is nil until the server confirms the switches for this process.
	off       map[string]bool
	confirmed time.Time
	// byFile is replaced whole by each scan and never changed in place, so a scan reads the one it took without the lock (IMPL-085
	// review N02).
	byFile map[string]localSkill
	// stale are the files a read found changed while the scan kept their identity: the next scan reads them again.
	stale map[string]struct{}
	// roots are the real skill folders of the last scan; a read never leaves them.
	roots []string
	// complete is false when the last scan stopped at a bound; the skills it did not reach stay as they were.
	complete bool
}

// scanLocalSkills walks the skill folders roots and returns the index of the skills found in them, reusing the entries of prev whose
// file did not change. A folder that cannot be read is skipped; nothing outside the folders is read, and the SKILL.md files are only
// read, never changed.
func scanLocalSkills(roots []LocalSkillRoot, prev map[string]localSkill, now func() time.Time) (out map[string]localSkill, resolved []string, complete bool) {
	deadline := now().Add(localSkillScanBudget)
	out = map[string]localSkill{}
	complete = true
	visited := 0
	resolved, origins, complete := realSkillRoots(roots)
	if len(resolved) > localSkillMaxRoots {
		resolved, complete = resolved[:localSkillMaxRoots], false
	}
	for _, root := range resolved {
		w := localSkillWalk{root: root, origin: origins[root], roots: resolved, out: out, prev: prev, visited: &visited, deadline: deadline, now: now, dirs: map[string]bool{root: true}}
		ok := w.walk(root, "", 0)
		if w.unread {
			complete = false
		}
		if !ok {
			complete = false
			break
		}
	}
	return out, resolved, complete
}

// realSkillRoots resolves the skill folders that exist to their real paths, once each, in their order. complete is false when a
// folder may exist but could not be resolved: its skills were not seen, which is not their absence (IMPL-085 review F09).
func realSkillRoots(roots []LocalSkillRoot) (out []string, origins map[string]string, complete bool) {
	origins = make(map[string]string)
	complete = true
	for _, root := range roots {
		resolved, err := filepath.EvalSymlinks(root.Path)
		if err != nil {
			if !absent(err) {
				complete = false
			}
			continue
		}
		if _, seen := origins[resolved]; seen {
			continue
		}
		st, err := os.Stat(resolved)
		switch {
		case err != nil:
			if !absent(err) {
				complete = false
			}
		case st.IsDir():
			out = append(out, resolved)
			origins[resolved] = root.Origin
		}
	}
	return out, origins, complete
}

// keepUnverified is what a scan that did not see everything reports: every skill of kept it did not verify stays as it was, and the
// skills it found are admitted after them, the new ones in the order of their keys up to limit, so that a scan at the bound never pushes
// out a skill it could not check (IMPL-085 review F09). Only a complete scan establishes that a skill is gone.
func keepUnverified[T any](found, kept map[string]T, limit int) map[string]T {
	out := make(map[string]T, min(len(found)+len(kept), limit))
	for key, v := range kept {
		if f, ok := found[key]; ok {
			out[key] = f
		} else {
			out[key] = v
		}
	}
	fresh := make([]string, 0, len(found))
	for key := range found {
		if _, ok := kept[key]; !ok {
			fresh = append(fresh, key)
		}
	}
	slices.Sort(fresh)
	for _, key := range fresh {
		if len(out) >= limit {
			break
		}
		out[key] = found[key]
	}
	return out
}

// withinSkillRoots reports whether the real path lies inside one of the real skill folders: discovery and reads never leave them
// (IMPL-085 review 5), so a link that leads elsewhere on the computer is not followed.
func withinSkillRoots(path string, roots []string) bool {
	for _, root := range roots {
		if path == root || strings.HasPrefix(path, root+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// localSkillWalk is one walk of a skill folder.
type localSkillWalk struct {
	origin   string
	root     string
	roots    []string
	out      map[string]localSkill
	prev     map[string]localSkill
	visited  *int
	deadline time.Time
	now      func() time.Time
	// dirs are the real folders the walk entered, so that a link back into the tree is not followed twice.
	dirs map[string]bool
	// unread is set when a folder or a SKILL.md that exists could not be read: the scan did not see everything, so it removes
	// nothing (IMPL-085 review F09). A file or a folder that is gone is an absence, not a gap.
	unread bool
}

// absent reports whether err means the entry is not there, or is deliberately not indexed (too large, not text, a link out of the
// skill folders), rather than that it could not be read.
func absent(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, errLocalSkillGone)
}

// walk indexes the skill in dir, if any, and the folders below it; it is false when a bound of the scan was reached.
func (w *localSkillWalk) walk(dir, rel string, depth int) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if !absent(err) {
			w.unread = true
		}
		return true
	}
	for _, e := range entries {
		*w.visited++
		if *w.visited > localSkillMaxEntries || len(w.out) >= skillcatalogv1.MaxComputerSkills || w.now().After(w.deadline) {
			return false
		}
		name := e.Name()
		path := filepath.Join(dir, name)
		if name == LocalSkillFile && e.Type().IsRegular() {
			w.index(path, dir, rel)
			continue
		}
		if depth+1 > localSkillMaxDepth || name == "node_modules" || name == ".git" || name == "__pycache__" {
			continue
		}
		isDir := e.IsDir()
		if e.Type()&fs.ModeSymlink != 0 {
			// A skill folder often links its skills from another skill folder; a link is followed only when it stays inside the
			// skill folders and leads to a folder not yet walked.
			target, err := filepath.EvalSymlinks(path)
			if err != nil || !withinSkillRoots(target, w.roots) {
				continue
			}
			st, err := os.Stat(target)
			if err != nil || !st.IsDir() || w.dirs[target] {
				continue
			}
			w.dirs[target] = true
			isDir = true
		}
		if !isDir {
			continue
		}
		if !w.walk(path, filepath.Join(rel, name), depth+1) {
			return false
		}
	}
	return true
}

// index adds the skill whose SKILL.md is file; a file the computer cannot read, or larger than the bound, is skipped.
func (w *localSkillWalk) index(file, dir, rel string) {
	st, err := os.Stat(file)
	if err != nil {
		if !absent(err) {
			w.unread = true
		}
		return
	}
	if st.Size() > localSkillMaxFileBytes {
		return
	}
	key := localSkillKey(w.root, rel)
	if old, ok := w.prev[file]; ok && old.Key == key && old.size == st.Size() && old.modified.Equal(st.ModTime()) {
		old.Origin = w.origin
		w.out[key] = old
		return
	}
	text, err := readLocalSkillFile(file, w.roots)
	if err != nil {
		if !absent(err) {
			w.unread = true
		}
		return
	}
	s := describeLocalSkill(text, filepath.Base(dir))
	s.Origin = w.origin
	s.Key, s.File, s.Dir, s.size, s.modified = key, file, dir, st.Size(), st.ModTime()
	w.out[key] = s
}

// localSkillKey names a skill by the start of a digest of where it lies; the place itself never leaves the computer.
func localSkillKey(root, rel string) string {
	sum := sha256.Sum256([]byte(root + "\x00" + filepath.ToSlash(rel)))
	return hex.EncodeToString(sum[:])[:24]
}

// readLocalSkillFile reads a SKILL.md of at most the bound. The file must be a regular file, not a link, whose real path lies inside
// the skill folders roots, and the file opened must be the one checked.
func readLocalSkillFile(path string, roots []string) (string, error) {
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() {
		return "", errLocalSkillGone
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || !withinSkillRoots(resolved, roots) {
		return "", errLocalSkillGone
	}
	f, err := os.Open(resolved)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	if opened, err := f.Stat(); err != nil || !os.SameFile(opened, st) {
		return "", errLocalSkillGone
	}
	data, err := io.ReadAll(io.LimitReader(f, localSkillMaxFileBytes+1))
	if err != nil {
		return "", err
	}
	if len(data) > localSkillMaxFileBytes || !utf8.Valid(data) {
		return "", errLocalSkillGone
	}
	return string(data), nil
}

// localSkillDigest is the fingerprint of the text of a skill.
func localSkillDigest(text string) string {
	sum := sha256.Sum256([]byte(text))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// describeLocalSkill reads the name and the description of a skill from the header of its SKILL.md; a file without a name
// is named by its folder.
func describeLocalSkill(text, folder string) localSkill {
	s := localSkill{Digest: localSkillDigest(text)}
	header := localSkillHeader(text)
	if header != "" {
		s.Name, s.Description = localSkillField(header, "name"), localSkillField(header, "description")
	}
	if strings.TrimSpace(s.Name) == "" {
		s.Name = folder
	}
	s.Name = clipSkillText(strings.TrimSpace(s.Name), skillcatalogv1.MaxNameBytes)
	s.Description = clipSkillText(strings.TrimSpace(s.Description), skillcatalogv1.MaxDescriptionBytes)
	return s
}

// localSkillHeader returns the header of a SKILL.md between its two lines of "---", or nothing.
func localSkillHeader(text string) string {
	text = strings.ReplaceAll(strings.TrimPrefix(text, "\uFEFF"), "\r\n", "\n")
	if !strings.HasPrefix(text, "---\n") {
		return ""
	}
	end := strings.Index(text[4:], "\n---")
	if end < 0 {
		return ""
	}
	return text[4 : 4+end]
}

// localSkillField reads one key of a header the way SKILL.md files write it: `key: value` on one line (quotes removed), a value
// continued on the following indented lines, or the block forms `>` and `|` (with `-` or `+`), whose lines are joined by a
// space and by a line break.
func localSkillField(header, key string) string {
	lines := strings.Split(header, "\n")
	for i, line := range lines {
		k, value, ok := strings.Cut(line, ":")
		if !ok || k != key {
			continue
		}
		value = strings.TrimSpace(value)
		join := " "
		switch strings.TrimRight(value, "-+") {
		case ">":
			value = ""
		case "|":
			value, join = "", "\n"
		}
		var parts []string
		if value != "" {
			parts = append(parts, value)
		}
		for _, next := range lines[i+1:] {
			if next == "" || next[0] != ' ' && next[0] != '\t' {
				break
			}
			parts = append(parts, strings.TrimSpace(next))
		}
		out := strings.Join(parts, join)
		if len(out) >= 2 && (out[0] == '"' && out[len(out)-1] == '"' || out[0] == '\'' && out[len(out)-1] == '\'') {
			out = out[1 : len(out)-1]
		}
		return out
	}
	return ""
}

// clipSkillText cuts s to at most n bytes on a character boundary.
func clipSkillText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}
