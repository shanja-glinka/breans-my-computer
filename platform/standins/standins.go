// Package standins deals with what the Linux sandboxes of the CLIs lay over the folder of a turn.
//
// bubblewrap mounts over paths that exist. For a protected path that does not, it or the CLI makes an empty file or an empty directory
// first and removes it when the command has ended. While the command runs, git lists those files as new ones of the project (see [Ignore]).
// On a slow computer, or when a turn is stopped, some of them stay (seen with Claude Code 2.1.358 and Codex 0.180.0): the project is left
// with an empty .gitmodules, an empty .claude/settings.json and an empty .git/config.lock, and the lock alone keeps git from changing its
// configuration (see [Look]).
package standins

import (
	"cmp"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

// Claude are the files of a folder Claude Code (2.1.358) closes for writing by itself, whatever the profile of the turn says.
func Claude() []string {
	return []string{
		".bash_profile", ".bashrc", ".gitconfig", ".gitmodules", ".idea", ".mcp.json", ".profile", ".ripgreprc", ".zprofile", ".zshrc",
		".claude/agents", ".claude/commands", ".claude/hooks", ".claude/launch.json", ".claude/loop.md", ".claude/output-styles", ".claude/routines",
		".claude/scheduled_tasks.json", ".claude/settings.json", ".claude/settings.local.json", ".claude/skills", ".claude/workflows",
	}
}

// codex are the places our profile closes in every folder and Codex (0.180.0) holds with files of its own mode: only their owner may read
// and write them. No command of a turn can make a file there.
func codex() []string {
	return []string{
		".breans", ".claude", ".codex", ".envrc", ".husky", ".vscode", ".git/breans", ".git/config.worktree", ".git/hooks", ".git/modules",
	}
}

// known are the places both CLIs hold in a folder whatever is in it, seen as mount points inside their commands.
func known() []string {
	return slices.Concat(Claude(), codex(), []string{
		".agents", ".aws", ".claude/.cc-writes", ".git", "node_modules", "node_modules/.bin",
		".git/NOTES_MERGE_WORKTREE", ".git/branches", ".git/commondir", ".git/config.lock", ".git/config.worktree.lock", ".git/glab-cli",
		".git/info", ".git/info/.claude-sandbox-noreplace", ".git/lfs", ".git/lfs/.claude-sandbox-noreplace", ".git/lfs/tmp",
		".git/lfs/tmp/.claude-sandbox-noreplace", ".git/objects/info/.claude-sandbox-noreplace", ".git/objects/info/alternates",
		".git/objects/info/commit-graphs", ".git/objects/info/commit-graphs/.claude-sandbox-noreplace", ".git/remotes", ".git/worktrees",
	})
}

// Is reports whether the file at name, relative to a folder, is a stand-in: an empty file at a place of the sandboxes with the mode they give
// it. bubblewrap and Claude Code make one nobody may write.
func Is(name string, info fs.FileInfo) bool {
	return blank(info) && (info.Mode().Perm() == 0o444 && slices.Contains(known(), name) || info.Mode().Perm() == 0o600 && slices.Contains(codex(), name))
}

func blank(info fs.FileInfo) bool { return info.Mode().IsRegular() && info.Size() == 0 }

// Folder is a work folder with turns in it.
type Folder struct {
	path string
	// root is held open from the first turn to the end of the last, so another directory put in the place of the folder is not touched.
	root *os.Root
	// noted are the names looked at, true for one the profile of a turn closes for writing.
	noted  map[string]bool
	absent []string
	// proc is where the processes of the computer are listed; tests put their own.
	proc string
}

// Look begins to watch a folder and takes down which of the places every sandbox holds are absent now. A folder that cannot be opened is
// left as it is.
func Look(folder string) *Folder {
	f := &Folder{path: folder, noted: map[string]bool{}, proc: "/proc"}
	f.root, _ = os.OpenRoot(folder)
	f.note(known(), false)
	return f
}

// Note takes down the same for the paths the profile of a turn closes for writing, before the turn starts: absolute ones or relative to the
// folder.
func (f *Folder) Note(closed []string) { f.note(closed, true) }

// note counts the stand-ins of an earlier run as absent, so they go with those of this one. A place that cannot be looked at counts as
// present.
func (f *Folder) note(names []string, closed bool) {
	if f.root == nil {
		return
	}
	for _, name := range f.inside(names) {
		if was, seen := f.noted[name]; seen {
			f.noted[name] = was || closed
			continue
		}
		f.noted[name] = closed
		info, err := f.root.Lstat(name)
		if errors.Is(err, fs.ErrNotExist) ||
			err == nil && (Is(name, info) || closed && blank(info) && info.Mode().Perm() == 0o444 || name == ".git" && f.empty(name)) {
			f.absent = append(f.absent, name)
		}
	}
}

// inside are the names under the folder, relative to it.
func (f *Folder) inside(names []string) []string {
	var out []string
	for _, name := range names {
		if filepath.IsAbs(name) {
			rel, err := filepath.Rel(f.path, name)
			if err != nil {
				continue
			}
			name = rel
		}
		if name != "." && filepath.IsLocal(name) {
			out = append(out, filepath.ToSlash(name))
		}
	}
	return out
}

// empty reports a directory with nothing in it.
func (f *Folder) empty(name string) bool {
	dir, err := f.root.Open(name)
	if err != nil {
		return false
	}
	defer func() { _ = dir.Close() }()
	_, err = dir.Readdirnames(1)
	return errors.Is(err, io.EOF)
}

// Sweep removes the stand-ins that came since the folder was looked at, stops watching and returns their number. Only the places noted as
// absent are looked at, and only an empty directory goes, or an empty file: any one at a place the turn could not write, and at the others one
// nobody may write. A place that another sandbox still holds stays; the next turn takes such a file away.
func (f *Folder) Sweep() int {
	if f.root == nil {
		return 0
	}
	defer func() { _ = f.root.Close(); f.root = nil }()
	// What a directory holds goes before the directory.
	slices.SortFunc(f.absent, func(a, b string) int {
		return cmp.Or(strings.Count(b, "/")-strings.Count(a, "/"), strings.Compare(a, b))
	})
	var left []string
	for _, name := range f.absent {
		info, err := f.root.Lstat(name)
		if err == nil && own(info) && (info.IsDir() || blank(info) && (f.noted[name] || info.Mode().Perm() == 0o444 || Is(name, info) || emptied(name))) {
			left = append(left, name)
		}
	}
	held := f.held(left)
	removed := 0
	for _, name := range left {
		if !held[name] && f.root.Remove(name) == nil { // a directory with something in it is refused
			removed++
		}
	}
	return removed
}

// emptied reports a place Claude Code holds with an ordinary empty file.
func emptied(name string) bool {
	return path.Base(name) == "config.worktree" || path.Base(name) == "alternates"
}

func own(info fs.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == os.Geteuid()
}

// held are the names a command holds that still runs in a sandbox: the last command of the turn, or one of the owner's own CLI. Removing such
// a name would take the mount away in every mount namespace, and that command could then write there. A sandbox that is just going away is
// given a moment.
func (f *Folder) held(names []string) map[string]bool {
	held := f.mounted(names)
	for range 3 {
		if len(held) == 0 {
			break
		}
		time.Sleep(200 * time.Millisecond)
		held = f.mounted(names)
	}
	return held
}

// mounted are the names some process of the computer has as a mount point.
func (f *Folder) mounted(names []string) map[string]bool {
	places, held := map[string]string{}, map[string]bool{}
	for _, name := range names {
		places[mountName(filepath.Join(f.path, name))] = name
	}
	if len(places) == 0 {
		return held
	}
	lists, _ := filepath.Glob(filepath.Join(f.proc, "[0-9]*", "mountinfo"))
	for _, list := range lists {
		text, err := os.ReadFile(list) //nolint:gosec // the list of the mounts of a process
		if err != nil {
			continue // the process has ended
		}
		for line := range strings.Lines(string(text)) {
			fields := strings.Fields(line)
			if len(fields) < 5 {
				continue
			}
			if name, ok := places[fields[4]]; ok {
				held[name] = true
			}
		}
	}
	return held
}

// mountName writes a path as the kernel does in a list of mounts.
func mountName(place string) string {
	return strings.NewReplacer(" ", `\040`, "\t", `\011`, "\n", `\012`, `\`, `\134`).Replace(place)
}

// ignoreList is where the git of the tools reads the names it does not list, in their area: their home is in it.
const ignoreList = "home/.config/git/ignore"

// Ignore tells the git of the tools not to list the stand-ins of their sandbox as new files. names are the places of the folder that this
// sandbox closes for writing, absolute or relative: a file the tools can make is never among them, and one that exists now is left out.
//
// area is the directory of the tools, and they may write it: an earlier turn may have left anything there, a link to a file of the owner
// included. Nothing outside it is reached, and the list is made anew.
func Ignore(folder, area string, names []string) error {
	root, err := os.OpenRoot(folder)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	f := &Folder{path: folder, root: root}
	var list strings.Builder
	for _, name := range f.inside(names) {
		if strings.HasPrefix(name, ".git/") || strings.ContainsAny(name, "\r\n") {
			continue
		}
		if info, err := root.Lstat(name); errors.Is(err, fs.ErrNotExist) || err == nil && Is(name, info) {
			list.WriteString("/" + literal(name) + "\n")
		}
	}
	tools, err := os.OpenRoot(area)
	if err != nil {
		return err
	}
	defer func() { _ = tools.Close() }()
	if err := tools.MkdirAll(path.Dir(ignoreList), 0o700); err != nil {
		return err
	}
	if err := tools.Remove(ignoreList); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	out, err := tools.OpenFile(ignoreList, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = out.WriteString(list.String())
	return errors.Join(err, out.Close())
}

// literal writes a name so that a list of ignored files takes it as it is.
func literal(name string) string {
	return strings.NewReplacer(`\`, `\\`, "*", `\*`, "?", `\?`, "[", `\[`, " ", `\ `).Replace(name)
}
