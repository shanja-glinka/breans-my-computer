package filechange

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/officedoc"
)

// Store is the transaction journal shared by workcore and the host worker.
type Store struct {
	dir  string
	opt  Options
	swap func(*os.File, string, string) error
}

type localFile struct {
	Real, FolderPath  string
	Directory, Parent identity
	Before, Now       stamp
	After             [32]byte
	Edits             []edit
	Rebased           bool
	CopyPath          string
	CopyStamp         stamp
}

type record struct {
	Change
	// Run is [Input.Run] of the set.
	Run         string `json:"run,omitempty"`
	Local       []localFile
	Shown, Gone bool
	Returned    []int
	Active      *activeOrder
	Results     []Result
	Conflicts   bool
	Delivered   []string
}

type activeOrder struct {
	Order
	Direct bool
	Index  int
	Result Result
	Step   *step
}

func (s *Store) now() time.Time { return s.opt.Now().UTC() }

// Open opens the private changes directory used by both local processes.
func Open(dir string, opt Options) (*Store, error) {
	if opt.Folder == nil || opt.CheckName == nil {
		return nil, errors.New("filechange: folder policy is required")
	}
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return nil, errors.New("filechange: journal directory is not private")
	}
	return &Store{dir: dir, opt: opt, swap: exchange}, nil
}

func validID(id string) bool {
	parsed, err := uuid.Parse(id)
	return err == nil && parsed != uuid.Nil && parsed.String() == id
}

func (s *Store) lock(ctx context.Context) (func(), error) {
	f, err := os.OpenFile(filepath.Join(s.dir, ".lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() { _ = f.Close() }, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			_ = f.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			_ = f.Close()
			return nil, ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
}

func (s *Store) stop(name string) error {
	if s.opt.Stop == nil {
		return nil
	}
	return s.opt.Stop(name)
}

func (s *Store) read(id string) (*record, error) {
	if !validID(id) {
		return nil, &Fault{Problem: VersionGone}
	}
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	data, err := root.ReadFile(filepath.Join(id, "change.json"))
	if err != nil {
		return nil, err
	}
	var r record
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, err
	}
	if r.ID != id || len(r.Local) != len(r.Files) || len(r.Files) > MaxFiles || len(r.Items) > MaxItems {
		return nil, errors.New("filechange: invalid journal record")
	}
	return &r, nil
}

func (s *Store) save(r *record) error {
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return durable(filepath.Join(s.dir, r.ID), "change.json", data)
}

func durable(dir, name string, data []byte) error {
	f, err := os.CreateTemp(dir, ".next-")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), filepath.Join(dir, name)); err != nil {
		return err
	}
	return syncPath(dir)
}

func syncPath(path string) error {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0) //nolint:gosec // Only fsync the private journal directory or its generated child.
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	return syncDirectory(f)
}

func (s *Store) blob(id, kind string, i int) string {
	return filepath.Join(s.dir, id, fmt.Sprintf("%s-%d", kind, i+1))
}

func (s *Store) put(id, kind string, i int, data []byte) error {
	path := s.blob(id, kind, i)
	return durable(filepath.Dir(path), filepath.Base(path), data)
}

func (s *Store) clearPreparations() error {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() && strings.HasPrefix(e.Name(), ".preparing-") {
			if err := os.RemoveAll(filepath.Join(s.dir, e.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Store) all() ([]*record, error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, err
	}
	var records []*record
	for _, e := range entries {
		if !e.IsDir() || !validID(e.Name()) {
			continue
		}
		r, err := s.read(e.Name())
		if errors.Is(err, os.ErrNotExist) {
			// A crashed preparation has no durable record and could not touch user files.
			if err := os.RemoveAll(filepath.Join(s.dir, e.Name())); err != nil {
				return nil, err
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		records = append(records, r)
	}
	slices.SortFunc(records, func(a, b *record) int { return a.At.Compare(b.At) })
	return records, nil
}

func publicChange(r *record) Change {
	c := r.Change
	c.Files = slices.Clone(c.Files)
	for i, f := range r.Local {
		if f.CopyPath != "" && f.CopyStamp != (stamp{}) {
			c.Files[i].Path, c.Files[i].Created = f.CopyPath, true
		}
	}
	return c
}

// Pending returns sets to show, still-relevant IDs and outcomes to deliver.
func (s *Store) Pending(ctx context.Context) (Pending, error) {
	unlock, err := s.lock(ctx)
	if err != nil {
		return Pending{}, err
	}
	defer unlock()
	records, err := s.all()
	if err != nil {
		return Pending{}, err
	}
	var p Pending
	for _, r := range records {
		if r.Gone {
			continue
		}
		if r.Active != nil && r.Active.Direct {
			continue
		}
		if r.State == Waiting && s.now().Sub(r.At) >= WaitingFor && r.Active == nil && len(r.Results) == 0 {
			continue
		}
		for _, result := range r.Results {
			if !slices.Contains(r.Delivered, result.OrderID) {
				p.Results = append(p.Results, result)
			}
		}
		if !r.Shown && r.Active == nil && len(p.Shown) < 5 {
			p.Shown = append(p.Shown, publicChange(r))
		}
		if r.Shown && len(p.Held) < 50 && (r.Active != nil || s.now().Before(r.UndoUntil)) {
			p.Held = append(p.Held, r.ID)
		}
	}
	return p, nil
}

// MarkShown records which sets the server already knows.
func (s *Store) MarkShown(ctx context.Context, ids ...string) error {
	unlock, err := s.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	for _, id := range ids {
		r, err := s.read(id)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !r.Shown {
			r.Shown = true
			if err := s.save(r); err != nil {
				return err
			}
		}
	}
	return nil
}

// MarkResults acknowledges delivery without forgetting the outcome of a replayed order.
func (s *Store) MarkResults(ctx context.Context, results ...Result) error {
	unlock, err := s.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	for _, got := range results {
		r, err := s.read(got.ID)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if slices.Contains(r.Delivered, got.OrderID) || !slices.ContainsFunc(r.Results, func(x Result) bool { return x.OrderID == got.OrderID }) {
			continue
		}
		r.Delivered = append(r.Delivered, got.OrderID)
		if err := s.save(r); err != nil {
			return err
		}
	}
	return nil
}

// Drop stops synchronizing a set. An active order or an applied version stays on disk.
func (s *Store) Drop(ctx context.Context, ids ...string) error {
	unlock, err := s.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	for _, id := range ids {
		r, err := s.read(id)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if r.State == Waiting && r.Active == nil && !r.Conflicts && !hasCopy(r) {
			if err := os.RemoveAll(filepath.Join(s.dir, id)); err != nil {
				return err
			}
			continue
		}
		r.Gone = true
		if err := s.save(r); err != nil {
			return err
		}
	}
	return syncPath(s.dir)
}

// untold reports a set the server has not heard the whole of: it was applied and never shown, or an outcome is still to be told. A computer
// that was off line for long keeps it, so the owner's chat learns what became of the press. Twice the ordinary time is the end of it.
func (s *Store) untold(r *record) bool {
	if r.Gone || s.now().Sub(r.At) >= 2*KeepFor {
		return false
	}
	return !r.Shown && r.State == Applied || slices.ContainsFunc(r.Results, func(x Result) bool { return !slices.Contains(r.Delivered, x.OrderID) })
}

func hasCopy(r *record) bool {
	return slices.ContainsFunc(r.Local, func(f localFile) bool { return f.CopyPath != "" })
}

// Sweep frees expired snapshots and makes room for up to reserve bytes.
func (s *Store) Sweep(ctx context.Context) error {
	unlock, err := s.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	return s.sweep(0)
}

func (s *Store) sweep(reserve int64) error {
	records, err := s.all()
	if err != nil {
		return err
	}
	var size int64
	sizes := make(map[string]int64, len(records))
	for _, r := range records {
		dir := filepath.Join(s.dir, r.ID)
		err := filepath.WalkDir(dir, func(_ string, e fs.DirEntry, err error) error {
			if err != nil || e.IsDir() {
				return err
			}
			info, err := e.Info()
			if err == nil {
				sizes[r.ID] += info.Size()
			}
			return err
		})
		if err != nil {
			return err
		}
		size += sizes[r.ID]
	}
	for _, r := range records {
		if r.Active != nil || r.Conflicts || s.untold(r) {
			continue
		}
		age := s.now().Sub(r.At)
		expired := age >= KeepFor || (r.State == Waiting && !hasCopy(r) && age >= WaitingFor)
		if !expired && (size+reserve <= maxBytes || age < WaitingFor) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(s.dir, r.ID)); err != nil {
			return err
		}
		size -= sizes[r.ID]
	}
	if err := syncPath(s.dir); err != nil {
		return err
	}
	if size+reserve > maxBytes {
		return &Fault{Problem: NoSpace}
	}
	return nil
}

func (s *Store) beforeOrAfter(r *record, kind string, i int, expected [32]byte) ([]byte, error) {
	f, err := os.Open(s.blob(r.ID, kind, i))
	if err != nil {
		return nil, &Fault{Problem: VersionGone}
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, officedoc.MaxFileBytes+1))
	if err != nil || len(data) > officedoc.MaxFileBytes || digest(data) != expected {
		return nil, &Fault{Problem: VersionGone}
	}
	return data, nil
}
