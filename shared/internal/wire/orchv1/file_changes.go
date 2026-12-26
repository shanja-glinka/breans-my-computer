package orchv1

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

// FileChangesRoute is the route on which a personal computer syncs the changes of its owner's files (D-240): it shows the sets of
// changes it keeps, names the ones it still holds, reports what became of the orders, and gets the orders the owner pressed.
const FileChangesRoute = wire.MachinePathPrefix + "hosts/{host}/files:sync"

// FileChangesHostPathFormat is formatted with the host id of the signing computer.
const FileChangesHostPathFormat = wire.MachinePathPrefix + "hosts/%s/files:sync"

// FileChangesHostPath returns the route on which a host syncs its file changes.
func FileChangesHostPath(hostID string) string {
	return fmt.Sprintf(FileChangesHostPathFormat, hostID)
}

// FileChangesPath is Messenger's internal route that keeps the cards of the file changes. Orchestrator calls it on the task route.
const FileChangesPath = wire.MachinePathPrefix + "files:sync"

// Bounds of one sync and of one set of changes. A set travels in parts, so that one request stays far below the body limit of the
// machine routes.
const (
	// MaxFileChangeShown bounds the parts of sets that one sync shows.
	MaxFileChangeShown = 5
	// MaxFileChangeResults bounds the outcomes of one sync.
	MaxFileChangeResults = 10
	// MaxFileChangeHeld bounds the sets one sync still asks about.
	MaxFileChangeHeld = 50
	// MaxFileChangeFiles bounds the files of one set.
	MaxFileChangeFiles = 20
	// MaxFileChangeItems bounds the edits of one set and so the numbers of its items.
	MaxFileChangeItems = 1000
	// MaxFileChangePartItems bounds the edits of one part of a set.
	MaxFileChangePartItems = 200
	// MaxFileChangePartBytes bounds one part of a set in its JSON form.
	MaxFileChangePartBytes = 128 << 10
)

const (
	maxFileChangeIDBytes     = 64
	maxFileChangeFolderBytes = 255
	maxFileChangePathBytes   = 1024
	maxFileChangeKindBytes   = 16
	maxFileChangePlaceRunes  = 120
	maxFileChangeValueRunes  = 300
)

// FileChangeState is the state of a set of changes or of the outcome of an order.
type FileChangeState string

// A computer shows a set as waiting or applied; an outcome is working, applied or failed.
const (
	FileChangeWaiting FileChangeState = "waiting"
	FileChangeWorking FileChangeState = "working"
	FileChangeApplied FileChangeState = "applied"
	FileChangeFailed  FileChangeState = "failed"
)

// FileChangeWhy is the reason a set waits for the owner's press.
type FileChangeWhy string

// The closed list of reasons a set waits.
const (
	FileChangeManyFiles             FileChangeWhy = "many_files"
	FileChangeNotNamed              FileChangeWhy = "not_named"
	FileChangeForeign               FileChangeWhy = "foreign"
	FileChangeWhyFolderReadOnly     FileChangeWhy = "folder_read_only"
	FileChangeChangedWhilePreparing FileChangeWhy = "changed_while_preparing"
	FileChangeWhyFileOpen           FileChangeWhy = "file_open"
	// FileChangeRepeated means that an earlier run for the same request has already changed the file.
	FileChangeRepeated FileChangeWhy = "repeated"
)

func (w FileChangeWhy) known() bool {
	switch w {
	case FileChangeManyFiles, FileChangeNotNamed, FileChangeForeign, FileChangeWhyFolderReadOnly, FileChangeChangedWhilePreparing, FileChangeWhyFileOpen,
		FileChangeRepeated:
		return true
	}
	return false
}

// FileChangeProblem is the reason an order, or one file of it, did not succeed.
type FileChangeProblem string

// The closed list of problems.
const (
	FileChangeComputerOffline  FileChangeProblem = "computer_offline"
	FileChangeFileChanged      FileChangeProblem = "file_changed"
	FileChangeSameCells        FileChangeProblem = "file_changed_same_cells"
	FileChangeFileOpen         FileChangeProblem = "file_open"
	FileChangeFolderReadOnly   FileChangeProblem = "folder_read_only"
	FileChangeFolderRefused    FileChangeProblem = "folder_refused"
	FileChangeNoWindow         FileChangeProblem = "no_window"
	FileChangeAsksOnComputer   FileChangeProblem = "asks_on_computer"
	FileChangeFolderMoved      FileChangeProblem = "folder_moved"
	FileChangeFileMissing      FileChangeProblem = "file_missing"
	FileChangeFileProtected    FileChangeProblem = "file_protected"
	FileChangeNotDownloaded    FileChangeProblem = "not_downloaded"
	FileChangeNoSpace          FileChangeProblem = "no_space"
	FileChangeDepends          FileChangeProblem = "depends"
	FileChangeVersionGone      FileChangeProblem = "version_gone"
	FileChangeCheckFailed      FileChangeProblem = "check_failed"
	FileChangeSystemDeniedByOS FileChangeProblem = "system_denied"
)

// known reports an empty problem or one of the closed list.
func (p FileChangeProblem) known() bool {
	switch p {
	case "", FileChangeComputerOffline, FileChangeFileChanged, FileChangeSameCells, FileChangeFileOpen, FileChangeFolderReadOnly,
		FileChangeFolderRefused, FileChangeNoWindow, FileChangeAsksOnComputer, FileChangeFolderMoved, FileChangeFileMissing,
		FileChangeFileProtected, FileChangeNotDownloaded, FileChangeNoSpace, FileChangeDepends, FileChangeVersionGone,
		FileChangeCheckFailed, FileChangeSystemDeniedByOS:
		return true
	}
	return false
}

// FileChangeAction is what an order asks the computer to do.
type FileChangeAction string

// The closed list of actions.
const (
	FileChangeApply    FileChangeAction = "apply"
	FileChangeUndo     FileChangeAction = "undo"
	FileChangeUndoHere FileChangeAction = "undo_here"
	FileChangeUndoCopy FileChangeAction = "undo_copy"
)

// FileChange is one part of a set of changes. Every part of a set carries the same head and the same files, and its own slice of the
// items; the set is whole when all Parts parts have come, and a repeated part changes nothing. It holds no absolute path and no bytes
// of a file.
type FileChange struct {
	ID string `json:"id"`
	// RequestID is the task of the owner's request the set was made for.
	RequestID string          `json:"requestId"`
	At        time.Time       `json:"at"`
	State     FileChangeState `json:"state"`
	Why       FileChangeWhy   `json:"why,omitempty"`
	// Part is the number of this part, from 1 to Parts.
	Part      int              `json:"part"`
	Parts     int              `json:"parts"`
	Files     []FileChangeFile `json:"files"`
	Items     []FileChangeItem `json:"items"`
	UndoUntil time.Time        `json:"undoUntil"`
}

// FileChangeFile is one file of a set; Path is relative to the folder of the owner named Folder.
type FileChangeFile struct {
	N            int               `json:"n"`
	Folder       string            `json:"folder"`
	Path         string            `json:"path"`
	Kind         string            `json:"kind"`
	Created      bool              `json:"created,omitempty"`
	Recalculates bool              `json:"recalculates,omitempty"`
	Applied      bool              `json:"applied,omitempty"`
	Problem      FileChangeProblem `json:"problem,omitempty"`
}

// FileChangeItem is one edit, identified by a number that is stable within its set.
type FileChangeItem struct {
	N      int    `json:"n"`
	File   int    `json:"file"`
	Place  string `json:"place"`
	Label  string `json:"label"`
	Before string `json:"before"`
	After  string `json:"after"`
}

// FileChangeOrder is one press of the owner for the computer to carry out; no Items means the whole set. The computer records the
// outcome under OrderID, so a repeated order changes nothing.
type FileChangeOrder struct {
	ID      string           `json:"id"`
	OrderID string           `json:"orderId"`
	Do      FileChangeAction `json:"do"`
	Items   []int            `json:"items,omitempty"`
}

// FileChangeResult is what became of an order. A working result tells that the computer has taken the order.
type FileChangeResult struct {
	ID       string            `json:"id"`
	OrderID  string            `json:"orderId"`
	State    FileChangeState   `json:"state"`
	Problem  FileChangeProblem `json:"problem,omitempty"`
	Files    []FileChangeFile  `json:"files,omitempty"`
	Returned []int             `json:"returned,omitempty"`
	// NewFile is the file made beside the original, relative to its folder.
	NewFile string `json:"newFile,omitempty"`
	// Beside reports that the disk could not replace the file, so the corrected version lies beside it.
	Beside bool `json:"beside,omitempty"`
}

// FileChangeSync is the body a computer sends on [FileChangesRoute]. It names no owner: the server takes the owner from the computer
// that signed the request.
type FileChangeSync struct {
	wire.Header
	Shown   []FileChange       `json:"shown,omitempty"`
	Held    []string           `json:"held,omitempty"`
	Results []FileChangeResult `json:"results,omitempty"`
}

// FileChangeAnswer names the sets whose cards are whole, the orders to carry out and the sets the server no longer asks about.
type FileChangeAnswer struct {
	wire.Header
	Known  []string          `json:"known,omitempty"`
	Orders []FileChangeOrder `json:"orders,omitempty"`
	Gone   []string          `json:"gone,omitempty"`
}

// FileChangeRelay is the body Orchestrator sends to Messenger on [FileChangesPath]: the sync of the computer HostID of the owner.
type FileChangeRelay struct {
	wire.Header
	OwnerID string             `json:"ownerId"`
	HostID  string             `json:"hostId"`
	Shown   []FileChange       `json:"shown,omitempty"`
	Held    []string           `json:"held,omitempty"`
	Results []FileChangeResult `json:"results,omitempty"`
}

// Split divides a set that holds all its items into the parts a sync carries, each within [MaxFileChangePartItems] and
// [MaxFileChangePartBytes]. It fails when the head of the set leaves no room for an item.
func (c FileChange) Split() ([]FileChange, error) {
	items := c.Items
	c.Items, c.Part, c.Parts = []FileChangeItem{}, MaxFileChangeItems, MaxFileChangeItems
	head, err := json.Marshal(c)
	if err != nil || len(head) > MaxFileChangePartBytes {
		return nil, errFileChangeSet()
	}
	part, size := c, len(head)
	var parts []FileChange
	for _, item := range items {
		raw, err := json.Marshal(item)
		grow := len(raw) + 1
		if err != nil || len(head)+grow > MaxFileChangePartBytes {
			return nil, errFileChangeSet()
		}
		if len(part.Items) == MaxFileChangePartItems || size+grow > MaxFileChangePartBytes {
			parts = append(parts, part)
			part, size = c, len(head)
		}
		part.Items = append(part.Items, item)
		size += grow
	}
	parts = append(parts, part)
	for i := range parts {
		parts[i].Part, parts[i].Parts = i+1, len(parts)
	}
	return parts, nil
}

// Validate checks the head, the files, the items and the size of one part.
func (c FileChange) Validate() error {
	ok := fileChangeID(c.ID) && fileChangeID(c.RequestID) && !c.At.IsZero() && !c.UndoUntil.IsZero() &&
		(c.State == FileChangeWaiting || c.State == FileChangeApplied) && (c.Why == "" || c.Why.known()) &&
		c.Part >= 1 && c.Part <= c.Parts && c.Parts <= MaxFileChangeItems &&
		len(c.Files) >= 1 && len(c.Files) <= MaxFileChangeFiles && len(c.Items) <= MaxFileChangePartItems
	if !ok {
		return errFileChangeSet()
	}
	files := make(map[int]bool, len(c.Files))
	for _, f := range c.Files {
		if !f.valid() || files[f.N] {
			return errFileChangeSet()
		}
		files[f.N] = true
	}
	last := 0
	for _, i := range c.Items {
		if i.N <= last || i.N > MaxFileChangeItems || !files[i.File] ||
			!fileChangeText(i.Place, maxFileChangePlaceRunes) || !fileChangeText(i.Label, maxFileChangePlaceRunes) ||
			!fileChangeText(i.Before, maxFileChangeValueRunes) || !fileChangeText(i.After, maxFileChangeValueRunes) {
			return errFileChangeSet()
		}
		last = i.N
	}
	if raw, err := json.Marshal(c); err != nil || len(raw) > MaxFileChangePartBytes {
		return errFileChangeSet()
	}
	return nil
}

func (f FileChangeFile) valid() bool {
	return f.N >= 1 && f.N <= MaxFileChangeFiles &&
		f.Folder != "" && len(f.Folder) <= maxFileChangeFolderBytes && !strings.ContainsAny(f.Folder, "/\x00") &&
		fileChangePath(f.Path) && len(f.Kind) <= maxFileChangeKindBytes && f.Problem.known()
}

// Validate checks the ids, the state, the problem and the bounds of one outcome.
func (r FileChangeResult) Validate() error {
	ok := fileChangeID(r.ID) && fileChangeID(r.OrderID) &&
		(r.State == FileChangeWorking || r.State == FileChangeApplied || r.State == FileChangeFailed) && r.Problem.known() &&
		len(r.Files) <= MaxFileChangeFiles && len(r.Returned) <= MaxFileChangeItems && (r.NewFile == "" || fileChangePath(r.NewFile))
	ok = ok && !slices.ContainsFunc(r.Files, func(f FileChangeFile) bool { return !f.valid() }) &&
		!slices.ContainsFunc(r.Returned, func(n int) bool { return n < 1 || n > MaxFileChangeItems })
	if !ok {
		return wire.NewError(wire.CodeInvalidRequest, "a file change result names the set, the order and a known outcome")
	}
	return nil
}

// Validate checks the number and the bounds of the parts, the held ids and the outcomes.
func (s FileChangeSync) Validate() error {
	if len(s.Shown) > MaxFileChangeShown || len(s.Held) > MaxFileChangeHeld || len(s.Results) > MaxFileChangeResults ||
		slices.ContainsFunc(s.Held, func(id string) bool { return !fileChangeID(id) }) {
		return wire.NewError(wire.CodeInvalidRequest, "a file change sync is too large or names no set")
	}
	for _, c := range s.Shown {
		if err := c.Validate(); err != nil {
			return err
		}
	}
	for _, r := range s.Results {
		if err := r.Validate(); err != nil {
			return err
		}
	}
	return nil
}

// Validate checks the owner, the computer and the sync.
func (r FileChangeRelay) Validate() error {
	if r.OwnerID == "" || !fileChangeID(r.HostID) {
		return wire.NewError(wire.CodeInvalidRequest, "a file change relay names the owner and the computer")
	}
	return FileChangeSync{Shown: r.Shown, Held: r.Held, Results: r.Results}.Validate()
}

func errFileChangeSet() error {
	return wire.NewError(wire.CodeInvalidRequest, "a set of file changes is malformed or beyond its bounds")
}

func fileChangeID(id string) bool {
	return id != "" && len(id) <= maxFileChangeIDBytes && !strings.ContainsRune(id, 0)
}

// fileChangeText bounds a shown string; a zero byte cannot be kept by the database of the cards.
func fileChangeText(s string, runes int) bool {
	return utf8.RuneCountInString(s) <= runes && !strings.ContainsRune(s, 0)
}

// fileChangePath accepts a path inside a folder only, so an absolute path of the computer never leaves it.
func fileChangePath(p string) bool {
	return p != "" && len(p) <= maxFileChangePathBytes && !strings.HasPrefix(p, "/") && !strings.ContainsRune(p, 0)
}
