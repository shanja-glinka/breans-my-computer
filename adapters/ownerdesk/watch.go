package ownerdesk

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/ownereventsv1"
)

// The owner may ask to be told about new files in an allowed folder (D-225 item 7). The names stay on the computer: what leaves it is the name
// of the folder and how many files came.

const watchFile = "watch.json"

// watchedEntries bounds a folder that is watched; a larger one is not read to the end every minute.
const watchedEntries = 20000

// settling is how long a file must rest before it is counted: one still being written or downloaded is not there yet.
const settling = time.Minute

// watchState is what is known of a watched folder: the marks of the names seen, never the names.
type watchState struct {
	WatchedAt time.Time       `json:"watchedAt"`
	Batch     int             `json:"batch"`
	Changed   time.Time       `json:"changed"`
	Seen      map[string]bool `json:"seen"`
}

// ErrMoved reports an allowed folder that is no longer the directory the owner chose, or that cannot be read.
var ErrMoved = errors.New("ownerdesk: the allowed folder was moved or cannot be read")

// ErrTooLarge reports a folder with too many files to watch.
var ErrTooLarge = errors.New("ownerdesk: too many files to watch")

// At returns the desk of the data directory of the work core without making it: a computer where no folder was ever allowed has none.
func At(dataDir string) Desk { return Desk{dir: filepath.Join(dataDir, "desk")} }

// Watch turns telling about new files in an allowed folder on or off. What lies there now is not new.
func (d Desk) Watch(ctx context.Context, name string, on bool, now time.Time) (Folder, error) {
	var out Folder
	err := d.change(ctx, func(all []Folder) ([]Folder, error) {
		i := slices.IndexFunc(all, func(f Folder) bool { return sameName(f.Name, name) })
		if i < 0 {
			return nil, ErrUnknown
		}
		if on == (all[i].WatchedAt != nil) {
			out = all[i]
			return all, nil
		}
		states := map[string]watchState{}
		if err := d.read(watchFile, &states); err != nil {
			return nil, err
		}
		all[i].WatchedAt = nil
		delete(states, all[i].Path)
		if on {
			seen, _, _, err := all[i].entries(nil, time.Time{})
			if err != nil {
				return nil, err
			}
			at := now.UTC().Truncate(time.Second)
			all[i].WatchedAt = &at
			states[all[i].Path] = watchState{WatchedAt: at, Seen: seen}
		}
		out = all[i]
		return all, d.write(watchFile, states)
	})
	return out, err
}

// entries reads the names of the folder as marks. With what was seen before it also counts the new ones that rest since the moment; one that
// does not is left out of the marks for the next look.
func (f Folder) entries(before map[string]bool, restedBy time.Time) (seen map[string]bool, fresh int, settled bool, err error) {
	info, err := os.Lstat(f.Path)
	if err != nil || !info.IsDir() || !f.Holds(info) {
		return nil, 0, false, ErrMoved
	}
	dir, err := os.Open(f.Path)
	if err != nil {
		return nil, 0, false, ErrMoved
	}
	defer func() { _ = dir.Close() }()
	list, err := dir.ReadDir(watchedEntries + 1)
	if err != nil && len(list) == 0 && !errors.Is(err, io.EOF) {
		return nil, 0, false, ErrMoved
	}
	if len(list) > watchedEntries {
		return nil, 0, false, ErrTooLarge
	}
	seen, settled = make(map[string]bool, len(list)), true
	for _, e := range list {
		if !e.Type().IsRegular() || unfinished(e.Name()) {
			continue
		}
		sum := sha256.Sum256([]byte(f.Path + "\x00" + e.Name()))
		mark := hex.EncodeToString(sum[:8])
		if before != nil && !before[mark] {
			info, err := e.Info()
			if err != nil {
				continue
			}
			if info.ModTime().After(restedBy) && info.ModTime().Before(restedBy.Add(2*settling)) {
				settled = false
				continue
			}
			fresh++
		}
		seen[mark] = true
	}
	return seen, fresh, settled, nil
}

// unfinished reports a hidden file or the partial file of a download.
func unfinished(name string) bool {
	lower := strings.ToLower(name)
	return strings.HasPrefix(name, ".") || strings.HasPrefix(name, "~$") ||
		slices.Contains([]string{".part", ".partial", ".crdownload", ".download", ".tmp", ".opdownload"}, filepath.Ext(lower))
}

// NewFiles counts the files that came to the watched folders since the last time. told keeps them as known; without it the same batch comes
// again under the same number. A folder whose time of change is the same is not read.
func (d Desk) NewFiles(_ context.Context, now time.Time) (found []ownereventsv1.FolderFiles, told func(context.Context) error, err error) {
	all, err := d.Folders()
	if err != nil || !slices.ContainsFunc(all, func(f Folder) bool { return f.WatchedAt != nil }) {
		return nil, nil, err
	}
	states := map[string]watchState{}
	if err := d.read(watchFile, &states); err != nil {
		return nil, nil, err
	}
	next := map[string]watchState{}
	for _, f := range all {
		state, known := states[f.Path]
		if f.WatchedAt == nil || !known || !state.WatchedAt.Equal(*f.WatchedAt) {
			continue
		}
		info, err := os.Lstat(f.Path)
		if err != nil || !state.Changed.IsZero() && info.ModTime().Equal(state.Changed) {
			continue
		}
		seen, fresh, settled, err := f.entries(state.Seen, now.Add(-settling))
		if err != nil {
			continue // moved, closed or grown too large: nothing is known of it now
		}
		after := state
		after.Seen, after.Changed = seen, time.Time{}
		if settled {
			after.Changed = info.ModTime()
		}
		if fresh > 0 {
			after.Batch++
			found = append(found, ownereventsv1.FolderFiles{Folder: f.Name, Number: strconv.FormatInt(state.WatchedAt.Unix(), 10) + "." + strconv.Itoa(after.Batch), Count: fresh})
		}
		next[f.Path] = after
	}
	if len(next) == 0 {
		return nil, nil, nil
	}
	return found, func(ctx context.Context) error {
		unlock, err := d.lock(ctx)
		if err != nil {
			return err
		}
		defer unlock()
		current := map[string]watchState{}
		if err := d.read(watchFile, &current); err != nil {
			return err
		}
		for path, state := range next {
			// The owner may have turned the folder off, or on anew, since it was read.
			if have, ok := current[path]; ok && have.WatchedAt.Equal(state.WatchedAt) && have.Batch <= state.Batch {
				current[path] = state
			}
		}
		return d.write(watchFile, current)
	}, nil
}
