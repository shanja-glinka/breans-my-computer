package hostjournal

import (
	"context"
	"encoding/json"
	"errors"

	task "github.com/shanja-glinka/agent-threads/services/main/internal/domain/instrumental"
	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
)

// SealTaskWait seals the local dispatch after the signed server committed a
// child wait and released its stopped attempt. This accepted-only tombstone is
// never delivered as an ordinary result that could complete the waiting job.
func (j *Journal) SealTaskWait(ctx context.Context, id string, fence int64, stop task.StopProof) error {
	if !stop.Valid() || stop.AttemptID != id || stop.Fence != fence {
		return task.ErrDenied
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.ready(ctx); err != nil {
		return err
	}
	record, found, err := j.read(id, fence)
	if err != nil || !found || !record.Started {
		return errors.Join(task.ErrConflict, err)
	}
	body, err := json.Marshal(stop)
	if err != nil {
		return err
	}
	receipt := orch.Receipt{AttemptID: id, Fence: fence, Kind: orch.ReceiptResult, Seq: 1, Body: body}
	for _, e := range record.Entries {
		if terminal(e.Receipt.Kind) {
			if e.Accepted && e.Digest == digest(receipt) {
				return nil
			}
			return task.ErrConflict
		}
	}
	record.Entries = append(record.Entries, entry{Receipt: receipt, Digest: digest(receipt), Accepted: true})
	return j.save(record)
}
