package meetings

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Store keeps the jobs under one private directory: one numbered directory per job with request.json, state.json,
// control.jsonl, transcript.jsonl and its locks. Every directory is 0700 and every file 0600.
type Store struct {
	root string
	now  func() time.Time
}

// ErrNotFound is returned for a job that does not exist, and for one of another scope: the two are not told apart.
var ErrNotFound = errors.New("meetings: no such job")

const (
	requestFile    = "request.json"
	stateFile      = "state.json"
	controlFile    = "control.jsonl"
	transcriptFile = "transcript.jsonl"
	stateLockFile  = "state.lock"
	runLockFile    = "run.lock"
	storeLockFile  = ".lock"
	nextFile       = "next"
	audioDir       = "audio"
	profilesDir    = "profiles"
	signedInSuffix = ".signed-in"

	maxJSONBytes       = 256 << 10
	maxTranscriptBytes = 16 << 20
)

// Dir is the directory of the store in the data directory of the work core.
func Dir(dataDir string) string { return filepath.Join(dataDir, "meetings") }

// OpenStore creates the directory when it is missing and refuses one that others may enter. now is the clock of the state.
func OpenStore(root string, now func() time.Time) (*Store, error) {
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, fmt.Errorf("meetings: create the store: %w", err)
	}
	st, err := os.Lstat(root)
	if err != nil {
		return nil, fmt.Errorf("meetings: read the store: %w", err)
	}
	if !st.IsDir() || st.Mode().Perm()&0o077 != 0 {
		return nil, errors.New("meetings: the store must be a directory only its owner may enter (0700)")
	}
	if now == nil {
		now = time.Now
	}
	return &Store{root: root, now: now}, nil
}

// JobDir is the private directory of a job.
func (s *Store) JobDir(id int) string { return filepath.Join(s.root, strconv.Itoa(id)) }

// lockPath takes an exclusive lock on the file; without wait it reports false when another holds it.
func lockPath(path string, wait bool) (release func(), ok bool, err error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600) //nolint:gosec // path is a lock file of the private store
	if err != nil {
		return nil, false, fmt.Errorf("meetings: open a lock: %w", err)
	}
	how := syscall.LOCK_EX
	if !wait {
		how |= syscall.LOCK_NB
	}
	for {
		err = syscall.Flock(int(f.Fd()), how)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("meetings: lock: %w", err)
	}
	return func() { _ = f.Close() }, true, nil
}

// TryRunLock takes the lock the process of a job holds while it runs.
func (s *Store) TryRunLock(id int) (release func(), ok bool, err error) {
	return lockPath(filepath.Join(s.JobDir(id), runLockFile), false)
}

// Running reports that a process holds the job now.
func (s *Store) Running(id int) (bool, error) {
	release, ok, err := s.TryRunLock(id)
	if err != nil {
		return false, err
	}
	if ok {
		release()
	}
	return !ok, nil
}

// Exclusive runs fn while no other process creates a job.
func (s *Store) Exclusive(fn func() error) error {
	release, _, err := lockPath(filepath.Join(s.root, storeLockFile), true)
	if err != nil {
		return err
	}
	defer release()
	return fn()
}

// writeFile replaces a file of the store in one step: a reader sees the old content or the new one.
func writeFile(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return fmt.Errorf("meetings: write: %w", err)
	}
	defer func() { _ = os.Remove(f.Name()) }() // gone after the rename
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		return fmt.Errorf("meetings: write: %w", err)
	}
	return nil
}

func writeJSON(path string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("meetings: encode: %w", err)
	}
	return writeFile(path, data)
}

func readLimited(path string, limit int64) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0) //nolint:gosec // path is a file of the private store
	if err != nil {
		return nil, fmt.Errorf("meetings: read: %w", err)
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, limit))
	if err != nil {
		return nil, fmt.Errorf("meetings: read: %w", err)
	}
	return data, nil
}

func readJSON(path string, v any) error {
	data, err := readLimited(path, maxJSONBytes)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("meetings: decode %s: %w", filepath.Base(path), err)
	}
	return nil
}

// Create adds a queued job under the next number; prepare, when given, puts the files of the job into its directory before
// the job appears. The caller holds [Store.Exclusive].
func (s *Store) Create(r Request, prepare func(dir string) error) (Job, error) {
	next := 1
	if data, err := readLimited(filepath.Join(s.root, nextFile), 32); err == nil {
		if n, err := strconv.Atoi(string(data)); err == nil && n > next {
			next = n
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return Job{}, err
	}
	ids, err := s.ids()
	if err != nil {
		return Job{}, err
	}
	if len(ids) > 0 && ids[len(ids)-1] >= next {
		next = ids[len(ids)-1] + 1
	}
	if err := writeFile(filepath.Join(s.root, nextFile), []byte(strconv.Itoa(next+1))); err != nil {
		return Job{}, err
	}
	now := s.now()
	r.Version, r.ID, r.CreatedAt = 1, next, now
	job := Job{Request: r, State: State{Status: StatusQueued, UpdatedAt: now}}
	staging, err := os.MkdirTemp(s.root, ".new-*")
	if err != nil {
		return Job{}, fmt.Errorf("meetings: create a job: %w", err)
	}
	defer func() { _ = os.RemoveAll(staging) }() // gone after the rename
	if prepare != nil {
		if err := prepare(staging); err != nil {
			return Job{}, err
		}
	}
	if err := writeJSON(filepath.Join(staging, requestFile), job.Request); err != nil {
		return Job{}, err
	}
	if err := writeJSON(filepath.Join(staging, stateFile), job.State); err != nil {
		return Job{}, err
	}
	if err := os.Rename(staging, s.JobDir(next)); err != nil {
		return Job{}, fmt.Errorf("meetings: create a job: %w", err)
	}
	return job, nil
}

func (s *Store) ids() ([]int, error) {
	entries, err := os.ReadDir(s.root)
	if err != nil {
		return nil, fmt.Errorf("meetings: list: %w", err)
	}
	var ids []int
	for _, e := range entries {
		if n, err := strconv.Atoi(e.Name()); err == nil && n > 0 && e.IsDir() && strconv.Itoa(n) == e.Name() {
			ids = append(ids, n)
		}
	}
	slices.Sort(ids)
	return ids, nil
}

// List returns every readable job in the order of the numbers; a job that cannot be read is left out.
func (s *Store) List() ([]Job, error) {
	ids, err := s.ids()
	if err != nil {
		return nil, err
	}
	jobs := make([]Job, 0, len(ids))
	for _, id := range ids {
		if job, err := s.Load(id); err == nil {
			jobs = append(jobs, job)
		}
	}
	return jobs, nil
}

// Load reads one job.
func (s *Store) Load(id int) (Job, error) {
	request, err := s.request(id)
	if err != nil {
		return Job{}, err
	}
	job := Job{Request: request}
	return job, readJSON(filepath.Join(s.JobDir(id), stateFile), &job.State)
}

// request reads what never changes of a job: who it belongs to is decided before its state is read.
func (s *Store) request(id int) (Request, error) {
	var request Request
	if id <= 0 {
		return request, ErrNotFound
	}
	err := readJSON(filepath.Join(s.JobDir(id), requestFile), &request)
	if errors.Is(err, fs.ErrNotExist) {
		return request, ErrNotFound
	}
	if err == nil && request.ID != id {
		err = ErrNotFound
	}
	return request, err
}

// ProfileDir is the browser profile of a platform the owner may sign in to, and whether the owner has.
func (s *Store) ProfileDir(platform string) (dir string, signedIn bool) {
	dir = filepath.Join(s.root, profilesDir, filepath.Base(platform))
	_, err := os.Stat(dir + signedInSuffix)
	return dir, err == nil
}

// MarkSignedIn records that the owner went through the sign-in of the platform.
func (s *Store) MarkSignedIn(platform string) error {
	dir, _ := s.ProfileDir(platform)
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return fmt.Errorf("meetings: keep a sign-in: %w", err)
	}
	return writeFile(dir+signedInSuffix, []byte(s.now().Format(time.RFC3339)))
}

// Update changes the state of a job under its lock and returns the job with the new state. change returns false to leave the
// state as it is. A terminal state is never changed.
func (s *Store) Update(id int, change func(*State) bool) (Job, error) {
	release, _, err := lockPath(filepath.Join(s.JobDir(id), stateLockFile), true)
	if errors.Is(err, fs.ErrNotExist) {
		return Job{}, ErrNotFound
	}
	if err != nil {
		return Job{}, err
	}
	defer release()
	job, err := s.Load(id)
	if err != nil || job.State.Status.Terminal() {
		return job, err
	}
	next := job.State
	if !change(&next) {
		return job, nil
	}
	if next.Status.Terminal() && next.EndedAt.IsZero() {
		next.EndedAt = s.now()
	}
	if err := writeJSON(filepath.Join(s.JobDir(id), stateFile), next); err != nil {
		return job, err
	}
	job.State = next
	return job, nil
}

// appendLine adds one line to a file of a job in a single write.
func (s *Store) appendLine(id int, name string, v any, limit int64) error {
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("meetings: encode: %w", err)
	}
	f, err := os.OpenFile(filepath.Join(s.JobDir(id), name), os.O_WRONLY|os.O_APPEND|os.O_CREATE|syscall.O_NOFOLLOW, 0o600) //nolint:gosec // a file of the private store
	if err != nil {
		return fmt.Errorf("meetings: append: %w", err)
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		return fmt.Errorf("meetings: append: %w", err)
	}
	if st.Size()+int64(len(data)) >= limit {
		return fmt.Errorf("meetings: %s reached its limit", name)
	}
	if _, err := f.Write(append(data, '\n')); err != nil {
		return fmt.Errorf("meetings: append: %w", err)
	}
	return nil
}

// lines decodes the whole lines of a file of a job; an unfinished last line is left for the next read.
func lines[T any](path string, limit int64) ([]T, error) {
	data, err := readLimited(path, limit)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	data = data[:bytes.LastIndexByte(data, '\n')+1]
	var out []T
	scan := bufio.NewScanner(bytes.NewReader(data))
	scan.Buffer(make([]byte, 0, 64<<10), maxJSONBytes)
	for scan.Scan() {
		var v T
		if json.Unmarshal(scan.Bytes(), &v) == nil {
			out = append(out, v)
		}
	}
	return out, scan.Err()
}

// Command adds a command to the job.
func (s *Store) Command(id int, op string) error {
	return s.appendLine(id, controlFile, Command{Op: op, At: s.now()}, maxJSONBytes)
}

// Commands lists the commands of the job in their order.
func (s *Store) Commands(id int) ([]Command, error) {
	return lines[Command](filepath.Join(s.JobDir(id), controlFile), maxJSONBytes)
}

// AppendUtterance adds one line to the transcript.
func (s *Store) AppendUtterance(id int, u Utterance) error {
	return s.appendLine(id, transcriptFile, u, maxTranscriptBytes)
}

// Transcript reads the whole transcript.
func (s *Store) Transcript(id int) ([]Utterance, error) {
	return lines[Utterance](filepath.Join(s.JobDir(id), transcriptFile), maxTranscriptBytes)
}

// dropTranscript starts the transcript of a job anew.
func (s *Store) dropTranscript(id int) error {
	if err := os.Remove(filepath.Join(s.JobDir(id), transcriptFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("meetings: drop a transcript: %w", err)
	}
	return nil
}

// cleanUp drops what a finished job needs no more: the sound and the copy of the recording.
func (s *Store) cleanUp(job Job) error {
	dir := s.JobDir(job.Request.ID)
	err := os.RemoveAll(filepath.Join(dir, audioDir))
	if name := job.Request.Input; name != "" && name == filepath.Base(name) {
		if rerr := os.Remove(filepath.Join(dir, name)); rerr != nil && !errors.Is(rerr, fs.ErrNotExist) {
			err = errors.Join(err, rerr)
		}
	}
	if err != nil {
		return fmt.Errorf("meetings: drop the sound of a job: %w", err)
	}
	return nil
}

// Remove drops a job with its transcript.
func (s *Store) Remove(id int) error {
	if err := os.RemoveAll(s.JobDir(id)); err != nil {
		return fmt.Errorf("meetings: remove a job: %w", err)
	}
	return nil
}

// dropStaging removes what creations of jobs that were cut off left behind.
func (s *Store) dropStaging(before time.Time) {
	entries, err := os.ReadDir(s.root)
	if err != nil {
		return
	}
	for _, e := range entries {
		if info, err := e.Info(); err == nil && strings.HasPrefix(e.Name(), ".new-") && info.ModTime().Before(before) {
			_ = os.RemoveAll(filepath.Join(s.root, e.Name()))
		}
	}
}
