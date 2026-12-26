package codexappserver

import (
	"errors"
	"strings"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// TestOnlyThePreconditionRefusalsOfSteerMeanTheTurnEnded: the server's own texts for an ended or another turn are ErrNoActiveTurn,
// an unknown thread is ErrThreadNotFound, and any other failure stays unknown, since the input may have arrived (IMPL-083 F04).
func TestOnlyThePreconditionRefusalsOfSteerMeanTheTurnEnded(t *testing.T) {
	_, srv := launchFake(t, func(f *fakeSession, req wireLine) {
		if req.Method != "turn/steer" {
			return
		}
		switch paramOf(req, "expectedTurnId") {
		case "ended":
			f.fail(req.ID, -32600, "no active turn to steer")
		case "other":
			f.fail(req.ID, -32600, "expected active turn id `other` but found `tu-2`")
		case "nothread":
			f.fail(req.ID, -32600, "thread not found: th-9")
		default:
			f.fail(req.ID, -32603, "internal error while appending input: secret text of the owner")
		}
	})
	in := ports.TurnInput{ClientMessageID: "c1", Text: "secret text of the owner"}
	if _, err := srv.SteerTurn(t.Context(), "th-1", "ended", in); !errors.Is(err, ports.ErrNoActiveTurn) {
		t.Fatalf("ended turn: %v", err)
	}
	if _, err := srv.SteerTurn(t.Context(), "th-1", "other", in); !errors.Is(err, ports.ErrNoActiveTurn) {
		t.Fatalf("other turn: %v", err)
	}
	if _, err := srv.SteerTurn(t.Context(), "th-1", "nothread", in); !errors.Is(err, ports.ErrThreadNotFound) {
		t.Fatalf("unknown thread: %v", err)
	}
	_, err := srv.SteerTurn(t.Context(), "th-1", "x", in)
	if err == nil || errors.Is(err, ports.ErrNoActiveTurn) || errors.Is(err, ports.ErrThreadNotFound) {
		t.Fatalf("an internal failure must stay unknown: %v", err)
	}
	if strings.Contains(err.Error(), "secret") {
		t.Fatalf("the server's text reached the error: %v", err)
	}
}

// TestOnlyTheUnknownThreadMeansThatNoTurnBegan: the server's refusal of turn/start for a thread it does not have is ErrThreadNotFound, and any
// other failure stays unknown, since the turn may have begun (IMPL-129).
func TestOnlyTheUnknownThreadMeansThatNoTurnBegan(t *testing.T) {
	_, srv := launchFake(t, func(f *fakeSession, req wireLine) {
		if req.Method != "turn/start" {
			return
		}
		if paramOf(req, "threadId") == "gone" {
			f.fail(req.ID, -32600, "thread not found: gone")
			return
		}
		f.fail(req.ID, -32603, "turn failed after it began: thread not found: th-1")
	})
	in := ports.TurnInput{ClientMessageID: "c1", Text: "text"}
	if _, err := srv.StartTurn(t.Context(), "gone", in); !errors.Is(err, ports.ErrThreadNotFound) {
		t.Fatalf("unknown thread: %v", err)
	}
	if _, err := srv.StartTurn(t.Context(), "th-1", in); err == nil || errors.Is(err, ports.ErrThreadNotFound) {
		t.Fatalf("an internal failure must stay unknown: %v", err)
	}
}

// TestAHistoryWithoutAResultIsAnError: a turns listing answered with a null result is never read as an empty history (IMPL-083 F03).
func TestAHistoryWithoutAResultIsAnError(t *testing.T) {
	_, srv := launchFake(t, func(f *fakeSession, req wireLine) {
		if req.Method == "thread/turns/list" {
			f.respond(req.ID, nil)
		}
	})
	if msgs, err := srv.UserMessages(t.Context(), "th-1"); err == nil {
		t.Fatalf("null history read as %v", msgs)
	}
}

// TestAHistoryPageWithoutItsListIsAnError: {} or {"data":null} is not an empty history (IMPL-083 review F03, round 2).
func TestAHistoryPageWithoutItsListIsAnError(t *testing.T) {
	for _, body := range []any{map[string]any{}, map[string]any{"data": nil}} {
		_, srv := launchFake(t, func(f *fakeSession, req wireLine) {
			if req.Method == "thread/turns/list" {
				f.respond(req.ID, body)
			}
		})
		if msgs, err := srv.UserMessages(t.Context(), "th-1"); err == nil {
			t.Fatalf("%v read as history %v", body, msgs)
		}
	}
	_, srv := launchFake(t, func(f *fakeSession, req wireLine) {
		if req.Method == "thread/turns/list" {
			f.respond(req.ID, map[string]any{"data": []any{}})
		}
	})
	if msgs, err := srv.UserMessages(t.Context(), "th-1"); err != nil || len(msgs) != 0 {
		t.Fatalf("an empty list = %v, %v", msgs, err)
	}
}
