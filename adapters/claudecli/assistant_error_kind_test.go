package claudecli_test

import (
	"errors"
	"strings"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/claudecli"
)

// assistantError is an assistant line whose error field names the failure of the turn (Claude CLI 2.1.337 stream-json); the
// message of the line is left out, the parser reads no text of it for this.
func assistantError(word string) string {
	return `{"type":"assistant","error":"` + word + `","session_id":"s-1"}`
}

// TestParseClassifiesTheAssistantErrorOfTheCLI is the kind of a failed turn by the error field of its assistant line: the lost
// login and the billing are typed, rate_limit is the limit without a rate_limit_event, and every other word is no kind.
func TestParseClassifiesTheAssistantErrorOfTheCLI(t *testing.T) {
	t.Parallel()
	type want struct {
		failure ports.ErrorKind // kind of the ProviderFailure, empty when the failure has none
		limit   string          // receipt code of the ProviderLimitError, empty when there is none
	}
	for word, w := range map[string]want{
		"authentication_failed":     {failure: ports.ErrorKindAuthLost},
		"oauth_org_not_allowed":     {failure: ports.ErrorKindAuthLost},
		"account_on_hold":           {failure: ports.ErrorKindAuthLost},
		"verification_required":     {failure: ports.ErrorKindAuthLost},
		"billing_error":             {failure: ports.ErrorKindBilling},
		"rate_limit":                {limit: "provider_limit"},
		"overloaded":                {},
		"server_error":              {},
		"invalid_request":           {},
		"unknown":                   {},
		"model_not_found":           {},
		"a_word_the_cli_adds_later": {},
	} {
		lines := []string{initLine, assistantError(word), errorEnd}
		_, err := claudecli.Parse([]byte(strings.Join(lines, "\n")), nil)
		if err == nil {
			t.Fatalf("%s: no failure", word)
		}
		failure, isFailure := errors.AsType[*ports.ProviderFailure](err)
		if isFailure != (w.failure != "") || (isFailure && failure.Kind != w.failure) {
			t.Fatalf("%s: provider failure = %v (%v), want kind %q", word, isFailure, err, w.failure)
		}
		limit, isLimit := errors.AsType[*ports.ProviderLimitError](err)
		if isLimit != (w.limit != "") || (isLimit && limit.Code() != w.limit) {
			t.Fatalf("%s: limit = %v (%v), want code %q", word, isLimit, err, w.limit)
		}
		var safe interface{ Safe() string }
		if !errors.As(err, &safe) || !strings.HasPrefix(safe.Safe(), "claude_") {
			t.Fatalf("%s: the safe class of the CLI is lost: %v", word, err)
		}
	}
}

// TestParseKeepsTheLimitReceiptBehindALostLogin: a rejected rate_limit_event keeps its receipt time when the assistant line also
// names the lost login, and the kind is added around it.
func TestParseKeepsTheLimitReceiptBehindALostLogin(t *testing.T) {
	t.Parallel()
	lines := []string{initLine, rejected, assistantError("authentication_failed"), errorEnd}
	_, err := claudecli.Parse([]byte(strings.Join(lines, "\n")), nil)
	failure, ok := errors.AsType[*ports.ProviderFailure](err)
	if !ok || failure.Kind != ports.ErrorKindAuthLost {
		t.Fatalf("kind = %v (%v), want auth_lost", ok, err)
	}
	limit, ok := errors.AsType[*ports.ProviderLimitError](err)
	if !ok || limit.Code() != "provider_limit:2026-11-05T15:40:00Z" {
		t.Fatalf("limit = %v (%v), want the reset of the rejected event", ok, err)
	}
}

// TestParseAssistantErrorOfASucceededTurnIsNoFailure: an assistant error line followed by a successful result is a success, as
// the limit of the rejected event is.
func TestParseAssistantErrorOfASucceededTurnIsNoFailure(t *testing.T) {
	t.Parallel()
	lines := []string{initLine, assistantError("billing_error"), success}
	res, err := claudecli.Parse([]byte(strings.Join(lines, "\n")), nil)
	if err != nil || res.RawText != "done" {
		t.Fatalf("a turn that still succeeded: %+v %v", res, err)
	}
}

// TestParseObjectValuedErrorFieldKeepsTheLine: the error field of another line type may be an object; the line still decodes, so
// the failure keeps its own class and a success is still a success.
func TestParseObjectValuedErrorFieldKeepsTheLine(t *testing.T) {
	t.Parallel()
	objectErr := `{"type":"result","subtype":"error_during_execution","is_error":true,"result":"x","error":{"code":"x"},"session_id":"s-1"}`
	_, err := claudecli.Parse([]byte(initLine+"\n"+objectErr), nil)
	var safe interface{ Safe() string }
	if !errors.As(err, &safe) || safe.Safe() != "claude_result_error_during_execution" {
		t.Fatalf("the result line with an object error was lost: %v", err)
	}
	if _, ok := errors.AsType[*ports.ProviderFailure](err); ok {
		t.Fatalf("an object error field is no kind: %v", err)
	}
	successWithObject := `{"type":"result","subtype":"success","is_error":false,"result":"done","error":{"code":"x"},"session_id":"s-1"}`
	if res, err := claudecli.Parse([]byte(initLine+"\n"+successWithObject), nil); err != nil || res.RawText != "done" {
		t.Fatalf("a success with an object error field: %+v %v", res, err)
	}
	objectAssistant := `{"type":"assistant","error":{"code":"authentication_failed"},"session_id":"s-1"}`
	if res, err := claudecli.Parse([]byte(strings.Join([]string{initLine, objectAssistant, success}, "\n")), nil); err != nil || res.RawText != "done" {
		t.Fatalf("an object error on an assistant line is no kind: %+v %v", res, err)
	}
}
