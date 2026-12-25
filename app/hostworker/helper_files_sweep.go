package hostworker

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// Bounds of the kept copies of the files of helpers and Works on this computer (D-221 item 5).
const (
	// helperKeptBytesMax is how many bytes of copies the computer holds; past it the oldest go first.
	helperKeptBytesMax int64 = 1 << 30
	// helperKeptAtLeast is how long a copy stays whatever the total is.
	helperKeptAtLeast = 24 * time.Hour
	// helperSweepEvery is how often the program sweeps the copies.
	helperSweepEvery = time.Hour
)

// sweepHelperFilesPeriodically sweeps the kept copies at once and then every [helperSweepEvery] until ctx ends, whether or not
// another helper ever runs on this computer.
func (w *Worker) sweepHelperFilesPeriodically(ctx context.Context) {
	if w.cfg.StateRoot == "" {
		return
	}
	ticker := time.NewTicker(helperSweepEvery)
	defer ticker.Stop()
	for {
		w.sweepKeptHelperFiles()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// sweepKeptHelperFiles removes the kept files, the records of runs and the folders that stayed after their run once they are older
// than [helperKeptFor], then the oldest kept files while they take more than [helperKeptBytesMax], never one younger than
// [helperKeptAtLeast].
func (w *Worker) sweepKeptHelperFiles() {
	now := w.cfg.Now()
	for _, dir := range []string{helperKeptDir, helperRunsDir} {
		root := filepath.Join(w.cfg.StateRoot, dir)
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, e := range entries {
			info, err := e.Info()
			if err == nil && now.Sub(info.ModTime()) > helperKeptFor {
				_ = os.RemoveAll(filepath.Join(root, e.Name()))
			}
		}
	}
	w.sweepHelperFolders(now)
	trimKeptFiles(filepath.Join(w.cfg.StateRoot, helperKeptDir), now, helperKeptBytesMax)
}

// sweepHelperFolders removes the folders of files that stayed after their run, once they are older than [helperKeptFor].
func (w *Worker) sweepHelperFolders(now time.Time) {
	marks := filepath.Join(w.cfg.StateRoot, helperFoldersDir)
	entries, err := os.ReadDir(marks)
	if err != nil {
		return
	}
	for _, e := range entries {
		info, err := e.Info()
		if err != nil || now.Sub(info.ModTime()) <= helperKeptFor {
			continue
		}
		root := filepath.Join(w.cfg.StateRoot, "sessions", e.Name())
		if os.RemoveAll(filepath.Join(root, helperFilesDir)) != nil {
			continue
		}
		// Remove succeeds only on an emptied root.
		_ = os.Remove(root)
		_ = os.Remove(filepath.Join(marks, e.Name()))
	}
}

// trimKeptFiles removes the oldest files under root while they take more than limit bytes, keeping every file younger than
// [helperKeptAtLeast], and then the folders that trimming emptied.
func trimKeptFiles(root string, now time.Time, limit int64) {
	type kept struct {
		path string
		size int64
		at   time.Time
	}
	var files []kept
	var total int64
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return nil //nolint:nilerr // what cannot be read is left for the age sweep
		}
		if info, err := d.Info(); err == nil {
			files, total = append(files, kept{p, info.Size(), info.ModTime()}), total+info.Size()
		}
		return nil
	})
	slices.SortFunc(files, func(a, b kept) int { return a.at.Compare(b.at) })
	for _, f := range files {
		if total <= limit || now.Sub(f.at) < helperKeptAtLeast {
			break
		}
		if os.Remove(f.path) != nil {
			continue
		}
		total -= f.size
		// Remove succeeds only on an emptied folder.
		if dir := filepath.Dir(f.path); dir != root {
			_ = os.Remove(dir)
		}
	}
}
