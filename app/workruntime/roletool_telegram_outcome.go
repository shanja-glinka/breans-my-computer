package workruntime

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/workids"
	"github.com/shanja-glinka/agent-threads/services/main/internal/app/workprojection"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// The outcomes the journal keeps when the owner settles a write whose receipt was unknown: the owner's word, not a receipt of Telegram. A
// grant whose assignment is closed when its receipt is still unknown is settled as closed, and the settlement is final.
const (
	telegramOutcomeConfirmedByOwner = "telegram_confirmed_by_owner"
	telegramOutcomeNotSent          = "telegram_not_sent"
	telegramOutcomeUnknownClosed    = "telegram_unknown_closed"
)

// The option ids of the question about an unknown write. The question is single-choice: the owner answers with one of them, and the id is
// the word the sweep settles the grant by.
const (
	telegramChoiceSent    = "sent"
	telegramChoiceNotSent = "not_sent"
)

// telegramOwnerOptions are the answers the owner chooses from when the receipt of a write is unknown. The value of an option is its id.
func telegramOwnerOptions() []work.QuestionOption {
	return []work.QuestionOption{{Label: "Sent", Value: telegramChoiceSent}, {Label: "Not sent", Value: telegramChoiceNotSent}}
}

// telegramJournalMu orders the sweep of the grants with the reports of their receipts: both read the journal of a Work and then write it,
// and they run in different goroutines (the tick and the report of the host). A report holds it after the per-computer lock of the grants.
var telegramJournalMu sync.Mutex //nolint:gochecknoglobals // one lock of the journal of every Work of this computer, shared by the sweep and the reports

// telegramPeerMaxRunes bounds the recipient shown in a line of the Work thread.
const telegramPeerMaxRunes = 64

// telegramCodeMaxBytes bounds the code of a failed write shown in a line.
const telegramCodeMaxBytes = 32

// telegramNoteID is the progress id of the line of a receipt. It is derived from the grant and the status, so a repeated receipt
// records its line once.
func telegramNoteID(key, status string) string {
	return workids.Derived(work.OwnerProgressIDPrefix, key+":"+status)
}

// telegramQuestionID is the id of the question of an unknown grant: one question per grant.
func telegramQuestionID(key string) string {
	return workids.Derived("tgq-", key)
}

// telegramPeerLabel returns the recipient as a short line for the owner: control characters become spaces, the text is cut to
// telegramPeerMaxRunes runes, and a recipient that is not storable is left out. It is the name the write named, never the text of it.
func telegramPeerLabel(peer string) string {
	if !storable(peer) {
		return ""
	}
	flat := strings.Map(func(r rune) rune {
		if r < ' ' {
			return ' '
		}
		return r
	}, strings.TrimSpace(peer))
	runes := []rune(flat)
	if len(runes) > telegramPeerMaxRunes {
		runes = runes[:telegramPeerMaxRunes]
	}
	return strings.TrimSpace(string(runes))
}

// telegramFailureCode returns the code of a failed write when it is a safe word of the client error class: lower-case letters and
// underscores, at most telegramCodeMaxBytes bytes. Any other code is left out of the line.
func telegramFailureCode(code string) string {
	if code == "" || len(code) > telegramCodeMaxBytes {
		return ""
	}
	for _, r := range code {
		if (r < 'a' || r > 'z') && r != '_' {
			return ""
		}
	}
	return code
}

// telegramNoteLine is the line of the Work thread for the receipt of a grant. A confirmed write names the message ids Telegram gave; a
// failed one says nothing went out, and names the safe code of the failure when it has one. The line never carries the text or the media
// of the write.
func telegramNoteLine(status, peer, code string, messageIDs []int) string {
	to := ""
	if label := telegramPeerLabel(peer); label != "" {
		to = " to " + label
	}
	if status == TelegramStatusFailed {
		line := "Telegram: failed to send" + to
		if c := telegramFailureCode(code); c != "" {
			line += " (" + c + ")"
		}
		return line + "."
	}
	line := "Telegram: sent" + to
	switch len(messageIDs) {
	case 0:
	case 1:
		line += " (message " + strconv.Itoa(messageIDs[0]) + ")"
	default:
		ids := make([]string, len(messageIDs))
		for i, id := range messageIDs {
			ids[i] = strconv.Itoa(id)
		}
		line += " (messages " + strings.Join(ids, ", ") + ")"
	}
	return line + "."
}

// telegramNoteCode is the service code of the line of a receipt: the word of the line (sent or failed) and its values, the name of the chat,
// the message ids Telegram gave and the safe code of a failure. A client shows its own words from them; the line of telegramNoteLine stays
// as the text. A value that is not storable is left out, and the ids are cut so that the value fits its bound.
func telegramNoteCode(status, peer, code string, messageIDs []int) (string, []work.ServiceParam) {
	var params []work.ServiceParam
	if label := telegramPeerLabel(peer); label != "" {
		params = append(params, work.ServiceParam{Key: workprojection.ServiceParamPeer, Value: label})
	}
	if status == TelegramStatusFailed {
		if c := telegramFailureCode(code); c != "" {
			params = append(params, work.ServiceParam{Key: workprojection.ServiceParamCode, Value: c})
		}
		return string(workprojection.ServiceTelegramFailed), params
	}
	var ids strings.Builder
	for _, id := range messageIDs {
		part := strconv.Itoa(id)
		if ids.Len() > 0 {
			part = ", " + part
		}
		if ids.Len()+len(part) > work.MaxServiceParamValueBytes {
			break
		}
		ids.WriteString(part)
	}
	if ids.Len() > 0 {
		params = append(params, work.ServiceParam{Key: workprojection.ServiceParamMessageID, Value: ids.String()})
	}
	return string(workprojection.ServiceTelegramSent), params
}

// telegramClosedLine is the line of the Work thread for a write whose receipt stayed unknown when its assignment closed.
const telegramClosedLine = "Telegram: the receipt of a message is unknown and its assignment is closed, so nobody is asked."

// telegramQuestionText is the question the owner answers when a write is unknown. A grant recorded before the peer column has no peer and is asked
// with the peer-less question.
func telegramQuestionText(peer string) string {
	if label := telegramPeerLabel(peer); label != "" {
		return "Did the Telegram message to " + label + " go out?"
	}
	return "Did the Telegram message go out?"
}

// telegramRoot returns the root task of the owner assignment the attempt of an execution serves; false when the attempt is unknown or
// serves no owner assignment.
func telegramRoot(st work.State, execution string) (work.Item, bool) {
	for _, a := range st.Attempts {
		if a.ExecutionRequestID == execution {
			return ownerRootItem(st, a.ItemID)
		}
	}
	return work.Item{}, false
}

// telegramGrantClosed reports whether the assignment of a grant is closed, so that nothing can be asked on it: the owner stopped the work,
// the root task of the assignment is done, stopped or failed, or the attempt serves no owner assignment.
func telegramGrantClosed(st work.State, execution string) bool {
	if st.Stopped() {
		return true
	}
	root, ok := telegramRoot(st, execution)
	if !ok {
		return true
	}
	switch root.State {
	case work.ItemDone, work.ItemStopped, work.ItemFailed:
		return true
	}
	return false
}

// telegramReceipt shows the receipt of a grant to the owner. A confirmed or failed write gets one line in the Work thread. An unknown write
// goes to the sweep, which asks the owner once or settles the grant as closed. Every step is idempotent on the grant, so a repeated report
// adds nothing; none of them sends anything.
func (uc *RoleToolCalls) telegramReceipt(ctx context.Context, workID string, report TelegramReportCall, execution string) error {
	switch report.Status {
	case TelegramStatusConfirmed, TelegramStatusFailed:
		st, err := uc.store.Load(ctx, workID)
		if err != nil {
			return err
		}
		root, ok := telegramRoot(st, execution)
		if !ok {
			return nil
		}
		return telegramOwnerNote(ctx, uc.store, workID, report.GrantID, report.Status, report.Peer, report.Code, report.MessageIDs, root.ID)
	case TelegramStatusUnknown:
		return sweepTelegramGrants(ctx, uc.store, uc.tools, uc.clock.Now(), workID)
	}
	return nil
}

// telegramOwnerNote records the line of a receipt on the root task of the assignment of the grant.
func telegramOwnerNote(ctx context.Context, store workstate.Store, workID, key, status, peer, code string, messageIDs []int, rootID string) error {
	action, params := telegramNoteCode(status, peer, code, messageIDs)
	in := work.OwnerNoteInput{
		CommandRef: workids.Derived("tgn-", key+":"+status), Origin: reportOrigin, ItemID: rootID,
		MessageID: telegramNoteID(key, status), Text: telegramNoteLine(status, peer, code, messageIDs),
		ServiceAction: action, ServiceParams: params,
	}
	return telegramApply(ctx, store, workID, "TelegramNote", rootID, in, in.CommandRef,
		func(s work.State) (work.State, []work.Event, []work.Outgoing, error) { return s.NoteOwnerOutcome(in) },
		work.ErrConflict, work.ErrForbidden)
}

// noteTelegramClosed tells the owner, once, that a write whose receipt stayed unknown was settled as closed with its assignment. The line is
// recorded on the root task of the assignment; an assignment the Work no longer shows it on is a refusal that is not an error.
func noteTelegramClosed(ctx context.Context, store workstate.Store, workID, key string, st work.State, execution string) error {
	root, ok := telegramRoot(st, execution)
	if !ok {
		return nil
	}
	in := work.OwnerNoteInput{
		CommandRef: workids.Derived("tgn-", key+":closed"), Origin: reportOrigin, ItemID: root.ID,
		MessageID: telegramNoteID(key, "closed"), Text: telegramClosedLine, ServiceAction: string(workprojection.ServiceTelegramClosed),
	}
	return telegramApply(ctx, store, workID, "TelegramNote", root.ID, in, in.CommandRef,
		func(s work.State) (work.State, []work.Event, []work.Outgoing, error) { return s.NoteOwnerOutcome(in) },
		work.ErrConflict, work.ErrForbidden)
}

// askTelegramOwner asks the owner whether the write of a grant went out. A question with the id of the grant is asked once; while the root
// task runs, the ask is refused and the next sweep asks again.
func askTelegramOwner(ctx context.Context, store workstate.Store, workID, key, peer string, st work.State, execution string) error {
	if questionAsked(st, telegramQuestionID(key)) {
		return nil
	}
	root, ok := telegramRoot(st, execution)
	if !ok {
		return nil
	}
	// The command reference follows the revision of the root task: a refusal is recorded under its reference, so the next try needs a new one.
	ref := workids.Derived("tga-", key+":"+strconv.FormatInt(root.Revision, 10))
	in := work.OwnerQuestionInput{
		CommandRef: ref, Origin: reportOrigin, ItemID: root.ID, QuestionID: telegramQuestionID(key),
		Text: telegramQuestionText(peer), Options: telegramOwnerOptions(), ServiceAction: string(workprojection.ServiceTelegramAsk),
	}
	if label := telegramPeerLabel(peer); label != "" {
		in.ServiceParams = []work.ServiceParam{{Key: workprojection.ServiceParamPeer, Value: label}}
	}
	return telegramApply(ctx, store, workID, "TelegramAsk", root.ID, in, ref,
		func(s work.State) (work.State, []work.Event, []work.Outgoing, error) { return s.AskOwnerOutcome(in) },
		work.ErrConflict, work.ErrInvalidTransition, work.ErrForbidden)
}

// telegramApply applies one domain command of a Telegram receipt under its reference. A refusal listed in tolerated is not an error: the
// receipt is already recorded, the root task is not open for a question yet, or the Work has no owner assignment to show it on (a permanent
// refusal: the journal keeps the receipt, and the host must not report it again forever).
func telegramApply(ctx context.Context, store workstate.Store, workID, op, itemID string, payload any, ref string,
	transition workstate.Transition, tolerated ...error,
) error {
	p, err := bind(op, payload, itemID, transition)
	if err != nil {
		return err
	}
	if _, err := commit(ctx, store, workID, ref, p); err != nil {
		for _, t := range tolerated {
			if errors.Is(err, t) {
				return nil
			}
		}
		return err
	}
	return nil
}

// questionAsked reports whether the Work holds a question with the id.
func questionAsked(st work.State, id string) bool {
	for _, q := range st.Questions {
		if q.ID == id {
			return true
		}
	}
	return false
}

// settledByOwner returns the outcome the owner gave to the question of a grant. The question is single-choice: its answer is the id of one of
// its options, and no other text settles a grant.
func settledByOwner(st work.State, questionID string) (string, bool) {
	for _, q := range st.Questions {
		if q.ID != questionID || q.AnswerMessageID == "" {
			continue
		}
		for _, m := range st.Messages {
			if m.ID != q.AnswerMessageID {
				continue
			}
			switch m.Text {
			case telegramChoiceSent:
				return telegramOutcomeConfirmedByOwner, true
			case telegramChoiceNotSent:
				return telegramOutcomeNotSent, true
			}
		}
	}
	return "", false
}

// settledByReconciliation returns the outcome the owner gave when they judged the interrupted attempt of the grant, so the same write is not
// asked about twice (D-246).
func settledByReconciliation(st work.State, execution string) (string, bool) {
	action, finding, ok := st.ExternalFinding(execution)
	if !ok || action != work.ExternalTelegram {
		return "", false
	}
	if finding == work.FindingHappened {
		return telegramOutcomeConfirmedByOwner, true
	}
	return telegramOutcomeNotSent, true
}

// sweepTelegramGrants settles the grants of one Work whose receipt is missing or unknown, at the time now. A grant without any receipt after
// telegramHoldWindow is recorded as unknown. An unknown grant of an open assignment gets its question; one of a closed assignment is settled
// as closed, and gets none. A question the owner answered settles the grant with the owner's word. A settled or closed grant is final: the
// sweep leaves it alone. Nothing is sent: the sweep writes the journal and the Work, never a message.
func sweepTelegramGrants(ctx context.Context, store workstate.Store, tools workstate.RoleToolStore, now time.Time, workID string) error {
	telegramJournalMu.Lock()
	defer telegramJournalMu.Unlock()
	calls, err := tools.ToolCalls(ctx, workID)
	if err != nil {
		return err
	}
	journal := telegramJournal(calls)
	if len(journal) == 0 {
		return nil
	}
	keys := make([]string, 0, len(journal))
	for key := range journal {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var st work.State
	loaded := false
	load := func() error {
		if loaded {
			return nil
		}
		s, err := store.Load(ctx, workID)
		if err != nil {
			return err
		}
		st, loaded = s, true
		return nil
	}
	record := func(key string, rec *telegramGrantRecord, outcome string) error {
		if err := tools.RecordToolCall(ctx, workID, rec.execution, rec.role, rec.tool, key, outcome, now.UnixMilli()); err != nil {
			return err
		}
		rec.latest = outcome
		return nil
	}
	for _, key := range keys {
		rec := journal[key]
		switch rec.latest {
		case telegramOutcomeAuthorized:
			if now.UnixMilli()-rec.at < telegramHoldWindow.Milliseconds() {
				continue
			}
			if err := load(); err != nil {
				return err
			}
			outcome := telegramOutcomeUnknown
			if telegramGrantClosed(st, rec.execution) {
				outcome = telegramOutcomeUnknownClosed
				if err := noteTelegramClosed(ctx, store, workID, key, st, rec.execution); err != nil {
					return fmt.Errorf("note the closed telegram grant: %w", err)
				}
			}
			if err := record(key, rec, outcome); err != nil {
				return err
			}
		case telegramOutcomeUnknown:
		default:
			// A receipt, a settlement or a closed grant: nothing more to do.
			continue
		}
		if rec.latest == telegramOutcomeUnknownClosed {
			continue
		}
		if err := load(); err != nil {
			return err
		}
		outcome, settled := settledByOwner(st, telegramQuestionID(key))
		if !settled {
			outcome, settled = settledByReconciliation(st, rec.execution)
		}
		if settled {
			if err := record(key, rec, outcome); err != nil {
				return err
			}
			continue
		}
		if telegramGrantClosed(st, rec.execution) {
			if err := noteTelegramClosed(ctx, store, workID, key, st, rec.execution); err != nil {
				return fmt.Errorf("note the closed telegram grant: %w", err)
			}
			if err := record(key, rec, telegramOutcomeUnknownClosed); err != nil {
				return err
			}
			continue
		}
		if err := askTelegramOwner(ctx, store, workID, key, rec.peer, st, rec.execution); err != nil {
			return fmt.Errorf("ask the owner about telegram grant: %w", err)
		}
		// The ask may have changed the Work: the next grant reads the state it left.
		if st, err = store.Load(ctx, workID); err != nil {
			return err
		}
	}
	return nil
}
