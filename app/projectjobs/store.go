package projectjobs

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"
	"time"
)

// Store keeps the jobs under one private directory: a numbered directory for each with its request, state, log and picture.
type Store struct {
	root string
	now  func() time.Time
}

// ErrNotFound is returned for a job that does not exist and for one of another copy: the two are not told apart.
var ErrNotFound = errors.New("projectjobs: no such job")

const (
	requestFile = "request.json"
	stateFile   = "state.json"
	stateLock   = "state.lock"
	runLock     = "run.lock"
	storeLock   = ".lock"
	nextFile    = "next"

	maxJSONBytes = 4 << 20
)

// Dir is the directory of the store in the data directory of the work core.
func Dir(dataDir string) string { return filepath.Join(dataDir, "projects") }

// OpenStore creates the directory when it is missing. now is the clock of the state; nil is the clock of the system.
func OpenStore(root string, now func() time.Time) (*Store, error) {
	if err := os.MkdirAll(root, 0o700); err != nil { //nolint:gosec // the private store in the data directory of the work core
		return nil, fmt.Errorf("projectjobs: create the store: %w", err)
	}
	if now == nil {
		now = time.Now
	}
	return &Store{root: root, now: now}, nil
}

func (s *Store) dir(id int) string { return filepath.Join(s.root, strconv.Itoa(id)) }

// Files names the files of a job.
func (s *Store) Files(id int) Files {
	return Files{Log: filepath.Join(s.dir(id), "log.txt"), Shot: filepath.Join(s.dir(id), "page.png"), Cover: filepath.Join(s.dir(id), "cover.png")}
}

// List returns the jobs in the order they were asked for; one that cannot be read is left out.
func (s *Store) List() ([]Job, error) {
	entries, err := os.ReadDir(s.root)
	if err != nil {
		return nil, fmt.Errorf("projectjobs: list: %w", err)
	}
	var ids []int
	for _, e := range entries {
		if id, err := strconv.Atoi(e.Name()); err == nil && id > 0 && e.IsDir() {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	jobs := make([]Job, 0, len(ids))
	for _, id := range ids {
		if job, err := s.Get(id); err == nil {
			jobs = append(jobs, job)
		}
	}
	return jobs, nil
}

// Get reads a job.
func (s *Store) Get(id int) (Job, error) {
	var job Job
	if err := readJSON(filepath.Join(s.dir(id), requestFile), &job.Request); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Job{}, ErrNotFound
		}
		return Job{}, err
	}
	err := readJSON(filepath.Join(s.dir(id), stateFile), &job.State)
	return job, err
}

// Update changes the state of a job under its lock; change reports whether to write.
func (s *Store) Update(id int, change func(*State) bool) (Job, error) {
	release, _, err := lockFile(filepath.Join(s.dir(id), stateLock), true)
	if err != nil {
		return Job{}, err
	}
	defer release()
	job, err := s.Get(id)
	if err != nil || !change(&job.State) {
		return job, err
	}
	return job, writeJSON(filepath.Join(s.dir(id), stateFile), job.State)
}

// add puts a queued job into the store, or returns the one of the store that answers in its place.
func (s *Store) add(r Request, answers func([]Job) (Job, bool)) (Job, error) {
	release, _, err := lockFile(filepath.Join(s.root, storeLock), true)
	if err != nil {
		return Job{}, err
	}
	defer release()
	jobs, err := s.List()
	if err != nil {
		return Job{}, err
	}
	if answers != nil {
		if job, ok := answers(jobs); ok {
			return job, nil
		}
	}
	next := 1
	_ = readJSON(filepath.Join(s.root, nextFile), &next) // the first job of a store has no counter
	for _, job := range jobs {
		next = max(next, job.Request.ID+1)
	}
	if err := writeJSON(filepath.Join(s.root, nextFile), next+1); err != nil {
		return Job{}, err
	}
	r.ID, r.At = next, s.now()
	job := Job{Request: r, State: State{Status: StatusQueued}}
	// The directory appears under its number only with both files in it.
	tmp, err := os.MkdirTemp(s.root, ".new-")
	if err != nil {
		return Job{}, fmt.Errorf("projectjobs: create: %w", err)
	}
	err = errors.Join(writeJSON(filepath.Join(tmp, requestFile), r), writeJSON(filepath.Join(tmp, stateFile), job.State))
	if err == nil {
		err = os.Rename(tmp, s.dir(next))
	}
	if err != nil {
		_ = os.RemoveAll(tmp)
		return Job{}, fmt.Errorf("projectjobs: create: %w", err)
	}
	return job, nil
}

func (s *Store) remove(id int) error { return os.RemoveAll(s.dir(id)) }

// tryRunLock takes the lock the process of a job holds while it lives.
func (s *Store) tryRunLock(id int) (release func(), ok bool, err error) {
	return lockFile(filepath.Join(s.dir(id), runLock), false)
}

func lockFile(path string, wait bool) (release func(), ok bool, err error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600) //nolint:gosec // a lock file of the private store
	if err != nil {
		return nil, false, fmt.Errorf("projectjobs: open a lock: %w", err)
	}
	how := syscall.LOCK_EX
	if !wait {
		how |= syscall.LOCK_NB
	}
	for {
		if err = syscall.Flock(int(f.Fd()), how); !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("projectjobs: lock: %w", err)
	}
	return func() { _ = f.Close() }, true, nil
}

func writeJSON(path string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("projectjobs: encode: %w", err)
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return fmt.Errorf("projectjobs: write: %w", err)
	}
	defer func() { _ = os.Remove(f.Name()) }() //nolint:gosec // gone after the rename; the name is of the private store
	_, err = f.Write(data)
	if err = errors.Join(err, f.Close()); err == nil {
		err = os.Rename(f.Name(), path) //nolint:gosec // both names are of the private store
	}
	if err != nil {
		return fmt.Errorf("projectjobs: write: %w", err)
	}
	return nil
}

func readJSON(path string, v any) error {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0) //nolint:gosec // a file of the private store
	if err != nil {
		return fmt.Errorf("projectjobs: read: %w", err)
	}
	defer func() { _ = f.Close() }()
	if err := json.NewDecoder(io.LimitReader(f, maxJSONBytes)).Decode(v); err != nil {
		return fmt.Errorf("projectjobs: decode %s: %w", filepath.Base(path), err)
	}
	return nil
}
