package workapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
)

// OpParticipantTelegram is the host callback of the Telegram write gate of a Work attempt (IMPL-084 phase 3-T4b): the host asks the work core to
// authorize one write of the bound attempt, and later reports its receipt. Like the other participant operations it is absent from
// workv1.Request and from the owner command tool.
const OpParticipantTelegram = "participant_telegram"

// The phases of [OpParticipantTelegram].
const (
	// TelegramPhaseAuthorize asks for the grant of one write.
	TelegramPhaseAuthorize = "authorize"
	// TelegramPhaseReport reports the receipt of a granted write.
	TelegramPhaseReport = "report"
)

// maxTelegramReportIDs bounds the message ids of one report; a call names at most one hundred messages.
const maxTelegramReportIDs = 100

// maxTelegramPeerRunes bounds the recipient a report names: a title or an @username, never the text of the write.
const maxTelegramPeerRunes = 64

// maxTelegramCodeBytes bounds the code of a failed write, a short lower-case word of the client error class.
const maxTelegramCodeBytes = 32

// TelegramWrites is the work core's side of the Telegram write gate: it admits a write of a bound attempt and records its receipt.
type TelegramWrites interface {
	// TelegramAuthorize grants one write or refuses it with a [*workruntime.TelegramRefusal].
	TelegramAuthorize(context.Context, workskillv1.Binding, workruntime.TelegramAuthorizeCall) (workruntime.TelegramGrant, error)
	// TelegramReport records the receipt of a granted write.
	TelegramReport(context.Context, workskillv1.Binding, workruntime.TelegramReportCall) error
}

// TelegramAuthorizeRequest is the wire form of a write the host asks the work core to admit.
type TelegramAuthorizeRequest struct {
	// Tool is the Telegram write tool.
	Tool string `json:"tool"`
	// ActionKey identifies the write; a repeat of the same action carries the same key.
	ActionKey string `json:"action_key"`
	// Peer is the chat the write goes to.
	Peer string `json:"peer"`
	// Summary is the short text the owner can read.
	Summary string `json:"summary"`
}

// TelegramReportRequest is the wire form of the receipt of a granted write.
type TelegramReportRequest struct {
	// GrantID is the grant the receipt belongs to.
	GrantID string `json:"grant_id"`
	// Status is confirmed, unknown or failed.
	Status string `json:"status"`
	// MessageIDs are the message ids Telegram gave.
	MessageIDs []int `json:"message_ids,omitempty"`
	// Peer is the recipient of the write, as a title or an @username. It is optional and never the text of the write.
	Peer string `json:"peer,omitempty"`
	// Code is the safe code of a failed write, a short lower-case word such as flood_wait. It is optional.
	Code string `json:"code,omitempty"`
}

// TelegramGrantAnswer is the wire form of the grant of one write.
type TelegramGrantAnswer struct {
	// GrantID is the journal key of the write.
	GrantID string `json:"grant_id"`
	// RandomID is the Telegram random id of the write.
	RandomID int64 `json:"random_id"`
	// Signer is the role the host signs the attempt's sends with; only the read-scope answer carries it.
	Signer string `json:"signer,omitempty"`
}

// TelegramRefusal is the refusal of the work core to a write or a report, with the code and the sentence the model reads. It is a typed
// answer, never a failure of the transport.
type TelegramRefusal struct {
	// Code is the stable code of the refusal.
	Code string `json:"code"`
	// Message is the sentence the model reads.
	Message string `json:"message"`
}

// Error returns the sentence of the refusal.
func (e *TelegramRefusal) Error() string { return e.Message }

type participantTelegramRequest struct {
	V         int                       `json:"v"`
	Op        string                    `json:"op"`
	Binding   workskillv1.Binding       `json:"binding"`
	Phase     string                    `json:"phase"`
	Authorize *TelegramAuthorizeRequest `json:"authorize,omitempty"`
	Report    *TelegramReportRequest    `json:"report,omitempty"`
}

type participantTelegramReply struct {
	V       int                  `json:"v"`
	OK      bool                 `json:"ok,omitempty"`
	Grant   *TelegramGrantAnswer `json:"grant,omitempty"`
	Refused *TelegramRefusal     `json:"refused,omitempty"`
	Error   *workv1.Error        `json:"error,omitempty"`
}

// validateTelegramRequest checks only the representation bounds; the work core decides who may write.
func validateTelegramRequest(req participantTelegramRequest) error {
	if err := validateBinding(req.Binding); err != nil {
		return err
	}
	switch {
	case req.Phase == TelegramPhaseAuthorize && req.Authorize != nil && req.Report == nil:
		a := req.Authorize
		if a.Tool == "" || a.ActionKey == "" || a.Peer == "" || a.Summary == "" ||
			checkText(a.Tool, workskillv1.MaxToolName) != nil || len(a.ActionKey) > 512 || checkBody(a.ActionKey) != nil ||
			len(a.Peer) > 256 || checkBody(a.Peer) != nil || len(a.Summary) > 8192 || checkBody(a.Summary) != nil {
			return errInvalidPayload
		}
		return nil
	case req.Phase == TelegramPhaseReport && req.Report != nil && req.Authorize == nil:
		r := req.Report
		if r.GrantID == "" || len(r.GrantID) > 256 || checkBody(r.GrantID) != nil || len(r.MessageIDs) > maxTelegramReportIDs ||
			!validTelegramPeer(r.Peer) || !validTelegramCode(r.Code) {
			return errInvalidPayload
		}
		switch r.Status {
		case workruntime.TelegramStatusConfirmed, workruntime.TelegramStatusUnknown, workruntime.TelegramStatusFailed:
		default:
			return errInvalidPayload
		}
		for _, id := range r.MessageIDs {
			if id < 1 {
				return errInvalidPayload
			}
		}
		return nil
	}
	return errInvalidPayload
}

// validTelegramPeer reports whether a recipient fits a report: empty, or at most maxTelegramPeerRunes runes of plain text.
func validTelegramPeer(peer string) bool {
	if peer == "" {
		return true
	}
	return utf8.RuneCountInString(peer) <= maxTelegramPeerRunes && checkBody(peer) == nil && !strings.ContainsFunc(peer, unicode.IsControl)
}

// validTelegramCode reports whether a failure code fits a report: empty, or at most maxTelegramCodeBytes bytes of lower-case letters and
// underscores.
func validTelegramCode(code string) bool {
	if len(code) > maxTelegramCodeBytes {
		return false
	}
	for i := range len(code) {
		if c := code[i]; (c < 'a' || c > 'z') && c != '_' {
			return false
		}
	}
	return true
}

func isTelegramOp(body []byte) bool {
	var probe struct {
		Op string `json:"op"`
	}
	return json.Unmarshal(body, &probe) == nil && probe.Op == OpParticipantTelegram
}

func (s *Server) participantTelegramAnswer(ctx context.Context, body []byte) ([]byte, bool) {
	if !isTelegramOp(body) {
		return nil, false
	}
	reply := func(r participantTelegramReply) ([]byte, bool) {
		r.V = workskillv1.Version
		raw, err := json.Marshal(r)
		if err != nil {
			raw = []byte(`{"v":1,"error":{"code":"internal","message":"internal error"}}`)
		}
		return raw, true
	}
	var req participantTelegramRequest
	if err := decodeStrict(body, &req); err != nil || req.V != workskillv1.Version || req.Op != OpParticipantTelegram || validateTelegramRequest(req) != nil {
		return reply(participantTelegramReply{Error: &workv1.Error{Code: workv1.CodeInvalidRequest, Message: "the telegram call does not fit the protocol"}})
	}
	if s.deps.ParticipantTelegram == nil {
		return reply(participantTelegramReply{Refused: &TelegramRefusal{Code: workruntime.TelegramCodeUnavailable, Message: "Not sent. The work core of this computer has no Telegram write gate."}})
	}
	if req.Phase == TelegramPhaseReport {
		err := s.deps.ParticipantTelegram.TelegramReport(ctx, req.Binding, workruntime.TelegramReportCall{GrantID: req.Report.GrantID, Status: req.Report.Status, MessageIDs: req.Report.MessageIDs, Peer: req.Report.Peer, Code: req.Report.Code})
		if refusal, ok := errors.AsType[*workruntime.TelegramRefusal](err); ok {
			return reply(participantTelegramReply{Refused: &TelegramRefusal{Code: refusal.Code, Message: refusal.Message}})
		}
		if err != nil {
			return reply(participantTelegramReply{Error: failure(err)})
		}
		return reply(participantTelegramReply{OK: true})
	}
	a := req.Authorize
	grant, err := s.deps.ParticipantTelegram.TelegramAuthorize(ctx, req.Binding, workruntime.TelegramAuthorizeCall{Tool: a.Tool, ActionKey: a.ActionKey, Peer: a.Peer, Summary: a.Summary})
	if refusal, ok := errors.AsType[*workruntime.TelegramRefusal](err); ok {
		return reply(participantTelegramReply{Refused: &TelegramRefusal{Code: refusal.Code, Message: refusal.Message}})
	}
	if err != nil {
		return reply(participantTelegramReply{Error: failure(err)})
	}
	return reply(participantTelegramReply{Grant: &TelegramGrantAnswer{GrantID: grant.GrantID, RandomID: grant.RandomID, Signer: grant.Signer}})
}

// TelegramAuthorize asks the work core to admit one Telegram write of the attempt the host bound. A refusal of the work core is a
// [*TelegramRefusal]; any other error is a failure of the transport or of the work core, and then nothing may be sent.
func (c *Client) TelegramAuthorize(ctx context.Context, binding workskillv1.Binding, call TelegramAuthorizeRequest) (TelegramGrantAnswer, error) {
	reply, err := c.telegram(ctx, participantTelegramRequest{V: workskillv1.Version, Op: OpParticipantTelegram, Binding: binding, Phase: TelegramPhaseAuthorize, Authorize: &call})
	if err != nil {
		return TelegramGrantAnswer{}, err
	}
	if reply.Grant == nil || reply.Grant.GrantID == "" || reply.Grant.RandomID < 1 {
		return TelegramGrantAnswer{}, errBadParticipantAnswer
	}
	return *reply.Grant, nil
}

// TelegramReport reports the receipt of a granted write to the work core. A refusal is a [*TelegramRefusal].
func (c *Client) TelegramReport(ctx context.Context, binding workskillv1.Binding, report TelegramReportRequest) error {
	reply, err := c.telegram(ctx, participantTelegramRequest{V: workskillv1.Version, Op: OpParticipantTelegram, Binding: binding, Phase: TelegramPhaseReport, Report: &report})
	if err != nil {
		return err
	}
	if !reply.OK {
		return errBadParticipantAnswer
	}
	return nil
}

func (c *Client) telegram(ctx context.Context, req participantTelegramRequest) (participantTelegramReply, error) {
	if err := validateTelegramRequest(req); err != nil {
		return participantTelegramReply{}, err
	}
	body, err := json.Marshal(req)
	if err != nil {
		return participantTelegramReply{}, fmt.Errorf("encode telegram call: %w", err)
	}
	raw, err := c.exchange(ctx, body)
	if err != nil {
		return participantTelegramReply{}, err
	}
	var reply participantTelegramReply
	if err := decodeStrict(raw, &reply); err != nil {
		return participantTelegramReply{}, fmt.Errorf("%w: %w", errBadParticipantAnswer, err)
	}
	if reply.V != workskillv1.Version {
		return participantTelegramReply{}, errUnsupportedAnswer
	}
	if reply.Error != nil {
		return participantTelegramReply{}, &RemoteError{Code: reply.Error.Code, Message: reply.Error.Message}
	}
	if reply.Refused != nil {
		return participantTelegramReply{}, reply.Refused
	}
	return reply, nil
}
