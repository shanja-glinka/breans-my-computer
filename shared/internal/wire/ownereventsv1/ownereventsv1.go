// Package ownereventsv1 carries what happens around an owner to Messenger, where it becomes an occasion for their assistant (D-225 item 7).
// An event names a fact and never its content.
package ownereventsv1

import (
	"fmt"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

const (
	// RouteClass scopes the machine signature to the events of owners.
	RouteClass = "owner_events"
	// RecordPath is Messenger's one intake of events.
	RecordPath = wire.MachinePathPrefix + "owner-events:record"
	// WorksPath is Core's read of the works that stand still; Messenger asks it for the owners an assistant writes to on its own.
	WorksPath = wire.MachinePathPrefix + "owner-events:works"
	// HostRoute is the Orchestrator route on which a personal computer reports new files in the folders its owner asked to watch.
	HostRoute = wire.MachinePathPrefix + "hosts/{host}/owner-events:report"
	// MaxEvents bounds one report.
	MaxEvents = 50
	// KindFile is the one kind a computer tells of; the kinds themselves belong to Messenger (domain/conversation).
	KindFile = "file"
)

// HostPath is [HostRoute] of a computer.
func HostPath(hostID string) string {
	return fmt.Sprintf(wire.MachinePathPrefix+"hosts/%s/owner-events:report", hostID)
}

// Event is one fact. The same Kind, Subject and Number told again is the same event.
type Event struct {
	Kind    string `json:"kind"`
	Subject string `json:"subject"`
	Number  string `json:"number"`
	// What is a short code of what happened, Title how the owner calls the subject and Amount how many.
	What       string    `json:"what"`
	Title      string    `json:"title,omitempty"`
	Amount     int       `json:"amount,omitempty"`
	HappenedAt time.Time `json:"happenedAt"`
	ExpiresAt  time.Time `json:"expiresAt"`
}

// Record is a report of one source about one owner.
type Record struct {
	wire.Header
	OwnerID string  `json:"ownerId"`
	Source  string  `json:"source"`
	Events  []Event `json:"events"`
}

// Validate checks the bounds; the fields of an event are judged by the owner of its rules in Messenger.
func (r Record) Validate() error {
	if r.OwnerID == "" || r.Source == "" || len(r.Events) == 0 || len(r.Events) > MaxEvents {
		return wire.NewError(wire.CodeInvalidRequest, "an event report names the owner, the source and up to 50 events")
	}
	return nil
}

// Files is what a computer reports: how many new files came to a watched folder, without a name or a word of them.
type Files struct {
	wire.Header
	Folders []FolderFiles `json:"folders"`
}

// FolderFiles are the new files of one folder. Folder is its name in the list of the allowed ones and Number the batch.
type FolderFiles struct {
	Folder string `json:"folder"`
	Number string `json:"number"`
	Count  int    `json:"count"`
}

// Validate checks the bounds of a report of a computer.
func (f Files) Validate() error {
	if len(f.Folders) == 0 || len(f.Folders) > MaxEvents {
		return wire.NewError(wire.CodeInvalidRequest, "a report names one to 50 folders")
	}
	for _, folder := range f.Folders {
		if folder.Folder == "" || len(folder.Folder) > 300 || folder.Number == "" || len(folder.Number) > 100 || folder.Count < 1 {
			return wire.NewError(wire.CodeInvalidRequest, "a folder has a name, a number and a count")
		}
	}
	return nil
}

// Taken answers a report: false when the owner has no assistant that writes on its own, and nothing was kept.
type Taken struct {
	wire.Header
	Taken bool `json:"taken"`
}

// WorksRequest asks for the works of one owner.
type WorksRequest struct {
	wire.Header
	OwnerID string `json:"ownerId"`
}

// The codes of [Work].What.
const (
	// WorkWaits is a work with a question or a decision only its owner can give.
	WorkWaits = "waits_for_owner"
	// WorkStands is a work where nothing goes on: a task failed or its computer cannot hand over what it did.
	WorkStands = "stands_still"
)

// Work is a work that waits for its owner or stands still since a moment. Number names the task and its version it is about.
type Work struct {
	WorkID string    `json:"workId"`
	What   string    `json:"what"`
	Number string    `json:"number"`
	Since  time.Time `json:"since"`
}

// Works are the works of an owner that stand still, and the computers with a work that is not finished.
type Works struct {
	wire.Header
	Works     []Work   `json:"works"`
	Computers []string `json:"computers"`
}
