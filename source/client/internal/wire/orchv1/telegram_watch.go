package orchv1

import (
	"fmt"
	"regexp"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

// TelegramWatchRoute is the route on which a personal computer syncs the Telegram dialogs of assignments it watches (D-194 item 2): it
// reports what it saw in the chats and gets the dialogs to watch.
const TelegramWatchRoute = wire.MachinePathPrefix + "hosts/{host}/telegram:watch"

// TelegramWatchHostPathFormat is formatted with the host id of the signing computer.
const TelegramWatchHostPathFormat = wire.MachinePathPrefix + "hosts/%s/telegram:watch"

// TelegramWatchHostPath returns the route on which a host syncs its Telegram dialogs.
func TelegramWatchHostPath(hostID string) string {
	return fmt.Sprintf(TelegramWatchHostPathFormat, hostID)
}

// TelegramWatchPath is Messenger's internal route that keeps the Telegram dialogs of the owner's assignments. Orchestrator calls it on the
// task route.
const TelegramWatchPath = wire.MachinePathPrefix + "telegram:watch"

// MaxTelegramWatchReports bounds the reports of one sync and the dialogs of one answer.
const MaxTelegramWatchReports = 50

// maxTelegramWatchIDBytes bounds an assignment id and a host id.
const maxTelegramWatchIDBytes = 64

// telegramWatchPeer is a canonical chat reference.
var telegramWatchPeer = regexp.MustCompile(`^(user|chat|channel):[1-9]\d{0,19}$`)

// TelegramWatchReport is what a computer saw in the chat of one assignment: its own account and the newest incoming and outgoing message
// ids of the page it read, 0 when the page held none. No word of the chat is sent.
type TelegramWatchReport struct {
	AssignmentID string `json:"assignmentId"`
	Peer         string `json:"peer"`
	// Generation is the binding of the dialog the computer read for, as the server named it in [TelegramWatch].
	Generation int64 `json:"generation"`
	Account    int64 `json:"account"`
	LastIn     int64 `json:"lastIn"`
	LastOut    int64 `json:"lastOut"`
}

// Validate checks the bounds of one report.
func (r TelegramWatchReport) Validate() error {
	if r.AssignmentID == "" || len(r.AssignmentID) > maxTelegramWatchIDBytes || !telegramWatchPeer.MatchString(r.Peer) ||
		r.Generation < 0 || r.Account <= 0 || r.LastIn < 0 || r.LastOut < 0 {
		return wire.NewError(wire.CodeInvalidRequest, "a telegram watch report names an assignment, a canonical chat, its binding, the account and the ids")
	}
	return nil
}

// TelegramWatchSync is the body a computer sends on [TelegramWatchRoute].
type TelegramWatchSync struct {
	wire.Header
	Reports []TelegramWatchReport `json:"reports"`
}

// Validate checks the number and the bounds of the reports.
func (s TelegramWatchSync) Validate() error {
	if len(s.Reports) > MaxTelegramWatchReports {
		return wire.NewError(wire.CodeInvalidRequest, "too many telegram watch reports")
	}
	for _, r := range s.Reports {
		if err := r.Validate(); err != nil {
			return err
		}
	}
	return nil
}

// TelegramWatchRelay is the body Orchestrator sends to Messenger on [TelegramWatchPath]: the reports of the computer HostID of the owner,
// and ActiveHostIDs, every computer of the owner that is still active; a dialog watched by a computer outside it passes to HostID with the
// first report of the same Telegram account.
type TelegramWatchRelay struct {
	wire.Header
	OwnerID       string                `json:"ownerId"`
	HostID        string                `json:"hostId"`
	ActiveHostIDs []string              `json:"activeHostIds"`
	Reports       []TelegramWatchReport `json:"reports"`
}

// Validate checks the owner, the computers and the reports.
func (r TelegramWatchRelay) Validate() error {
	if r.OwnerID == "" || r.HostID == "" || len(r.HostID) > maxTelegramWatchIDBytes || len(r.ActiveHostIDs) > MaxTelegramWatchReports {
		return wire.NewError(wire.CodeInvalidRequest, "a telegram watch relay names the owner and the computer")
	}
	return TelegramWatchSync{Reports: r.Reports}.Validate()
}

// TelegramWatch is one dialog a computer watches: the chat of an active assignment, its binding and the account that watches it, 0 before
// the first report. A computer reads only a dialog of its own account (or of none yet) and reports with the same generation.
type TelegramWatch struct {
	AssignmentID string `json:"assignmentId"`
	Peer         string `json:"peer"`
	Generation   int64  `json:"generation"`
	Account      int64  `json:"account"`
	// Until is the time limit of the correspondence; the computer does not read the chat after it. Nil when none.
	Until *time.Time `json:"until,omitempty"`
}

// TelegramWatchList answers a sync: the dialogs the computer watches now, and how many reports moved a dialog forward, so the computer
// reads again at once only after progress.
type TelegramWatchList struct {
	wire.Header
	Watches []TelegramWatch `json:"watches"`
	Woken   int             `json:"woken"`
}
