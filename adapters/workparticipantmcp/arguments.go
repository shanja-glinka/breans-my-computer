package workparticipantmcp

import (
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
)

type workListArgs struct {
	RequestID string `json:"request_id"`
	Kind      string `json:"kind"`
	Version   string `json:"version,omitempty"`
	Cursor    string `json:"cursor,omitempty"`
	MaxBytes  int    `json:"max_bytes,omitempty"`
}
type workReadArgs struct {
	RequestID  string `json:"request_id"`
	Operation  string `json:"operation"`
	ItemID     string `json:"item_id,omitempty"`
	SourceKind string `json:"source_kind,omitempty"`
	SourceID   string `json:"source_id,omitempty"`
	Version    string `json:"version,omitempty"`
	Cursor     string `json:"cursor,omitempty"`
	MaxBytes   int    `json:"max_bytes,omitempty"`
}
type workReceiptArgs struct {
	RequestID         string `json:"request_id"`
	OriginalRequestID string `json:"original_request_id"`
	ReceiptID         string `json:"receipt_id,omitempty"`
}
type workSendArgs struct {
	RequestID  string `json:"request_id"`
	To         string `json:"to"`
	Kind       string `json:"kind"`
	Text       string `json:"text"`
	ReplyTo    string `json:"reply_to,omitempty"`
	QuestionID string `json:"question_id,omitempty"`
}
type workConditionArgs struct {
	RequestID      string `json:"request_id"`
	RootItemID     string `json:"root_item_id"`
	MessageID      string `json:"message_id,omitempty"`
	Interpretation string `json:"interpretation"`
}
type workPrepareArgs struct {
	RequestID         string           `json:"request_id"`
	Action            json.RawMessage  `json:"action"`
	ExpectedRevisions map[string]int64 `json:"expected_revisions,omitempty"`
}
type workToolArgs struct {
	Name      string            `json:"name"`
	Arguments map[string]string `json:"arguments,omitempty"`
}
type workCancelArgs struct {
	RequestID string `json:"request_id"`
}

func requestIDOf(value any) (string, error) {
	switch args := value.(type) {
	case *workListArgs:
		return args.RequestID, nil
	case *workReadArgs:
		return args.RequestID, nil
	case *workReceiptArgs:
		return args.RequestID, nil
	case *workSendArgs:
		return args.RequestID, nil
	case *workConditionArgs:
		return args.RequestID, nil
	case *workPrepareArgs:
		return args.RequestID, nil
	case *workCancelArgs:
		return args.RequestID, nil
	default:
		return "", errors.New("request_id unavailable")
	}
}

func validRequestID(value string) bool {
	return value != "" && len(value) <= workskillv1.MaxRequestIDBytes && utf8.ValidString(value) && strings.TrimSpace(value) != ""
}
