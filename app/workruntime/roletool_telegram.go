package workruntime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// telegramWriteTool reports whether tool is one of the Telegram write tools the authority admits; a write of any other tool is refused.
func telegramWriteTool(tool string) bool {
	switch tool {
	case "telegram_send", "telegram_send_media", "telegram_reply", "telegram_forward", "telegram_react", "telegram_mark_read", "telegram_edit", "telegram_delete":
		return true
	}
	return false
}

// telegramWriteNeedsText reports whether a write carries words, so that its text is required: a send, a reply or an edit. A caption or a
// reaction needs none.
func telegramWriteNeedsText(tool string) bool {
	switch tool {
	case "telegram_send", "telegram_reply", "telegram_edit":
		return true
	}
	return false
}

// TelegramWriteRequest is one Telegram write an agent asks the core to admit: the work and the item the agent serves, the tool that
// writes, its request identifier, the recipient (the peer), and the text of the write when the tool takes words.
type TelegramWriteRequest struct {
	WorkID    string
	ItemID    string
	Tool      string
	RequestID string
	Recipient string
	Text      string
}

// AuthorizeTelegramWrite admits one Telegram write of an agent only when it serves the owner's own assignment in the owner's private
// Work (D-187 item 2): the root of the item is an owner's task whose source is the owner's message or a scheduled owner duty, and the
// work is open to the owner's personal conversation alone. The tool must be one of the Telegram write tools, the request identifier
// and the recipient are required for every write, and the text for the tools that send or change words. The agent alone decides the
// recipient, the words and the time; the core keeps this boundary. It returns the journal key of the request, so a repeated request
// meets the outcome recorded under that key instead of changing a chat again (TelegramAuthorize refuses it). IMPL-084 T4b wires it to the Work
// Telegram MCP server of the host, which calls it before every write (TelegramAuthorize).
func (uc *RoleToolCalls) AuthorizeTelegramWrite(ctx context.Context, req TelegramWriteRequest) (key string, ok bool, err error) {
	if req.WorkID == "" || req.ItemID == "" || req.RequestID == "" || req.Recipient == "" || !telegramWriteTool(req.Tool) {
		return "", false, nil
	}
	if telegramWriteNeedsText(req.Tool) && req.Text == "" {
		return "", false, nil
	}
	serves, err := uc.servesOwnerAssignment(ctx, req.WorkID, req.ItemID)
	if err != nil || !serves {
		return "", false, err
	}
	return telegramJournalKey(req.WorkID, req.ItemID, req.RequestID), true, nil
}

// servesOwnerAssignment reports whether the item belongs to the owner's own assignment in the owner's private Work: the work is open to the
// owner's personal conversation alone, and the root of the item is an owner's task whose source is the owner's message or a scheduled owner
// duty. It is the audience a Telegram write is held to, and the one a Telegram read is held to as well.
func (uc *RoleToolCalls) servesOwnerAssignment(ctx context.Context, workID, itemID string) (bool, error) {
	if !uc.ownerAudience(ctx, workID, true) {
		return false, nil
	}
	state, err := uc.store.Load(ctx, workID)
	if err != nil {
		return false, err
	}
	if state.Trial.Active() {
		return false, nil
	}
	_, found := ownerAssignmentSource(state, itemID)
	return found, nil
}

// ownerAssignmentSource returns the owner's message the assignment of the item rests on: the item's own source, or for a part the
// cooperator or the representative handed out, the source of its root.
func ownerAssignmentSource(state work.State, itemID string) (work.Message, bool) {
	root, found := ownerRootItem(state, itemID)
	if !found {
		return work.Message{}, false
	}
	for _, source := range state.Messages {
		if source.ID == root.SourceMessageID && ownerTelegramSource(state, root.ID, source) &&
			source.ItemID == root.ID && !source.NeedsClarification && source.ReplyToQuestionID == "" {
			return source, true
		}
	}
	return work.Message{}, false
}

// ownerRootItem walks from the item to the root of its assignment; the root is an owner's task with a source message.
func ownerRootItem(state work.State, itemID string) (work.Item, bool) {
	item, found := state.Item(itemID)
	for steps := 0; found && item.ParentID != "" && steps <= len(state.Items); steps++ {
		item, found = state.Item(item.ParentID)
	}
	if !found || item.ParentID != "" || item.SourceMessageID == "" || state.Work.OwnerID == "" ||
		(item.Kind != "" && item.Kind != work.ItemKindTask) {
		return work.Item{}, false
	}
	return item, true
}

func ownerTelegramSource(state work.State, itemID string, source work.Message) bool {
	return source.AuthorID == state.Work.OwnerID ||
		source.AuthorID == DutyAuthorID && state.IsScheduledOwnerInput(itemID, source.ID)
}

// telegramJournalKey gives one request of the agent within one assignment its journal key on the computer: a repeated call with the
// same request reads the original outcome instead of sending again, and another request is another message.
func telegramJournalKey(workID, itemID, requestID string) string {
	key := sha256.Sum256([]byte(workID + "\x00" + itemID + "\x00" + requestID))
	return "work-" + hex.EncodeToString(key[:])
}

// The refusal codes of a Telegram write the work core answers, next to a sentence the model reads.
const (
	// TelegramCodeNeedsOwnerRequest refuses a write of an attempt that does not serve the owner's own assignment in the owner's private Work.
	TelegramCodeNeedsOwnerRequest = "telegram_write_needs_owner_request"
	// TelegramCodeHeld refuses a write while an earlier write of the Work has no receipt yet; the host asks again after a few seconds.
	TelegramCodeHeld = "telegram_send_held"
	// TelegramCodeUnavailable refuses a write whose attempt is no longer the open one, or whose call does not fit.
	TelegramCodeUnavailable = "tool_unavailable"
	// TelegramCodeUnknownGrant refuses the report of a grant the work core never gave.
	TelegramCodeUnknownGrant = "telegram_grant_unknown"
	// TelegramCodeAlreadyDone refuses a write whose exact action the journal already holds with a final outcome, confirmed or refused by Telegram.
	TelegramCodeAlreadyDone = "telegram_write_already_done"
	// TelegramCodeOutcomeUnknown refuses a write whose exact action the journal holds without a known outcome: it may have reached Telegram.
	TelegramCodeOutcomeUnknown = "telegram_write_outcome_unknown"
)

// telegramReadScopeGrantID is the grant id of a read-scope probe; it names no grant of the journal, it only fills the answer.
const telegramReadScopeGrantID = "telegram-read-scope"

// The outcomes the record of tool calls keeps for a Telegram write: the grant, and what became of it. They are words of this program; the text
// and the arguments of the write are never kept (D-129 item 6). A confirmed outcome carries the message ids Telegram gave after a colon.
const (
	telegramOutcomeAuthorized = workstate.TelegramAuthorized
	telegramOutcomeConfirmed  = "telegram_confirmed"
	telegramOutcomeUnknown    = "telegram_unknown"
	telegramOutcomeFailed     = "telegram_failed"
)

// telegramHoldWindow is how long a grant without any receipt holds the next write of its Work; after it the grant counts as unknown and no
// longer holds. It equals the window after which Messenger treats a grant without a report as unknown.
const telegramHoldWindow = 10 * time.Minute

// TelegramRefusal is the refusal of a Telegram write or of a report: a stable code and a sentence for the model. It is a typed answer, not
// a failure of the work core.
type TelegramRefusal struct {
	// Code is one of the TelegramCode constants, or a code of the participant gate.
	Code string
	// Message is the sentence the model reads.
	Message string
}

// Error returns the sentence of the refusal.
func (e *TelegramRefusal) Error() string { return e.Message }

// TelegramAuthorizeCall is a write the host asks the work core to admit. The host binds the attempt; the model never names the work or the item.
type TelegramAuthorizeCall struct {
	// Tool is the Telegram write tool.
	Tool string
	// ActionKey identifies the write: scope, tool and digest of the canonical arguments, so a repeated write of the attempt has the same key.
	ActionKey string
	// Peer is the chat the write goes to. The grant keeps its label (telegramPeerLabel), so the owner is asked about the write by its chat.
	Peer string
	// Summary is the short text the owner can read: for a send, its clipped words.
	Summary string
}

// TelegramGrant is the permission of one Telegram write: the journal key as the grant id, and the Telegram random id derived from it.
type TelegramGrant struct {
	// GrantID is the journal key of the write.
	GrantID string
	// RandomID is the Telegram random id of the write; it is never zero.
	RandomID int64
	// Signer is the role of the attempt, which the host signs the attempt's sends with; only the read-scope probe sets it.
	Signer string
}

// TelegramReportCall is the receipt the host reports for a grant.
type TelegramReportCall struct {
	// GrantID is the grant the receipt belongs to.
	GrantID string
	// Status is confirmed, unknown or failed.
	Status string
	// MessageIDs are the message ids Telegram gave.
	MessageIDs []int
	// Peer is the recipient the write named, for the line of the Work thread. It is optional and is not kept in the journal: the grant keeps the
	// peer it was authorized with.
	Peer string
	// Code is the safe code of a failed write (a short lower-case word of the client error class), for the line of a failure. It is
	// optional; a code that is not a safe word is left out of the line.
	Code string
}

// Statuses of a reported Telegram write.
const (
	// TelegramStatusConfirmed means Telegram accepted the write or already had it.
	TelegramStatusConfirmed = "confirmed"
	// TelegramStatusUnknown means the write may or may not have reached Telegram.
	TelegramStatusUnknown = "unknown"
	// TelegramStatusFailed means Telegram refused the write before it changed anything.
	TelegramStatusFailed = "failed"
)

// TelegramAuthorize admits one Telegram write of the attempt the host bound and records the grant in the journal of the Work. The attempt must be
// the open, current one; the write must serve the owner's own assignment in the owner's private Work (AuthorizeTelegramWrite); and no earlier grant
// of the Work may be waiting for its receipt, so two writes never run in parallel. The grant id is the journal key of the action key, and the
// journal keeps what became of it: a repeat of an action that already has an outcome is refused with that outcome, because an edit, a reaction, a
// read mark and a delete carry no random id that Telegram could drop the repeat by, and one whose outcome is not known stays closed until the owner
// reconciles it (TelegramCodeAlreadyDone, TelegramCodeOutcomeUnknown). A call whose tool is [loopv1.ToolTelegramReadScope] is the probe of the
// host before it offers the Telegram tools to an attempt: it is admitted for the same audience as a write and records nothing. A refusal is a
// [*TelegramRefusal]; any other error is a failure of this program's own store.
func (uc *RoleToolCalls) TelegramAuthorize(ctx context.Context, binding workskillv1.Binding, call TelegramAuthorizeCall) (TelegramGrant, error) {
	skills, ok := uc.store.(workstate.SkillStore)
	if !ok || uc.tools == nil {
		return TelegramGrant{}, errors.New("workruntime: the Telegram writes are unavailable")
	}
	if call.Tool == loopv1.ToolTelegramReadScope {
		return uc.telegramReadScope(ctx, skills, binding)
	}
	if !telegramWriteTool(call.Tool) || call.ActionKey == "" || len(call.ActionKey) > 512 || call.Peer == "" || len(call.Peer) > 256 || call.Summary == "" || len(call.Summary) > 8192 {
		return TelegramGrant{}, &TelegramRefusal{Code: TelegramCodeUnavailable, Message: "Not sent. The write does not fit the Telegram tools of a Work."}
	}
	at, err := uc.telegramAttempt(ctx, skills, binding)
	if err != nil {
		return TelegramGrant{}, err
	}
	key, ok, err := uc.AuthorizeTelegramWrite(ctx, TelegramWriteRequest{
		WorkID: binding.Ref.WorkID, ItemID: at.ItemID, Tool: call.Tool, RequestID: call.ActionKey, Recipient: call.Peer, Text: call.Summary,
	})
	if err != nil {
		return TelegramGrant{}, err
	}
	if !ok {
		return TelegramGrant{}, &TelegramRefusal{Code: TelegramCodeNeedsOwnerRequest, Message: "Not sent. A Telegram write needs the owner's own request: do it only for what the owner asked in their own assignment."}
	}
	uc.telegramMu.Lock()
	defer uc.telegramMu.Unlock()
	calls, err := uc.tools.ToolCalls(ctx, binding.Ref.WorkID)
	if err != nil {
		return TelegramGrant{}, err
	}
	now := uc.clock.Now()
	journal := telegramJournal(calls)
	if earlier, known := journal[key]; known {
		return TelegramGrant{}, telegramRepeatRefusal(earlier.latest)
	}
	if held := journal.heldBefore(key, now); held {
		return TelegramGrant{}, &TelegramRefusal{Code: TelegramCodeHeld, Message: "Not sent yet. An earlier Telegram write of this Work is still being confirmed. Do not send it again; wait a few seconds, and if it stays held, ask the owner."}
	}
	if uc.externals.busy(binding.Ref.ExecutionRequestID) {
		return TelegramGrant{}, &TelegramRefusal{Code: TelegramCodeHeld, Message: "Not sent yet. Another action of this turn still runs. Do not send it again; wait a few seconds."}
	}
	if _, err := uc.tools.BeginToolCall(ctx, workstate.ToolCall{
		WorkID: binding.Ref.WorkID, ExecutionRequestID: binding.Ref.ExecutionRequestID, RoleKey: at.Role, ToolName: call.Tool, Digest: key,
		Outcome: telegramOutcomeAuthorized, Peer: telegramPeerLabel(call.Peer), CalledAtMs: now.UnixMilli(), External: true,
	}); err != nil {
		return TelegramGrant{}, err
	}
	return TelegramGrant{GrantID: key, RandomID: loopv1.TelegramRandomID(key)}, nil
}

// telegramReadScope admits the Telegram tools of an attempt that serves the owner's own assignment in the owner's private Work. It records no
// grant: the answer carries a fixed id and a random id only because the host's link requires both.
//
// The check reads the attempt without recording a call (IMPL-084 phase 7 R2-06): the probe runs before every Work attempt of a personal computer, and
// a call of the allowance it took would leave an attempt one native call short whether or not it uses Telegram.
func (uc *RoleToolCalls) telegramReadScope(ctx context.Context, skills workstate.SkillStore, binding workskillv1.Binding) (TelegramGrant, error) {
	reader, ok := skills.(workstate.SkillSessionReader)
	if !ok {
		return TelegramGrant{}, errors.New("the work state cannot be read without a call")
	}
	state, session, err := reader.ReadSkillSession(ctx, binding.Ref.WorkID, binding.Ref.ExecutionRequestID)
	if err != nil {
		return TelegramGrant{}, err
	}
	meta, err := decodeSkillMetadata(session.Data)
	if err != nil {
		return TelegramGrant{}, err
	}
	if meta.Binding != binding || !meta.Native || meta.Closed {
		return TelegramGrant{}, &TelegramRefusal{Code: TelegramCodeUnavailable, Message: "Not offered. The host binding is not open for this attempt."}
	}
	attempt, _, err := validateNativeAttempt(state, binding, false)
	if err != nil {
		return TelegramGrant{}, &TelegramRefusal{Code: TelegramCodeUnavailable, Message: "Not offered. " + err.Error()}
	}
	if state.Trial.Active() {
		return TelegramGrant{}, &TelegramRefusal{Code: TelegramCodeUnavailable, Message: work.TrialRefusal}
	}
	at := attemptRole{Role: attempt.Snapshot.Role, ItemID: attempt.ItemID, ParticipantID: attempt.ParticipantID}
	serves, err := uc.servesOwnerAssignment(ctx, binding.Ref.WorkID, at.ItemID)
	if err != nil {
		return TelegramGrant{}, err
	}
	if !serves {
		return TelegramGrant{}, &TelegramRefusal{Code: TelegramCodeNeedsOwnerRequest, Message: "The Telegram tools are for the owner's own assignment in the owner's private Work. This attempt does not serve one."}
	}
	return TelegramGrant{GrantID: telegramReadScopeGrantID, RandomID: 1, Signer: at.Role}, nil
}

// telegramRepeatRefusal is the refusal of a write whose exact action the journal already holds, by the latest outcome kept for it: an action that
// was done or refused by Telegram is answered with that, and any other (granted and never reported, or reported unknown) is closed as unknown.
func telegramRepeatRefusal(latest string) *TelegramRefusal {
	switch {
	case strings.HasPrefix(latest, telegramOutcomeConfirmed):
		ids := strings.TrimPrefix(strings.TrimPrefix(latest, telegramOutcomeConfirmed), ":")
		message := "Not run again. This exact action was already done."
		if ids != "" {
			message = "Not run again. This exact action was already done (message ids " + ids + ")."
		}
		return &TelegramRefusal{Code: TelegramCodeAlreadyDone, Message: message}
	case latest == telegramOutcomeFailed:
		return &TelegramRefusal{Code: TelegramCodeAlreadyDone, Message: "Not run again. This exact action was refused earlier and changed nothing. Ask the owner before you try another way."}
	}
	return &TelegramRefusal{Code: TelegramCodeOutcomeUnknown, Message: "Not run again. The result of this exact action is not known: it may have reached Telegram. Never send it again; ask the owner."}
}

// TelegramReport records what became of a granted write: confirmed with the message ids, unknown, or failed. It needs the grant the work core
// gave for the same execution request, but not an open attempt: the host reports after the turn ended, and after a restart as unknown. The latest
// outcome of a grant is the one that counts; the same outcome reported again records nothing. A grant the work core never gave is a [*TelegramRefusal].
func (uc *RoleToolCalls) TelegramReport(ctx context.Context, binding workskillv1.Binding, report TelegramReportCall) error {
	if uc.tools == nil {
		return errors.New("workruntime: the Telegram writes are unavailable")
	}
	outcome := ""
	switch report.Status {
	case TelegramStatusConfirmed:
		outcome = telegramOutcomeConfirmed
		if len(report.MessageIDs) > 0 {
			ids := make([]string, len(report.MessageIDs))
			for i, id := range report.MessageIDs {
				ids[i] = strconv.Itoa(id)
			}
			outcome += ":" + strings.Join(ids, ",")
		}
	case TelegramStatusUnknown:
		outcome = telegramOutcomeUnknown
	case TelegramStatusFailed:
		outcome = telegramOutcomeFailed
	default:
		return &TelegramRefusal{Code: TelegramCodeUnavailable, Message: "The status of the report is not one of confirmed, unknown and failed."}
	}
	granted, err := uc.recordTelegramReport(ctx, binding, report.GrantID, outcome)
	if err != nil {
		return err
	}
	return uc.telegramReceipt(ctx, binding.Ref.WorkID, report, granted.execution)
}

// recordTelegramReport keeps the outcome of a grant in the journal of the Work unless the same outcome is kept already, and returns the
// grant. It is refused when the work core gave no such grant for the attempt.
func (uc *RoleToolCalls) recordTelegramReport(ctx context.Context, binding workskillv1.Binding, grantID, outcome string) (telegramGrantRecord, error) {
	uc.telegramMu.Lock()
	defer uc.telegramMu.Unlock()
	telegramJournalMu.Lock()
	defer telegramJournalMu.Unlock()
	calls, err := uc.tools.ToolCalls(ctx, binding.Ref.WorkID)
	if err != nil {
		return telegramGrantRecord{}, err
	}
	granted, known := telegramJournal(calls)[grantID]
	if !known || granted.execution != binding.Ref.ExecutionRequestID {
		return telegramGrantRecord{}, &TelegramRefusal{Code: TelegramCodeUnknownGrant, Message: "The work core gave no such grant for this attempt."}
	}
	if granted.latest == outcome {
		return *granted, nil
	}
	if err := uc.tools.RecordToolCall(ctx, binding.Ref.WorkID, binding.Ref.ExecutionRequestID, granted.role, granted.tool, grantID, outcome, uc.clock.Now().UnixMilli()); err != nil {
		return telegramGrantRecord{}, err
	}
	return *granted, nil
}

// telegramAttempt is the gate of a Telegram write: the host binding is open and its attempt is the current one of the Work. It runs in one short
// transaction with the session of the attempt, as the gate of work_tool does, and returns what the state of the attempt says.
func (uc *RoleToolCalls) telegramAttempt(ctx context.Context, skills workstate.SkillStore, binding workskillv1.Binding) (attemptRole, error) {
	gateID := nativeToolCallPrefix + newReceiptID()
	if gateID == nativeToolCallPrefix {
		return attemptRole{}, errors.New("generate telegram gate id")
	}
	fingerprint, err := skillFingerprint(binding, gateID, workskillv1.OperationTool, nil)
	if err != nil {
		return attemptRole{}, err
	}
	_, _, raw, err := skills.ApplySkillCall(ctx, binding.Ref.WorkID, binding.Ref.ExecutionRequestID, gateID, fingerprint,
		func(state work.State, session workstate.SkillSession) (nextState work.State, emitted []work.Event, emittedOutgoing []work.Outgoing, nextSession workstate.SkillSession, responseJSON json.RawMessage, failure error) {
			meta, err := decodeSkillMetadata(session.Data)
			if err != nil {
				return state, nil, nil, session, nil, err
			}
			gate := workskillv1.Response{RequestID: gateID, ReceiptID: newReceiptID(), Status: workskillv1.StatusApplied, Effect: workskillv1.EffectNone}
			if meta.Binding != binding || !meta.Native || meta.Closed {
				return skillReply(state, session, meta, responseRefusal(gate, "native_binding_mismatch", "the host binding is not open for this attempt", "", "", nil), nil, nil)
			}
			attempt, _, err := validateNativeAttempt(state, binding, false)
			if err != nil {
				return skillReply(state, session, meta, refusalResponse(gate, err, workskillv1.OperationTool, "", ""), nil, nil)
			}
			if state.Trial.Active() {
				return skillReply(state, session, meta, responseRefusal(gate, workskillv1.CodeToolRefused, work.TrialRefusal, "", "", nil), nil, nil)
			}
			gate.Data = mustJSON(attemptRole{Role: attempt.Snapshot.Role, ItemID: attempt.ItemID, ParticipantID: attempt.ParticipantID})
			return skillReply(state, session, meta, gate, nil, nil)
		})
	if errors.Is(err, workstate.ErrSkillCallLimit) {
		return attemptRole{}, &TelegramRefusal{Code: "call_budget", Message: "Not sent. The current attempt exhausted its native call allowance."}
	}
	if err != nil {
		return attemptRole{}, err
	}
	var gate workskillv1.Response
	if err := json.Unmarshal(raw, &gate); err != nil {
		return attemptRole{}, fmt.Errorf("decode telegram gate: %w", err)
	}
	if gate.Status != workskillv1.StatusApplied {
		if gate.Message == work.TrialRefusal {
			return attemptRole{}, &TelegramRefusal{Code: TelegramCodeUnavailable, Message: work.TrialRefusal}
		}
		return attemptRole{}, &TelegramRefusal{Code: TelegramCodeUnavailable, Message: "Not sent. " + gate.Message}
	}
	var at attemptRole
	if err := json.Unmarshal(gate.Data, &at); err != nil {
		return attemptRole{}, fmt.Errorf("decode telegram gate: %w", err)
	}
	return at, nil
}

// telegramGrantRecord is what the record of tool calls says about one Telegram grant.
type telegramGrantRecord struct {
	execution, role, tool string
	// latest is the latest outcome word recorded for the grant, with its message ids.
	latest string
	// at is when the grant was given, in milliseconds.
	at int64
	// peer is the recipient the grant was authorized with, as its label; it is empty for a grant recorded before the peer column.
	peer string
}

// telegramJournalIndex is the Telegram grants of a Work by grant id.
type telegramJournalIndex map[string]*telegramGrantRecord

// telegramJournal reads the Telegram grants out of the calls of a Work, oldest first.
func telegramJournal(calls []workstate.ToolCall) telegramJournalIndex {
	out := telegramJournalIndex{}
	for _, call := range calls {
		if !telegramWriteTool(call.ToolName) {
			continue
		}
		switch {
		case call.Outcome == telegramOutcomeAuthorized:
			if _, seen := out[call.Digest]; !seen {
				out[call.Digest] = &telegramGrantRecord{execution: call.ExecutionRequestID, role: call.RoleKey, tool: call.ToolName, latest: call.Outcome, at: call.CalledAtMs, peer: call.Peer}
			}
		case strings.HasPrefix(call.Outcome, "telegram_"):
			if record := out[call.Digest]; record != nil {
				record.latest = call.Outcome
			}
		}
	}
	return out
}

// telegramAwaited reports a Telegram write of the attempt whose receipt has not come: the attempt begins no other external action before it.
func (uc *RoleToolCalls) telegramAwaited(ctx context.Context, workID, executionID string) (bool, error) {
	uc.telegramMu.Lock()
	defer uc.telegramMu.Unlock()
	calls, err := uc.tools.ToolCalls(ctx, workID)
	if err != nil {
		return false, err
	}
	now := uc.clock.Now().UnixMilli()
	for _, record := range telegramJournal(calls) {
		if record.execution == executionID && record.latest == telegramOutcomeAuthorized && now-record.at < telegramHoldWindow.Milliseconds() {
			return true, nil
		}
	}
	return false, nil
}

// heldBefore reports whether a grant other than key is still waiting for its receipt and was given within the hold window.
func (j telegramJournalIndex) heldBefore(key string, now time.Time) bool {
	for id, record := range j {
		if id != key && record.latest == telegramOutcomeAuthorized && now.UnixMilli()-record.at < telegramHoldWindow.Milliseconds() {
			return true
		}
	}
	return false
}
