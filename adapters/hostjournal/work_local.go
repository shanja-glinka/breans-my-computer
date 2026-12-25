package hostjournal

import (
	"context"
	"encoding/json"
	"errors"
	"os"
)

const localWorkJournal = "work-local.snapshot"

// LoadLocalWork reads the durable local shadow of Work leases, attempts and fences.
func (j *Journal) LoadLocalWork(ctx context.Context) (json.RawMessage, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.ready(ctx); err != nil {
		return nil, err
	}
	raw, err := j.root.ReadFile(localWorkJournal)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return raw, err
}

// SaveLocalWork commits one atomic transition of the local Work journal.
func (j *Journal) SaveLocalWork(ctx context.Context, raw json.RawMessage) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.ready(ctx); err != nil {
		return err
	}
	if !json.Valid(raw) {
		return errors.New("invalid local Work journal")
	}
	return j.saveFile(localWorkJournal, raw)
}
