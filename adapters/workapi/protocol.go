package workapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// errUnknownOp reports an op that is neither an operation nor a command.
var errUnknownOp = errors.New("workapi: unknown op")

// errInvalidPayload reports a payload that does not fit its operation.
var errInvalidPayload = errors.New("workapi: payload does not fit the operation")

// errTextRefused reports an id or a reason that is too long, not valid UTF-8, or holds a control character.
var errTextRefused = fmt.Errorf("%w: an id or a reason is too long or is not plain text", errInvalidPayload)

// failed builds the answer of a call that failed before any store was reached.
func failed(code, message string) workv1.Response {
	return workv1.Response{V: workv1.Version, Error: &workv1.Error{Code: code, Message: message}}
}

// failure maps an error of a use case to its protocol error. A domain refusal keeps its stable code and
// the sentence of package work for it; every other error that is not a known store error is internal,
// and its text is not sent.
func failure(err error) *workv1.Error {
	switch {
	case errors.Is(err, workstate.ErrLocalFactoryLimit):
		return &workv1.Error{Code: workv1.CodeFactoryLimit, Message: "the owner-granted local creation or invitation budget is full"}
	case errors.Is(err, workstate.ErrTimerLimit):
		return &workv1.Error{Code: workv1.CodeTimerLimit, Message: "the owner's active timer limit is reached"}
	case errors.Is(err, workstate.ErrTimerNotFound):
		return &workv1.Error{Code: workv1.CodeNotFound, Message: "the timer is not found"}
	case errors.Is(err, workstate.ErrTimerNotCancelable):
		return &workv1.Error{Code: workv1.CodeTimerNotCancelable, Message: "the timer has already started dispatch or is terminal"}
	case errors.Is(err, workstate.ErrTimerNotFuture):
		return &workv1.Error{Code: workv1.CodeTimerNotFuture, Message: "the timer due time must be in the future"}
	}
	if code, ok := workstate.RefusalCode(err); ok {
		return &workv1.Error{Code: code, Message: workstate.RefusalError(code).Error()}
	}
	switch {
	case errors.Is(err, workstate.ErrFingerprintMismatch):
		return &workv1.Error{Code: workv1.CodeFingerprintMismatch, Message: workstate.ErrFingerprintMismatch.Error()}
	case errors.Is(err, workstate.ErrUnknownWork):
		return &workv1.Error{Code: workv1.CodeUnknownWork, Message: workstate.ErrUnknownWork.Error()}
	case errors.Is(err, workruntime.ErrUnsupportedOp), errors.Is(err, errUnknownOp):
		return &workv1.Error{Code: workv1.CodeUnknownOp, Message: "the op is not an operation or a command of the work"}
	case errors.Is(err, errInvalidPayload):
		return &workv1.Error{Code: workv1.CodeInvalidRequest, Message: "the payload does not fit the operation"}
	case errors.Is(err, context.DeadlineExceeded):
		return &workv1.Error{Code: workv1.CodeTimeout, Message: "the request did not finish within the timeout"}
	}
	return &workv1.Error{Code: workv1.CodeInternal, Message: "internal error"}
}

// receiptView converts a stored receipt to its protocol form.
func receiptView(r workstate.Receipt) *workv1.Receipt {
	return &workv1.Receipt{
		CommandID: r.CommandID,
		Applied:   r.Applied,
		Refusal:   r.Refusal,
		FirstSeq:  r.FirstSeq,
		LastSeq:   r.LastSeq,
		At:        r.At.UTC().Format("2006-01-02T15:04:05.999999999Z07:00"),
		Replayed:  r.Replayed,
	}
}

// commandReply answers a command with its receipt and the views of the items the command named, read from the
// state the command left. The touched items are kept on a refusal too, so the caller reads the current item from
// the answer. A register answer names no item and passes an empty payload.
func commandReply(res workruntime.CommandResult, err error, p commandPayload) workv1.Response {
	resp := workv1.Response{V: workv1.Version}
	if res.Receipt.CommandID != "" {
		resp.Receipt = receiptView(res.Receipt)
	}
	if res.State.Work.ID != "" {
		resp.Touched = touchedItems(res.State, p)
	}
	if err != nil {
		resp.Error = failure(err)
	}
	return resp
}

// decodeStrict decodes raw into v and refuses any field that v does not declare, and any data after the one
// JSON value. An empty payload leaves v at its zero value.
func decodeStrict(raw json.RawMessage, v any) error {
	if len(raw) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("%w: %w", errInvalidPayload, err)
	}
	if err := requireEnd(dec); err != nil {
		return fmt.Errorf("%w: %w", errInvalidPayload, err)
	}
	return nil
}

// decodeEnvelope decodes one request document strictly. The body must be a JSON object, a field the protocol
// does not declare is an error, and so is any data after the object; an empty body is an error too.
func decodeEnvelope(body []byte, req *workv1.Request) error {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("the request is not a JSON object")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(req); err != nil {
		return err
	}
	return requireEnd(dec)
}

// requireEnd returns an error when the decoder has more input after the value it decoded.
func requireEnd(dec *json.Decoder) error {
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("data after the JSON value")
	}
	return nil
}

// checkText refuses a text that is longer than limit bytes, that is not valid UTF-8, or that holds a control
// character. A text that passes encodes to at most twice its length, which the size bound of package workapi uses.
func checkText(value string, limit int) error {
	if len(value) > limit || !utf8.ValidString(value) || strings.ContainsFunc(value, unicode.IsControl) {
		return errTextRefused
	}
	return nil
}

// checkBody refuses a free text that cannot be stored and projected: invalid UTF-8 or a NUL. Line breaks and other white
// space stay, and the length is left to the operation, which bounds its own texts.
func checkBody(value string) error {
	if !utf8.ValidString(value) || strings.ContainsRune(value, 0) {
		return errTextRefused
	}
	return nil
}

// checkID refuses an id that does not fit workv1.MaxIDBytes. An empty id passes: an operation that needs the id
// refuses it itself.
func checkID(id string) error {
	return checkText(id, workv1.MaxIDBytes)
}

// checkIDs returns the first refusal of the ids, each checked by checkID.
func checkIDs(ids ...string) error {
	for _, id := range ids {
		if err := checkID(id); err != nil {
			return err
		}
	}
	return nil
}

// checkReason refuses a reason that does not fit workv1.MaxReasonBytes, under the rules of checkText.
func checkReason(reason string) error {
	return checkText(reason, workv1.MaxReasonBytes)
}
