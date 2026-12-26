package projectjobs

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// LatestShot returns a successful look from the requested attempt or, for a result, from the exact tree of the copy.
// LatestShot prefers a page in the result and then a wide window. The automatic cover is never evidence for a participant.
func (s *Service) LatestShot(work, execution, root, tree string) (shot string, at time.Time, ok bool) {
	if execution == "" && tree == "" {
		return "", time.Time{}, false
	}
	jobs, err := s.Store.List()
	if err != nil {
		return "", time.Time{}, false
	}
	const phone = 600
	best := 0
	for _, job := range slices.Backward(jobs) {
		page := job.Request.Page
		if execution != "" && job.Request.ExecutionID != execution || tree != "" && job.State.Tree != tree {
			continue
		}
		if job.Request.Work != work || job.Request.Kind != KindLook || page == nil || job.State.Status != StatusDone || job.State.Reason != "" ||
			job.State.Page == nil || slices.ContainsFunc(job.State.Page.Steps, func(step StepSeen) bool { return !step.OK }) {
			continue
		}
		rank := 1
		if page.Width == 0 || page.Width > phone {
			rank++
		}
		if !strayPage(root, page.Path) {
			rank += 2
		}
		if rank <= best {
			continue
		}
		file := s.Store.Files(job.Request.ID).Cover
		if _, err := os.Stat(file); err != nil {
			continue
		}
		shot, at, ok, best = file, job.State.EndedAt, true, rank
	}
	if !ok && execution == "" {
		file := s.coverPath(work, tree)
		if info, err := os.Lstat(file); err == nil && info.Mode().IsRegular() {
			return file, info.ModTime(), true
		}
	}
	return shot, at, ok
}

// strayPage reports an address of a page file that no folder of the result holds. An address without the name of a page file belongs to the
// server of the project, and nothing is known of it.
func strayPage(root, address string) bool {
	name := path.Base(strings.SplitN(address, "?", 2)[0])
	if ext := strings.ToLower(path.Ext(name)); root == "" || ext != ".html" && ext != ".htm" {
		return false
	}
	found := false
	_ = filepath.WalkDir(root, func(_ string, d os.DirEntry, err error) error {
		switch {
		case err != nil:
			return nil //nolint:nilerr // a folder that cannot be read holds no page to show
		case d.IsDir() && (d.Name() == "node_modules" || d.Name() == ".git"):
			return filepath.SkipDir
		case d.Name() == name:
			found = true
			return filepath.SkipAll
		}
		return nil
	})
	return !found
}

// ResultTree names the copy with the same function that recorded the tree of a participant's look.
func (s *Service) ResultTree(ctx context.Context, folder string) string {
	if s.Tree == nil || folder == "" {
		return ""
	}
	return s.Tree(ctx, folder)
}

// coverPath keeps result pictures outside the numbered jobs so they never reserve a copy or count as a check.
func (s *Service) coverPath(work, tree string) string {
	return filepath.Join(s.Store.root, fmt.Sprintf(".cover-%x-%x.png", sha256.Sum256([]byte(work)), sha256.Sum256([]byte(tree))))
}

// TakeShot tries the root page once per result tree, even across a restart. Only the completed picture becomes visible.
func (s *Service) TakeShot(ctx context.Context, work, folder, tree string) bool {
	if s.Cover == nil || tree == "" || folder == "" || !s.claimShot(ctx, work, folder, tree) {
		return false
	}
	target := s.coverPath(work, tree)
	tmp := target + "." + rand.Text()
	defer func() { _ = os.Remove(tmp) }()
	return s.Cover(ctx, folder, tmp) == nil && s.ResultTree(ctx, folder) == tree && ctx.Err() == nil &&
		os.Rename(tmp, target) == nil
}

// claimShot records the attempt before opening the browser. A new tree need not wait for the previous look.
func (s *Service) claimShot(ctx context.Context, work, folder, tree string) bool {
	mark := filepath.Join(s.Store.root, fmt.Sprintf(".look-%x", sha256.Sum256([]byte(work))))
	release, held, err := lockFile(mark+".lock", true)
	if err != nil || !held {
		return false
	}
	defer release()
	var last string
	if err := readJSON(mark, &last); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false
	}
	if ctx.Err() != nil || last == tree || s.ResultTree(ctx, folder) != tree || writeJSON(mark, tree) != nil {
		return false
	}
	if last != "" {
		_ = os.Remove(s.coverPath(work, last))
	}
	return true
}
