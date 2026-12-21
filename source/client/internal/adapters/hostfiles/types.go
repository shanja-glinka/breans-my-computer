package hostfiles

import "time"

// Default ages of the sweeper (the accepted design: temporary files older than an hour, published files without a
// kernel record older than a day).
const (
	// DefaultTempMaxAge is the age after which a left-over temporary file is removed.
	DefaultTempMaxAge = time.Hour
	// DefaultOrphanMaxAge is the age after which a published file without a kernel record is removed.
	DefaultOrphanMaxAge = 24 * time.Hour
)

// Config configures a Store.
type Config struct {
	// Dir is the absolute store directory. It must be outside every work folder and session, so that the agent of a turn
	// cannot write there; it is created (0700) by path, it is admin-owned.
	Dir string
	// MaxTotalBytes bounds the published bytes of the store; Put refuses with ReasonStoreFull beyond it. Zero is unlimited.
	MaxTotalBytes int64
	// MaxWorkBytes bounds the bytes one work holds; the sweeper evicts confirmed files of a work above it. Zero is unlimited.
	MaxWorkBytes int64
	// TempMaxAge and OrphanMaxAge default to DefaultTempMaxAge and DefaultOrphanMaxAge, which are also their floors: a smaller
	// value is raised to the default, because the accepted minimum retention must hold whatever is configured.
	TempMaxAge, OrphanMaxAge time.Duration
}

// PutResult describes the bytes a Put or Capture stored.
type PutResult struct {
	// Size is the number of bytes stored.
	Size int64
	// SHA256 is the lowercase hex digest of exactly those bytes.
	SHA256 string
	// Reused is true when the id already held the same bytes and nothing was written.
	Reused bool
}

// FileInfo describes a stored file.
type FileInfo struct {
	// Size is the stored byte count.
	Size int64
	// ModTime is the time the file was published (stamped under the id lock at publication).
	ModTime time.Time
}

// Copy is a materialized copy inside a session.
type Copy struct {
	// RelPath is the path of the copy relative to the session: attachments/<id>-<safe name>.
	RelPath string
	// Name is the file name part, <id>-<safe name>.
	Name string
	// Size is the byte count of the copy.
	Size int64
}

// SweepInput is what one sweep needs from the rest of the host. Nil callbacks are the safe default: Known nil means
// everything is known (no orphan is removed), Busy nil means nothing is busy, Confirmed nil means nothing may be evicted
// to meet a limit, WorkOf nil means no per-work accounting.
type SweepInput struct {
	// Now is the time the ages are measured against.
	Now time.Time
	// Known reports whether the kernel has a record of the file id.
	Known func(id string) bool
	// Busy reports a file in use (an upload or a turn needs it); a busy file is never removed.
	Busy func(id string) bool
	// Confirmed reports a file Core confirmed stored, which may be evicted to meet a local limit.
	Confirmed func(id string) bool
	// Reserve is the number of bytes the caller is about to add: the sweep gives up confirmed files until the store has that much room under
	// MaxTotalBytes, not only until it is under the limit. Zero is the sweep of the timer.
	Reserve int64
	// WorkOf returns the work a file belongs to, "" when unknown.
	WorkOf func(id string) string
}

// SweepResult is what one sweep did.
type SweepResult struct {
	// TempRemoved counts left-over temporary files removed.
	TempRemoved int
	// OrphansRemoved counts published files without a kernel record removed.
	OrphansRemoved int
	// Evicted counts confirmed files evicted to meet a local limit.
	Evicted int
	// FreedBytes is the byte count of everything removed.
	FreedBytes int64
	// UsedBytes is the published byte count after the sweep.
	UsedBytes int64
	// OverLimit is true when a limit is still exceeded because only unconfirmed files are left to evict.
	OverLimit bool
}
