//go:build !darwin && !linux

package hostfiles

import (
	"context"
	"io"
	"os"
)

// Fail-closed twin of the real implementation: a platform without descriptor-relative syscalls and a no-replace rename
// stores, reads and copies nothing, as the box check of the host worker reads nothing there.

// Store is the canonical file store; unusable on this platform.
type Store struct{}

// Root is a pinned directory; unusable on this platform.
type Root struct{}

// TurnBudget is the byte budget of a turn's copies.
type TurnBudget struct{}

// OpenStore always fails: the platform cannot keep the store safely.
func OpenStore(Config) (*Store, error) {
	return nil, refuse(ReasonUnsupported, "no descriptor-relative file operations")
}

// Close does nothing.
func (*Store) Close() error { return nil }

// Used is zero.
func (*Store) Used() int64 { return 0 }

// NeedsRoom is false: nothing is stored here.
func (*Store) NeedsRoom(int64) bool { return false }

// Put always fails.
func (*Store) Put(context.Context, string, io.Reader, int64) (PutResult, error) {
	return PutResult{}, ErrUnsupported
}

// Open always fails.
func (*Store) Open(string) (*os.File, error) { return nil, ErrUnsupported }

// Stat always fails.
func (*Store) Stat(string) (FileInfo, error) { return FileInfo{}, ErrUnsupported }

// Remove always fails.
func (*Store) Remove(string) error { return ErrUnsupported }

// Capture always fails.
func (*Store) Capture(context.Context, *Root, string, string, Filter, int64) (PutResult, error) {
	return PutResult{}, ErrUnsupported
}

// Materialize always fails.
func (*Store) Materialize(context.Context, *Root, *TurnBudget, string, string, bool) (Copy, error) {
	return Copy{}, ErrUnsupported
}

// Evict always fails.
func (*Store) Evict(*Root, *TurnBudget, int64) (int64, error) { return 0, ErrUnsupported }

// Release always fails.
func (*Store) Release(*Root, *TurnBudget) error { return ErrUnsupported }

// Sweep always fails.
func (*Store) Sweep(SweepInput) (SweepResult, error) { return SweepResult{}, ErrUnsupported }

// OpenRoot always fails.
func OpenRoot(string) (*Root, error) { return nil, ErrUnsupported }

// Path is empty.
func (*Root) Path() string { return "" }

// Close does nothing.
func (*Root) Close() error { return nil }

// OpenSource always fails.
func (*Root) OpenSource(string, Filter, int64) (*os.File, error) { return nil, ErrUnsupported }

// NewTurnBudget returns a budget that nothing can use here.
func NewTurnBudget(int64) *TurnBudget { return &TurnBudget{} }

// Used is zero.
func (*TurnBudget) Used() int64 { return 0 }
