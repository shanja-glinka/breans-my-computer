// Package taskjournal durably records proven instrumental runtime stops.
package taskjournal

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"sync"
	"syscall"

	task "github.com/shanja-glinka/agent-threads/services/main/internal/domain/instrumental"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/instrumental"
)

// Journal owns an existing private supervisor root, separate from credentials
// and task files. Immutable fsynced stop records survive a worker restart.
type Journal struct {
	root *os.Root
	mu   sync.Mutex
}

var _ ports.RuntimeJournal = (*Journal)(nil)

// New verifies the trusted root is private. The caller owns its lifetime.
func New(root *os.Root) (*Journal, error) {
	if root == nil {
		return nil, task.ErrIntegrity
	}
	info, err := root.Stat(".")
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		return nil, task.ErrIntegrity
	}
	return &Journal{root: root}, nil
}

type record struct {
	TaskID           string `json:"taskId"`
	DefinitionDigest string `json:"definitionDigest"`
	AttemptID        string `json:"attemptId"`
	HostID           string `json:"hostId"`
	Fence            int64  `json:"fence"`
	WorkspaceDigest  string `json:"workspaceDigest"`
	RuntimeDigest    string `json:"runtimeDigest"`
	OutputDigest     string `json:"outputDigest"`
}

// RecordStop publishes a stop only after executor termination and real workspace
// integrity are proven. Reusing an attempt with different content conflicts.
func (j *Journal) RecordStop(ctx context.Context, proof ports.Proof, accepted task.Task, snapshot task.Snapshot, result ports.Result) (task.StopProof, error) {
	if !result.Stopped || proof.AttemptID == "" || proof.HostID == "" || proof.Fence <= 0 || snapshot.Validate(accepted) != nil || !json.Valid(result.Output) {
		return task.StopProof{}, task.ErrIntegrity
	}
	r := record{accepted.ID, accepted.DefinitionDigest(), proof.AttemptID, proof.HostID, proof.Fence, snapshot.Digest, result.RuntimeDigest, task.Digest(result.Output)}
	raw, err := json.Marshal(r)
	if err != nil {
		return task.StopProof{}, err
	}
	stop := task.StopProof{TaskID: accepted.ID, AttemptID: proof.AttemptID, HostID: proof.HostID, Fence: proof.Fence, WorkspaceDigest: snapshot.Digest, RuntimeDigest: result.RuntimeDigest, JournalDigest: task.Digest(raw)}
	if !stop.Valid() {
		return task.StopProof{}, task.ErrIntegrity
	}
	if err := ctx.Err(); err != nil {
		return task.StopProof{}, err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	name := task.Digest([]byte(proof.AttemptID)) + ".json"
	stored, err := read(j.root, name)
	if err == nil {
		if !bytes.Equal(stored, raw) {
			return task.StopProof{}, task.ErrConflict
		}
		return stop, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return task.StopProof{}, err
	}
	tmp := ".stage-" + rand.Text()
	f, err := j.root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return task.StopProof{}, err
	}
	defer func() { _ = j.root.Remove(tmp) }()
	_, writeErr := f.Write(raw)
	if err := errors.Join(writeErr, f.Sync(), f.Close()); err != nil {
		return task.StopProof{}, err
	}
	if err := j.root.Link(tmp, name); err != nil {
		stored, readErr := read(j.root, name)
		if readErr != nil || !bytes.Equal(stored, raw) {
			return task.StopProof{}, errors.Join(task.ErrConflict, err, readErr)
		}
	}
	dir, err := j.root.Open(".")
	if err != nil {
		return task.StopProof{}, err
	}
	if err := errors.Join(dir.Sync(), dir.Close()); err != nil {
		return task.StopProof{}, err
	}
	return stop, nil
}

// Verify compares a reported stop to its real durable journal after a restart.
func (j *Journal) Verify(ctx context.Context, proof task.StopProof) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !proof.Valid() {
		return task.ErrIntegrity
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	raw, err := read(j.root, task.Digest([]byte(proof.AttemptID))+".json")
	if err != nil || task.Digest(raw) != proof.JournalDigest {
		return task.ErrIntegrity
	}
	var stored record
	if json.Unmarshal(raw, &stored) != nil || stored.TaskID != proof.TaskID || stored.AttemptID != proof.AttemptID || stored.HostID != proof.HostID || stored.Fence != proof.Fence || stored.WorkspaceDigest != proof.WorkspaceDigest || stored.RuntimeDigest != proof.RuntimeDigest {
		return task.ErrIntegrity
	}
	return nil
}

func read(root *os.Root, name string) ([]byte, error) {
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > 8192 {
		_ = f.Close()
		return nil, task.ErrIntegrity
	}
	raw, err := io.ReadAll(io.LimitReader(f, 8193))
	return raw, errors.Join(err, f.Close())
}
