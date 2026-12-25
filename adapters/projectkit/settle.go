package projectkit

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/projectjobs"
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

// changes lists what differs from the last commit in the copy, by path; ok is false for a folder without git.
func (k *Kit) changes(ctx context.Context, folder string) (map[string]fileState, bool) {
	list, err := k.git(ctx, folder, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--no-renames")
	if err != nil {
		return nil, false
	}
	out := map[string]fileState{}
	for rec := range strings.SplitSeq(list, "\x00") {
		if len(rec) <= 3 {
			continue
		}
		s := fileState{how: rec[:2]}
		if info, err := os.Lstat(filepath.Join(folder, filepath.FromSlash(rec[3:]))); err == nil && !info.IsDir() {
			s.size, s.mode, s.at = info.Size(), info.Mode(), info.ModTime()
		}
		out[rec[3:]] = s
	}
	return out, true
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
func (k *Kit) settle(ctx context.Context, r projectjobs.Request, before map[string]fileState, kept map[string][]byte, out *projectjobs.Outcome) {
	after, ok := k.changes(ctx, r.Folder)
	if !ok {
		return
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
	if r.Write || !r.Own || len(changed) == 0 {
		out.Changed = changed[:min(len(changed), maxShown)]
		return
	}
	root, err := os.OpenRoot(r.Folder)
	if err != nil {
		out.Changed = changed[:min(len(changed), maxShown)]
		return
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
