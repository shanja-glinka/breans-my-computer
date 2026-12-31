package projectkit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/projectjobs"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/standins"
)

const (
	maxShown = 20
	// maxKept bounds what is held of the files that were changed before a job, to return them after it.
	maxKept = 64 << 20
)

// fileState is how a file differs from the last commit, and which content it has.
type fileState struct {
	how  string
	size int64
	mode fs.FileMode
	at   time.Time
}

// changes lists what differs from the last commit in the copy, by path; ok is false for a folder without git. The empty files that a Linux
// sandbox holds in the copy while a command of a CLI runs are no change of the project.
func (k *Kit) changes(ctx context.Context, folder string) (map[string]fileState, bool) {
	list, err := k.git(ctx, folder, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--no-renames", "--ignore-submodules=dirty")
	if err != nil {
		return nil, false
	}
	root, err := os.OpenRoot(folder)
	if err != nil {
		return nil, false
	}
	defer func() { _ = root.Close() }()
	out := map[string]fileState{}
	for rec := range strings.SplitSeq(list, "\x00") {
		if len(rec) <= 3 {
			continue
		}
		name := filepath.FromSlash(rec[3:])
		if !filepath.IsLocal(name) {
			return nil, false
		}
		s := fileState{how: rec[:2]}
		if info, err := root.Lstat(name); err == nil && !info.IsDir() {
			if s.how == "??" && runtime.GOOS == "linux" && standins.Is(rec[3:], info) {
				continue
			}
			s.size, s.mode, s.at = info.Size(), info.Mode(), info.ModTime()
		}
		out[rec[3:]] = s
	}
	return out, true
}

// treeOf names the content of the copy, whose changes are list: its commit, and every changed file by its state, its size, its mode and
// its time. It is "" for a copy with submodules, whose changes are not followed. A file whose size and time were put back after a change
// passes for the same. The settings of the project count too, though git does not list them (.env and the like): a check that failed for
// want of them is another check once they are there.
func (k *Kit) treeOf(ctx context.Context, folder string, list map[string]fileState) string {
	root, err := os.OpenRoot(folder)
	if err != nil {
		return ""
	}
	defer func() { _ = root.Close() }()
	if info, err := root.Lstat(".gitmodules"); err == nil && info.Size() > 0 { // an empty one names no submodule
		return ""
	}
	head, err := k.git(ctx, folder, "rev-parse", "--verify", "--quiet", "HEAD^{commit}")
	if err != nil {
		return ""
	}
	sum := sha256.New()
	_, _ = fmt.Fprintf(sum, "%s\x00", strings.TrimSpace(head))
	for _, name := range slices.Sorted(maps.Keys(list)) {
		s := list[name]
		_, _ = fmt.Fprintf(sum, "%s\x00%s\x00%d\x00%o\x00%d\x00", name, s.how, s.size, s.mode, s.at.UnixNano())
	}
	ignored, err := k.git(ctx, folder, "ls-files", "-z", "--others", "--ignored", "--exclude-standard", "--directory")
	if err != nil {
		return ""
	}
	for name := range strings.SplitSeq(ignored, "\x00") {
		if !strings.HasPrefix(path.Base(name), ".env") || strings.HasSuffix(name, "/") {
			continue
		}
		if info, err := root.Lstat(filepath.FromSlash(name)); err == nil && (runtime.GOOS != "linux" || !standins.Is(name, info)) {
			_, _ = fmt.Fprintf(sum, "%s\x00%d\x00%d\x00", name, info.Size(), info.ModTime().UnixNano())
		}
	}
	return hex.EncodeToString(sum.Sum(nil))
}

// Tree names the content of the copy now, "" for a folder git does not know or cannot name.
func (k *Kit) Tree(ctx context.Context, folder string) string {
	list, ok := k.changes(ctx, folder)
	if !ok {
		return ""
	}
	return k.treeOf(ctx, folder, list)
}

// keep reads the files that were changed before a job, so that a job of a participant who only reads can be undone in them too.
func keep(folder string, before map[string]fileState) map[string][]byte {
	root, err := os.OpenRoot(folder)
	if err != nil {
		return nil
	}
	defer func() { _ = root.Close() }()
	out, room := map[string][]byte{}, int64(maxKept)
	for name, s := range before {
		if !s.mode.IsRegular() || s.at.IsZero() || s.size > room {
			continue
		}
		if raw, err := root.ReadFile(filepath.FromSlash(name)); err == nil {
			out[name] = raw
			room -= int64(len(raw))
		}
	}
	return out
}

// settle names the files of the project a job changed. In a copy no one else works in, a participant who only reads leaves the
// project as it was: a file the job made goes, one that was changed before gets its content back, any other returns to the version
// that is checked (D-223 item 4). What git ignores is the product of a build and stays.
// It returns the name of the copy when the job left nothing changed in it.
func (k *Kit) settle(ctx context.Context, r projectjobs.Request, before map[string]fileState, kept map[string][]byte, out *projectjobs.Outcome) (tree string) {
	after, ok := k.changes(ctx, r.Folder)
	if !ok {
		return ""
	}
	var changed []string
	for name, s := range after {
		if before[name] != s {
			changed = append(changed, name)
		}
	}
	for name := range before {
		if _, still := after[name]; !still {
			changed = append(changed, name)
		}
	}
	slices.Sort(changed)
	if len(changed) == 0 {
		return k.treeOf(ctx, r.Folder, after)
	}
	if r.Write || !r.Own {
		out.Changed = changed[:min(len(changed), maxShown)]
		return ""
	}
	root, err := os.OpenRoot(r.Folder)
	if err != nil {
		out.Changed = changed[:min(len(changed), maxShown)]
		return ""
	}
	defer func() { _ = root.Close() }()
	for _, name := range changed {
		list := &out.Restored
		if !k.restore(ctx, root, name, before, after, kept) {
			list = &out.Changed
		}
		if len(*list) < maxShown {
			*list = append(*list, name)
		}
	}
	return k.Tree(ctx, r.Folder)
}

func (k *Kit) restore(ctx context.Context, root *os.Root, name string, before, after map[string]fileState, kept map[string][]byte) bool {
	at := filepath.FromSlash(name)
	old, was := before[name]
	raw, held := kept[name]
	switch {
	case held:
		// The whole content first, the replacement after it: a full disk or a stop leaves the file as the command left it.
		next := at + ".breans-restore"
		_ = root.Remove(next)
		if root.MkdirAll(filepath.Dir(at), 0o755) == nil && root.WriteFile(next, raw, old.mode.Perm()) == nil && root.Rename(next, at) == nil {
			_ = root.Chtimes(at, old.at, old.at) // the file is the same one again
			return true
		}
		_ = root.Remove(next)
		return false
	case was && old.at.IsZero() && old.how != "??": // it was deleted
		return root.Remove(at) == nil
	case was:
		return false
	case after[name].how == "??":
		return root.Remove(at) == nil
	}
	_, err := k.git(ctx, root.Name(), "checkout-index", "--force", "--", name)
	return err == nil
}
