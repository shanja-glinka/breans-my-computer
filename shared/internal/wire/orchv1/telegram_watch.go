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
	// Cards asks about the actions this computer keeps until the owner's press (D-227 item 4); nil asks about none.
	Cards *TelegramCardSync `json:"cards,omitempty"`
}

// MaxTelegramCardSync bounds the cards of one sync.
const MaxTelegramCardSync = 50

// Outcomes of a pressed Telegram action.
const (
	TelegramCardSent    = "sent"
	TelegramCardFailed  = "failed"
	TelegramCardUnknown = "unknown"
)

// TelegramCardSync names the actions the computer keeps and what became of the ones it did.
type TelegramCardSync struct {
	Held    []string             `json:"held,omitempty"`
	Results []TelegramCardResult `json:"results,omitempty"`
}

// TelegramCardResult is what became of one pressed action; Problem is the safe code of a failure.
type TelegramCardResult struct {
	ID      string `json:"id"`
	Outcome string `json:"outcome"`
	Problem string `json:"problem,omitempty"`
}

// TelegramCardAnswer names the actions the owner pressed, to be done now, and the ones to be dropped.
type TelegramCardAnswer struct {
	Do   []string `json:"do,omitempty"`
	Gone []string `json:"gone,omitempty"`
}

var telegramCardProblem = regexp.MustCompile(`^[a-z_]{0,40}$`)

// Validate checks the bounds of the ids and the outcomes.
func (s *TelegramCardSync) Validate() error {
	if s == nil {
		return nil
	}
	ok := len(s.Held) <= MaxTelegramCardSync && len(s.Results) <= MaxTelegramCardSync
	for _, id := range s.Held {
		ok = ok && id != "" && len(id) <= maxTelegramWatchIDBytes
	}
	for _, r := range s.Results {
		ok = ok && r.ID != "" && len(r.ID) <= maxTelegramWatchIDBytes && telegramCardProblem.MatchString(r.Problem) &&
			(r.Outcome == TelegramCardSent || r.Outcome == TelegramCardFailed || r.Outcome == TelegramCardUnknown)
	}
	if !ok {
		return wire.NewError(wire.CodeInvalidRequest, "a telegram card sync names cards and known outcomes")
	}
	return nil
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
	return s.Cards.Validate()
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
	Cards         *TelegramCardSync     `json:"cards,omitempty"`
}

// Validate checks the owner, the computers and the reports.
func (r TelegramWatchRelay) Validate() error {
	if r.OwnerID == "" || r.HostID == "" || len(r.HostID) > maxTelegramWatchIDBytes || len(r.ActiveHostIDs) > MaxTelegramWatchReports {
		return wire.NewError(wire.CodeInvalidRequest, "a telegram watch relay names the owner and the computer")
	}
	return TelegramWatchSync{Reports: r.Reports, Cards: r.Cards}.Validate()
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
	// Cards answers the cards of the sync; nil when it asked about none.
	Cards *TelegramCardAnswer `json:"cards,omitempty"`
}
