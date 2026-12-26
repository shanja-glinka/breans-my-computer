// Package filechange prepares, journals and applies edits to the owner's local files.
package filechange

import (
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"time"
)

// Limits bound a set, its published previews, and the snapshots on disk.
const (
	MaxFiles   = 20
	MaxItems   = 1000
	WaitingFor = 24 * time.Hour
	KeepFor    = 30 * 24 * time.Hour
	maxBytes   = 1 << 30
)

// Why explains why a change waits for the owner.
type Why string

// Reasons for waiting for an owner's decision.
const (
	ManyFiles             Why = "many_files"
	NotNamed              Why = "not_named"
	Foreign               Why = "foreign"
	FolderReadOnly        Why = "folder_read_only"
	ChangedWhilePreparing Why = "changed_while_preparing"
	OpenInEditor          Why = "file_open"
	// Repeated means that an earlier run for the same request has already changed the file: a price raised twice is not what was asked.
	Repeated Why = "repeated"
)

// Problem is a closed reason for an unsuccessful operation.
type Problem string

// Reasons for refusing an operation on a file.
const (
	ComputerOffline      Problem = "computer_offline"
	FileChanged          Problem = "file_changed"
	FileChangedSameCells Problem = "file_changed_same_cells"
	FileOpen             Problem = "file_open"
	ReadOnly             Problem = "folder_read_only"
	FolderRefused        Problem = "folder_refused"
	NoWindow             Problem = "no_window"
	AsksOnComputer       Problem = "asks_on_computer"
	FolderMoved          Problem = "folder_moved"
	FileMissing          Problem = "file_missing"
	FileProtected        Problem = "file_protected"
	NotDownloaded        Problem = "not_downloaded"
	NoSpace              Problem = "no_space"
	Depends              Problem = "depends"
	VersionGone          Problem = "version_gone"
	CheckFailed          Problem = "check_failed"
	SystemDenied         Problem = "system_denied"
)

// Fault is a reason for refusal, optionally with a local input hint.
type Fault struct {
	Problem Problem
	Hint    string
}

func (f *Fault) Error() string { return "filechange: " + string(f.Problem) }

// ErrPreviousOrder means the journal already holds an unfinished order for the set.
var ErrPreviousOrder = errors.New("filechange: the previous order is still active")

// State describes a set or an order result.
type State string

// States of a file change or its execution.
const (
	Waiting State = "waiting"
	Working State = "working"
	Applied State = "applied"
	Failed  State = "failed"
)

// Mode is the requested operation.
type Mode string

// Modes of applying and undoing selected changes.
const (
	ApplyMode Mode = "apply"
	UndoMode  Mode = "undo"
	UndoHere  Mode = "undo_here"
	UndoCopy  Mode = "undo_copy"
)

// Change is the public view of a set. It contains no local absolute paths or snapshots.
type Change struct {
	ID        string    `json:"id"`
	RequestID string    `json:"requestId"`
	At        time.Time `json:"at"`
	State     State     `json:"state"`
	Why       Why       `json:"why,omitempty"`
	Files     []File    `json:"files"`
	Items     []Item    `json:"items"`
	UndoUntil time.Time `json:"undoUntil"`
}

// File is one file in a set. Its path is relative to the named folder.
type File struct {
	N            int     `json:"n"`
	Folder       string  `json:"folder"`
	Path         string  `json:"path"`
	Kind         string  `json:"kind"`
	Created      bool    `json:"created,omitempty"`
	Recalculates bool    `json:"recalculates,omitempty"`
	Applied      bool    `json:"applied,omitempty"`
	Problem      Problem `json:"problem,omitempty"`
}

// Item is a reversible change identified by a stable number in its set.
type Item struct {
	N      int    `json:"n"`
	File   int    `json:"file"`
	Place  string `json:"place"`
	Label  string `json:"label"`
	Before string `json:"before"`
	After  string `json:"after"`
}

// Order selects an operation and, optionally, the numbers to undo.
type Order struct {
	ID      string `json:"id"`
	OrderID string `json:"orderId"`
	Do      Mode   `json:"do"`
	Items   []int  `json:"items,omitempty"`
}

// Result records the outcome of an order. NewFile is relative to its folder.
type Result struct {
	ID       string  `json:"id"`
	OrderID  string  `json:"orderId"`
	State    State   `json:"state"`
	Problem  Problem `json:"problem,omitempty"`
	Files    []File  `json:"files,omitempty"`
	Returned []int   `json:"returned,omitempty"`
	NewFile  string  `json:"newFile,omitempty"`
	// Beside reports that the volume could not exchange names and a copy was made.
	Beside bool `json:"beside,omitempty"`
}

// Pending contains sets to show, IDs to keep polling for, and completed orders.
type Pending struct {
	Shown   []Change
	Held    []string
	Results []Result
}

// Entry is one operation proposed by the assistant. Exactly one of its edit fields is populated.
type Entry struct {
	Folder string            `json:"folder"`
	Path   string            `json:"path"`
	Sheet  string            `json:"sheet,omitempty"`
	Cells  map[string]string `json:"cells,omitempty"`
	Scale  *Scale            `json:"scale,omitempty"`
	Edits  []TextEdit        `json:"edits,omitempty"`
	From   *string           `json:"from,omitempty"`
}

// Scale describes a decimal calculation on a table range.
type Scale struct {
	Range string `json:"range"`
	By    string `json:"by"`
	To    string `json:"to,omitempty"`
}

// TextEdit selects either a line, a Word block, or exact text in the document.
type TextEdit struct {
	Line  int     `json:"line,omitempty"`
	Block int     `json:"block,omitempty"`
	Find  string  `json:"find,omitempty"`
	Text  *string `json:"text"`
}

// Seen is the version observed through the read command.
type Seen struct {
	Path          string
	Device, Inode uint64
	SHA           [sha256.Size]byte
}

// Input gives Prepare the assistant's proposal and the evidence gathered by the command.
type Input struct {
	RequestID, OwnerWords string
	// Run names the run of the assistant that asks, so a later run for the same request is told from this one.
	Run            string
	Entries        []Entry
	Seen           []Seen
	Other, Changed bool
	ReadSource     func(string) ([]byte, error)
	OnStale        func() error
}

// Prepared is the local answer to the assistant. Skipped cells stay local.
type Prepared struct {
	Change  Change
	Result  Result
	Skipped []string
}

// Folder is the currently authorized directory, checked again at every mutation.
type Folder struct {
	Name, Path string
	Writable   bool
	Holds      func(os.FileInfo) bool
}

// Options provides the same local authorization policy to the command and to recovery.
type Options struct {
	Folder    func(string) (Folder, error)
	CheckName func(root, path string) error
	AskWrite  func(context.Context, Folder) error
	// OnWorking receives the temporary result before a write-permission window opens.
	// An unavailable transport does not stop local work.
	OnWorking func(context.Context, Result)
	Now       func() time.Time
	// Stop is a test hook called after durable boundaries and around filesystem changes.
	Stop func(point string) error
}
