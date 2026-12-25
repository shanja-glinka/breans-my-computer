package codexappserver

import (
	"encoding/json"
	"strconv"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// TestTurnCompletedKindOfAFailedTurn is the kind of a failed turn by its codexErrorInfo: a turn that completed is final, so no
// retry is pending. A shape the host does not read leaves the kind empty and still delivers the event.
func TestTurnCompletedKindOfAFailedTurn(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		info string // the codexErrorInfo as JSON; empty leaves the field out
		want ports.ErrorKind
	}{
		"usage limit":                    {`"usageLimitExceeded"`, ports.ErrorKindRateLimit},
		"rate limit":                     {`"rateLimitExceeded"`, ports.ErrorKindRateLimit},
		"unauthorized":                   {`"unauthorized"`, ports.ErrorKindAuthLost},
		"connection failed, status null": {`{"httpConnectionFailed":{"httpStatusCode":null}}`, ports.ErrorKindProviderNetwork},
		"connection failed, 400":         {`{"httpConnectionFailed":{"httpStatusCode":400}}`, ports.ErrorKindProviderNetwork},
		"stream disconnected, no status": {`{"responseStreamDisconnected":{}}`, ports.ErrorKindProviderNetwork},
		"stream connection, 429":         {`{"responseStreamConnectionFailed":{"httpStatusCode":429}}`, ""},
		"too many attempts, 529":         {`{"responseTooManyFailedAttempts":{"httpStatusCode":529}}`, ""},
		"stream disconnected, 503":       {`{"responseStreamDisconnected":{"httpStatusCode":503}}`, ""},
		"server overloaded":              {`"serverOverloaded"`, ""},
		"internal server error":          {`"internalServerError"`, ""},
		"an unknown word":                {`"somethingNew"`, ""},
		"a number instead of a kind":     {`42`, ""},
		"two keys in one object":         {`{"httpConnectionFailed":{"httpStatusCode":null},"other":{}}`, ""},
		"null kind":                      {`null`, ""},
		"no kind at all":                 {"", ""},
	} {
		errJSON := `{"message":"boom"}`
		if tc.info != "" {
			errJSON = `{"message":"boom","codexErrorInfo":` + tc.info + `}`
		}
		params := `{"threadId":"th-1","turn":{"id":"tu-1","status":"failed","error":` + errJSON + `}}`
		ev, ok := reduce("turn/completed", json.RawMessage(params), time.Time{})
		if !ok || ev.Kind != ports.AgentTurnCompleted || ev.Status != "failed" || ev.Error != "boom" {
			t.Fatalf("%s: the failed turn was not delivered: %+v %v", name, ev, ok)
		}
		if ev.ErrorKind != tc.want {
			t.Fatalf("%s: kind = %q, want %q", name, ev.ErrorKind, tc.want)
		}
	}
}

// TestErrorNotificationKindRespectsTheRetry: a network failure the server retries (willRetry true) has no kind yet; a typed
// limit or a lost login keeps its kind whatever the retry flag says.
func TestErrorNotificationKindRespectsTheRetry(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		willRetry string // the JSON literal of willRetry
		info      string
		want      ports.ErrorKind
	}{
		"network retried":    {"true", `{"httpConnectionFailed":{"httpStatusCode":null}}`, ""},
		"network final":      {"false", `{"responseStreamDisconnected":{"httpStatusCode":null}}`, ports.ErrorKindProviderNetwork},
		"network final, 502": {"false", `{"responseStreamDisconnected":{"httpStatusCode":502}}`, ""},
		"network final, 418": {"false", `{"responseStreamDisconnected":{"httpStatusCode":418}}`, ports.ErrorKindProviderNetwork},
		"limit retried":      {"true", `"usageLimitExceeded"`, ports.ErrorKindRateLimit},
		"login lost":         {"false", `"unauthorized"`, ports.ErrorKindAuthLost},
		"overloaded, final":  {"false", `"serverOverloaded"`, ""},
	} {
		params := `{"threadId":"th-1","turnId":"tu-1","willRetry":` + tc.willRetry + `,"error":{"message":"server issue","codexErrorInfo":` + tc.info + `}}`
		ev, ok := reduce("error", json.RawMessage(params), time.Time{})
		if !ok || ev.Kind != ports.AgentServerError || ev.Error != "server issue" {
			t.Fatalf("%s: the error was not delivered: %+v %v", name, ev, ok)
		}
		if ev.ErrorKind != tc.want {
			t.Fatalf("%s: kind = %q, want %q", name, ev.ErrorKind, tc.want)
		}
	}
}

// TestMissingSignInIsALostLoginWhateverTheVariant (IMPL-087 live r3): a login without credentials (an empty CODEX_HOME) is a lost sign-in when
// the message names it, even when the variant says the connection failed, so the window shows the login's sign-in command instead of
// «not answering». A connection failure whose message names nothing of the kind stays provider_network.
func TestMissingSignInIsALostLoginWhateverTheVariant(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		message string
		info    string
		want    ports.ErrorKind
	}{
		"not logged in, connection variant": {"Not logged in. Run codex login.", `{"responseStreamConnectionFailed":{"httpStatusCode":null}}`, ports.ErrorKindAuthLost},
		"401 without a variant":             {"unexpected status 401 Unauthorized: Missing bearer authentication in header", "", ports.ErrorKindAuthLost},
		"expired login that nothing renews": {"workspace routing discovery unauthorized (401)", `"other"`, ports.ErrorKindAuthLost},
		"token expired, retried":            {"token_expired: please log in again", `{"httpConnectionFailed":{"httpStatusCode":null}}`, ports.ErrorKindAuthLost},
		"plain connection failure":          {"stream disconnected before completion", `{"responseStreamDisconnected":{"httpStatusCode":null}}`, ports.ErrorKindProviderNetwork},
		"a word that only resembles":        {"the login page is slow", `"serverOverloaded"`, ""},
	} {
		errJSON := `{"message":` + strconv.Quote(tc.message) + `}`
		if tc.info != "" {
			errJSON = `{"message":` + strconv.Quote(tc.message) + `,"codexErrorInfo":` + tc.info + `}`
		}
		params := `{"threadId":"th-1","turnId":"tu-1","willRetry":false,"error":` + errJSON + `}`
		ev, ok := reduce("error", json.RawMessage(params), time.Time{})
		if !ok || ev.ErrorKind != tc.want {
			t.Fatalf("%s: kind = %q (%v), want %q", name, ev.ErrorKind, ok, tc.want)
		}
	}
}

// TestErrorKindReachesTheHostThroughTheServer: the kind of a failure is on the event the server delivers to its host, and a
// failure with an unknown shape is delivered without a kind.
func TestErrorKindReachesTheHostThroughTheServer(t *testing.T) {
	runner, srv := launchFake(t, nil)
	f := runner.only(t)
	f.emit(j("{'method':'turn/completed','params':{'threadId':'th-1','turn':{'id':'tu-1','status':'failed','error':{'message':'limit','codexErrorInfo':'usageLimitExceeded'},'items':[]}}}"))
	f.emit(j("{'method':'error','params':{'threadId':'th-1','turnId':'tu-1','willRetry':false,'error':{'message':'down','codexErrorInfo':{'httpConnectionFailed':{'httpStatusCode':null}}}}}"))
	f.emit(j("{'method':'turn/completed','params':{'threadId':'th-2','turn':{'id':'tu-2','status':'failed','error':{'message':'odd','codexErrorInfo':{'a':1,'b':2}},'items':[]}}}"))
	first := nextEvent(t, srv)
	if first.Kind != ports.AgentTurnCompleted || first.ErrorKind != ports.ErrorKindRateLimit {
		t.Fatalf("the limit of the turn = %+v, want rate_limit", first)
	}
	second := nextEvent(t, srv)
	if second.Kind != ports.AgentServerError || second.ErrorKind != ports.ErrorKindProviderNetwork {
		t.Fatalf("the network error = %+v, want provider_network", second)
	}
	third := nextEvent(t, srv)
	if third.Kind != ports.AgentTurnCompleted || third.ThreadID != "th-2" || third.Error != "odd" || third.ErrorKind != "" {
		t.Fatalf("the unknown shape = %+v, want the event without a kind", third)
	}
}

// TestOverloadStatusIsNoLostLoginWhateverTheMessage (IMPL-087 R4-05): an HTTP status of the overload family is the provider's own state, read
// from the structured fields before the text: a 529 whose message happens to name a sign-in is no lost login and switches nothing. A lost
// login the variant names and a limit keep their kind.
func TestOverloadStatusIsNoLostLoginWhateverTheMessage(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		message string
		info    string
		want    ports.ErrorKind
	}{
		"529 that names a sign-in":      {"overloaded, please log in later", `{"httpConnectionFailed":{"httpStatusCode":529}}`, ""},
		"503 stream that names a login": {"not logged in: upstream 503", `{"responseStreamDisconnected":{"httpStatusCode":503}}`, ""},
		"429 too many attempts":         {"please log in", `{"responseTooManyFailedAttempts":{"httpStatusCode":429}}`, ""},
		"unauthorized variant":          {"server busy", `"unauthorized"`, ports.ErrorKindAuthLost},
		"limit variant":                 {"please log in", `"usageLimitExceeded"`, ports.ErrorKindRateLimit},
		"sign-in text, no status":       {"please log in", `{"httpConnectionFailed":{"httpStatusCode":null}}`, ports.ErrorKindAuthLost},
		"sign-in text, a 400 status":    {"please log in", `{"httpConnectionFailed":{"httpStatusCode":400}}`, ports.ErrorKindAuthLost},
	} {
		params := `{"threadId":"th-1","turnId":"tu-1","willRetry":false,"error":{"message":` + strconv.Quote(tc.message) + `,"codexErrorInfo":` + tc.info + `}}`
		ev, ok := reduce("error", json.RawMessage(params), time.Time{})
		if !ok || ev.ErrorKind != tc.want {
			t.Fatalf("%s: kind = %q (%v), want %q", name, ev.ErrorKind, ok, tc.want)
		}
	}
}
