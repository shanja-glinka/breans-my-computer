package hostworker

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// The read access of a box to its repository (IMPL-071, finding N17). A box is a git worktree: its folder holds a file `.git`
// that names a directory inside the git directory of the owner's repository, which lies outside the work folder, and the
// closed read policy of a turn then leaves every git command of the shell with "not a git repository".
//
// The computer does not open the git directory of the repository: its configuration, the files it includes, the
// configurations of submodules and of other worktrees, the logs and the fetch records may hold addresses with a login, and no
// scan of them is complete. It builds a view instead, a directory of its own outside the work folder and outside the writable
// session area, and tells git of the tools to use it as the common directory (GIT_COMMON_DIR):
//
//   - config: written by the computer from a short list of keys of the repository's configuration (format version, object
//     format and the settings that change what `git status` reports); nothing else of the owner's configuration is in it;
//   - HEAD: a copy of the HEAD of the repository when it has the ordinary form, a fixed value otherwise;
//   - objects, refs, packed-refs: symbolic links to the ones of the repository;
//   - info/exclude and shallow (the boundary of a shallow history): copies.
//
// What may hold an address stays closed: the logs, the fetch records and the states of unfinished operations of the worktree
// are not among the files opened, and a repository whose objects name another store (objects/info/alternates,
// objects/info/http-alternates) gets no view at all.
//
// The tools may read the view, the objects, the refs and four files of the worktree itself (its HEAD, its index and the two
// pointers). They can write none of them: commits stay with the tools of the role, which the computer runs with the real repository. When any
// check below fails the turn runs as before and the roles read git through their tools.

// Bounds of what the check reads.
const (
	// maxGitPointerBytes bounds the `.git` file of a worktree and the file that points back at it.
	maxGitPointerBytes = 4 << 10
	// maxGitConfigBytes bounds the configuration of the repository; a larger one is not read and opens nothing.
	maxGitConfigBytes = 1 << 20
	// maxGitExcludeBytes bounds info/exclude; a larger one is left out of the view.
	maxGitExcludeBytes = 64 << 10
)

// Reasons the repository of a box stays closed. They are codes for the log, never a path or a value.
const (
	// boxGitNotWorktree: the folder is not a git worktree the repository knows (an ordinary repository, no repository, or a
	// `.git` file that does not match the record of the repository).
	boxGitNotWorktree = "not_a_worktree"
	// boxGitUnsupported: the repository uses a format the view does not carry (an extension, a configuration of the worktree
	// of its own, a file in the directory of the worktree the view does not expect, a platform without the checks).
	boxGitUnsupported = "unsupported_repository"
	// boxGitUnreadable: a file of the check could not be read or is larger than its bound, or the view could not be written.
	boxGitUnreadable = "unreadable"
)

// boxGitView is what a turn in a box gets: the paths its tools may read besides the folder, and the variables of their
// environment.
type boxGitView struct {
	Reads []string
	Env   []string
}

// shallowList is the file of the boundary of a shallow history: object names, one a line.
var shallowList = regexp.MustCompile(`^(([0-9a-f]{40}|[0-9a-f]{64})\n)*$`)

// plainHead is the HEAD of a repository in its ordinary forms: a branch, or a commit.
var plainHead = regexp.MustCompile(`^(ref: refs/heads/[A-Za-z0-9._/-]{1,200}|[0-9a-f]{40}|[0-9a-f]{64})$`)

// buildBoxGitView checks that folder is a box of a repository and writes the view into viewDir, which it makes anew. folder
// is the checked real path of the work folder; viewDir is a directory of the computer the tools cannot write. It returns the
// view, or the reason nothing is opened. It holds:
//
//   - `.git` in folder is a regular file "gitdir: <absolute path>", and that path is <common>/worktrees/<name>, with no
//     symbolic link on its way;
//   - the record of the repository points back with the very same text: <common>/worktrees/<name>/gitdir is exactly
//     "<folder>/.git", so a `.git` file an agent rewrote to name the record another repository keeps for another path opens
//     nothing, whatever links the agent made inside its folder;
//   - <common> is a git directory (HEAD, objects, refs) that neither holds the folder nor lies in it;
//   - the objects of the repository name no other store;
//   - the configuration of the repository names no extension but the object format.
func buildBoxGitView(folder, viewDir string) (view boxGitView, closed string) {
	pointer := filepath.Join(folder, ".git")
	raw, ok := readRegular(pointer, maxGitPointerBytes)
	if !ok {
		return boxGitView{}, boxGitNotWorktree
	}
	gitdir, found := strings.CutPrefix(strings.TrimRight(string(raw), "\r\n"), "gitdir: ")
	if !found || !filepath.IsAbs(gitdir) || filepath.Clean(gitdir) != gitdir || filepath.Base(filepath.Dir(gitdir)) != "worktrees" {
		return boxGitView{}, boxGitNotWorktree
	}
	if resolved, err := filepath.EvalSymlinks(gitdir); err != nil || resolved != gitdir {
		return boxGitView{}, boxGitNotWorktree
	}
	common := filepath.Dir(filepath.Dir(gitdir))
	back, ok := readRegular(filepath.Join(gitdir, "gitdir"), maxGitPointerBytes)
	if !ok || strings.TrimRight(string(back), "\r\n") != pointer {
		return boxGitView{}, boxGitNotWorktree
	}
	if !isDir(filepath.Join(common, "objects")) || !isDir(filepath.Join(common, "refs")) {
		return boxGitView{}, boxGitNotWorktree
	}
	if boxWithin(common, folder) || boxWithin(folder, common) || boxWithin(common, viewDir) || boxWithin(folder, viewDir) {
		return boxGitView{}, boxGitNotWorktree
	}
	// A store of objects that names another one holds an address or a path of the owner: such a repository gets no view.
	for _, name := range []string{"alternates", "http-alternates"} {
		switch _, err := os.Lstat(filepath.Join(common, "objects", "info", name)); {
		case err == nil:
			return boxGitView{}, boxGitUnsupported
		case !errors.Is(err, os.ErrNotExist):
			return boxGitView{}, boxGitUnreadable // not known to be absent
		}
	}
	// A split index keeps a part of itself in a file of its own (sharedindex.<hash>) the view does not open: git could not
	// read the index, so such a worktree gets no view.
	entries, err := os.ReadDir(gitdir)
	if err != nil {
		return boxGitView{}, boxGitUnreadable
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "sharedindex.") {
			return boxGitView{}, boxGitUnsupported
		}
	}
	config, ok := readRegular(filepath.Join(common, "config"), maxGitConfigBytes)
	if !ok {
		return boxGitView{}, boxGitUnreadable
	}
	viewConfig, ok := boxViewConfig(string(config))
	if !ok {
		return boxGitView{}, boxGitUnsupported
	}
	head := "ref: refs/heads/main"
	if text, ok := readRegular(filepath.Join(common, "HEAD"), maxGitPointerBytes); ok {
		if line := strings.TrimRight(string(text), "\r\n"); plainHead.MatchString(line) {
			head = line
		}
	} else {
		return boxGitView{}, boxGitNotWorktree
	}
	if err := os.RemoveAll(viewDir); err != nil {
		return boxGitView{}, boxGitUnreadable
	}
	if err := os.MkdirAll(filepath.Join(viewDir, "info"), 0o700); err != nil {
		return boxGitView{}, boxGitUnreadable
	}
	files := map[string]string{"config": viewConfig, "HEAD": head + "\n"}
	if exclude, ok := readRegular(filepath.Join(common, "info", "exclude"), maxGitExcludeBytes); ok {
		files[filepath.Join("info", "exclude")] = string(exclude)
	}
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(viewDir, name), []byte(text), 0o600); err != nil {
			return boxGitView{}, boxGitUnreadable
		}
	}
	// The boundary of a shallow history is read from the common directory, which is the view now: without it git walks past
	// the boundary into commits the repository does not have.
	if _, err := os.Lstat(filepath.Join(common, "shallow")); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return boxGitView{}, boxGitUnreadable // not known to be absent
		}
	} else {
		shallow, ok := readRegular(filepath.Join(common, "shallow"), maxGitConfigBytes)
		if !ok || !shallowList.Match(shallow) {
			return boxGitView{}, boxGitUnsupported
		}
		if err := os.WriteFile(filepath.Join(viewDir, "shallow"), shallow, 0o600); err != nil {
			return boxGitView{}, boxGitUnreadable
		}
	}
	// Of the directory of the worktree the tools read four files and nothing else: its logs, its fetch record and the states
	// of unfinished operations may hold addresses.
	reads := []string{viewDir}
	for _, name := range []string{"HEAD", "index", "commondir", "gitdir"} {
		file := filepath.Join(gitdir, name)
		if info, err := os.Lstat(file); err != nil || !info.Mode().IsRegular() {
			return boxGitView{}, boxGitUnsupported
		}
		reads = append(reads, file)
	}
	for _, name := range []string{"objects", "refs", "packed-refs"} {
		target := filepath.Join(common, name)
		if _, err := os.Lstat(target); err != nil {
			if name == "packed-refs" && errors.Is(err, os.ErrNotExist) {
				continue // absent until git packs the refs
			}
			return boxGitView{}, boxGitUnreadable
		}
		if resolved, err := filepath.EvalSymlinks(target); err != nil || resolved != target {
			return boxGitView{}, boxGitUnsupported
		}
		if err := os.Symlink(target, filepath.Join(viewDir, name)); err != nil {
			return boxGitView{}, boxGitUnreadable
		}
		reads = append(reads, target)
	}
	// GIT_OPTIONAL_LOCKS=0 keeps `git status` from trying to refresh the index it cannot write.
	return boxGitView{Reads: reads, Env: []string{"GIT_COMMON_DIR=" + viewDir, "GIT_OPTIONAL_LOCKS=0"}}, ""
}

// The keys the view carries from the configuration of the repository, with the values each may have. Everything else of the
// owner's configuration stays out.
var (
	boxConfigSection = regexp.MustCompile(`^\[([A-Za-z0-9.-]+)(\s+"(?:[^"\\]|\\.)*")?\]$`)
	boxConfigEntry   = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9-]*)\s*=\s*([A-Za-z0-9]+)$`)
	boxConfigKey     = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]*`)
)

// boxConfigValue reports whether the view carries the key and whether the value is one it may have.
func boxConfigValue(key, value string) (carried, allowed bool) {
	switch key {
	case "core.repositoryformatversion":
		return true, value == "0" || value == "1"
	case "core.filemode", "core.ignorecase", "core.precomposeunicode", "core.symlinks":
		return true, value == "true" || value == "false"
	case "core.autocrlf":
		return true, value == "true" || value == "false" || value == "input"
	case "extensions.objectformat":
		return true, value == "sha1" || value == "sha256"
	}
	return false, false
}

// boxViewConfig writes the configuration of the view from the text of the repository's configuration: the keys
// boxConfigValue carries that have a plain value there, and `bare = false`. It reports false when the repository names an extension
// the view does not carry, or when a line of the sections it reads (core, extensions) is not a plain `key = value`: the format
// version or an extension could then be misread. Lines of every other section are never looked at.
func boxViewConfig(text string) (string, bool) {
	got := map[string]string{}
	section := ""
	for line := range strings.SplitSeq(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") {
			m := boxConfigSection.FindStringSubmatch(line)
			if m == nil {
				return "", false
			}
			section = strings.ToLower(m[1])
			if m[2] != "" {
				section = "" // a subsection: none of the keys of the view is in one
			}
			continue
		}
		if section != "core" && section != "extensions" {
			continue
		}
		m := boxConfigEntry.FindStringSubmatch(line)
		if m == nil {
			if section == "extensions" {
				return "", false
			}
			// A line of [core] that is not a plain `key = word`. When its key is one the view carries, the value is written
			// in a form this reader does not take (quotes, a comment after it, no value at all): the view would then differ
			// from what git uses, and `git status` would report other changes, so there is no view. Any other key (an
			// editor, a path, a quoted text) is left out.
			name := boxConfigKey.FindString(line)
			if carried, _ := boxConfigValue("core."+strings.ToLower(name), ""); carried || name == "" {
				return "", false
			}
			if strings.HasSuffix(line, `\`) {
				return "", false // a continued line could hide the next key
			}
			continue
		}
		key, value := section+"."+strings.ToLower(m[1]), strings.ToLower(m[2])
		if section == "extensions" && key != "extensions.objectformat" {
			return "", false
		}
		if carried, allowed := boxConfigValue(key, value); carried {
			if !allowed {
				return "", false
			}
			got[key] = value
		}
	}
	var b strings.Builder
	b.WriteString("[core]\n")
	version := got["core.repositoryformatversion"]
	if version == "" {
		version = "0"
	}
	if got["extensions.objectformat"] != "" {
		version = "1"
	}
	b.WriteString("\trepositoryformatversion = " + version + "\n\tbare = false\n")
	for _, key := range []string{"core.filemode", "core.ignorecase", "core.precomposeunicode", "core.symlinks", "core.autocrlf"} {
		if v := got[key]; v != "" {
			b.WriteString("\t" + strings.TrimPrefix(key, "core.") + " = " + v + "\n")
		}
	}
	if v := got["extensions.objectformat"]; v != "" {
		b.WriteString("[extensions]\n\tobjectformat = " + v + "\n")
	}
	return b.String(), true
}

// isDir reports whether path is a directory itself, not a link to one.
func isDir(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.IsDir()
}

// boxWithin reports whether path is dir or lies inside it; both are clean absolute paths.
func boxWithin(dir, path string) bool {
	return path == dir || strings.HasPrefix(path, dir+string(filepath.Separator))
}
