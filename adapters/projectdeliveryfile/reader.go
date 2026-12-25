// Package projectdeliveryfile reads monitor observations from the private Work Core data directory.
package projectdeliveryfile

import (
	"context"
	"errors"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/safefile"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// Reader opens only fixed-name ordinary files below the private data directory.
type Reader struct {
	dataDir string
}

// New returns a read-only source for the owner's project-delivery directory.
func New(dataDir string) Reader { return Reader{dataDir: dataDir} }

// ReadProjectDeliveryConfig returns the bounded exact bytes of the pinned monitor configuration.
func (r Reader) ReadProjectDeliveryConfig(ctx context.Context, digest string) ([]byte, error) {
	return r.read(ctx, digest, ".json", 4096)
}

// ReadProjectDeliveryReceipt returns the current bounded signed observation for the monitor.
func (r Reader) ReadProjectDeliveryReceipt(ctx context.Context, digest string) ([]byte, error) {
	return r.read(ctx, digest, ".receipt.json", 8192)
}

func (r Reader) read(ctx context.Context, digest, suffix string, limit int64) ([]byte, error) {
	if !work.ValidProjectDeliveryMonitor(digest) {
		return nil, errors.New("invalid delivery monitor digest")
	}
	root, err := safefile.Open(ctx, r.dataDir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	dir, err := root.Subdir(ctx, "project-delivery")
	if err != nil {
		return nil, err
	}
	defer func() { _ = dir.Close() }()
	return dir.Read(ctx, digest+suffix, limit)
}
