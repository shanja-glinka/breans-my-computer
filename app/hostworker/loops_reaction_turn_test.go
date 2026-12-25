package hostworker

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
)

// groupReaction is a reaction input that froze the provider turn turn (IMPL-083 phase 5 M03).
func groupReaction(session, id string, seq int64, turn string) loopv1.InputArgs {
	args := loopArgs(session, id, seq, "d1")
	args.Input.Kind, args.Input.SteerTurnID = loopv1.KindReaction, turn
	return args
}

// startTurns counts the turns the server was asked to start.
func startTurns(srv *fakeAgentServer) int {
	n := 0
	for _, c := range srv.history() {
		if strings.HasPrefix(c, "start_turn:") {
			n++
		}
	}
	return n
}

// TestGroupReactionSteersOnlyItsFrozenTurn (IMPL-083 phase 5 M03): a group reaction joins the turn it froze by steer, and a reaction that froze
// another turn ends undelivered as turn_ended without a steer or a turn of its own.
func TestGroupReactionSteersOnlyItsFrozenTurn(t *testing.T) {
	f := newLoopFixture(t, "", 0, nil)
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	eventually(t, "delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	srv := f.launcher.last()
	f.send(t, groupReaction("s1", "c2", 2, "turn-1"))
	eventually(t, "steered", func() bool { return f.status("c2") == loopv1.StatusSteered })
	f.send(t, groupReaction("s1", "c3", 3, "turn-9"))
	eventually(t, "turn ended", func() bool { return f.status("c3") == loopv1.StatusUndelivered })
	if r := f.reports.last("c3"); r.Reason != loopv1.UndeliveredTurnEnded {
		t.Fatalf("the reaction of another turn ended as %+v", r)
	}
	if slices.Contains(srv.history(), "steer:c3") || startTurns(srv) != 1 {
		t.Fatalf("the reaction of another turn reached the server: %v", srv.history())
	}
}

// TestGroupReactionSteersOnlyInItsFrozenThread (IMPL-083 phase 5 R2-M-06): the same turn id in another thread is not the frozen turn, so the
// reaction ends undelivered as turn_ended; in its own thread it steers.
func TestGroupReactionSteersOnlyInItsFrozenThread(t *testing.T) {
	f := newLoopFixture(t, "", 0, nil)
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	eventually(t, "delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	srv := f.launcher.last()
	other := groupReaction("s1", "c2", 2, "turn-1")
	other.Input.SteerThreadID = "thread-other"
	f.send(t, other)
	eventually(t, "turn ended", func() bool { return f.status("c2") == loopv1.StatusUndelivered })
	if r := f.reports.last("c2"); r.Reason != loopv1.UndeliveredTurnEnded || slices.Contains(srv.history(), "steer:c2") {
		t.Fatalf("a reaction of another thread: %+v, history %v", r, srv.history())
	}
	own := groupReaction("s1", "c3", 3, "turn-1")
	own.Input.SteerThreadID = "thread-1"
	f.send(t, own)
	eventually(t, "steered", func() bool { return f.status("c3") == loopv1.StatusSteered })
}

// TestGroupReactionWithoutItsTurnStartsNone (IMPL-083 phase 5 M03): a group reaction whose frozen turn is not running, or ends before the
// steer, ends undelivered as turn_ended and never starts a turn.
func TestGroupReactionWithoutItsTurnStartsNone(t *testing.T) {
	t.Run("no turn", func(t *testing.T) {
		f := newLoopFixture(t, "", 0, nil)
		f.send(t, groupReaction("s1", "c1", 1, "turn-1"))
		eventually(t, "turn ended", func() bool { return f.status("c1") == loopv1.StatusUndelivered })
		if r := f.reports.last("c1"); r.Reason != loopv1.UndeliveredTurnEnded {
			t.Fatalf("result %+v", r)
		}
		if srv := f.launcher.last(); srv != nil && startTurns(srv) != 0 {
			t.Fatalf("a reaction started a turn: %v", srv.history())
		}
	})
	t.Run("ended before the steer", func(t *testing.T) {
		f := newLoopFixture(t, "", 0, nil)
		f.send(t, loopArgs("s1", "c1", 1, "d1"))
		eventually(t, "delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
		srv := f.launcher.last()
		srv.mu.Lock()
		srv.steerErr = ports.ErrNoActiveTurn
		srv.mu.Unlock()
		f.send(t, groupReaction("s1", "c2", 2, "turn-1"))
		eventually(t, "turn ended", func() bool { return f.status("c2") == loopv1.StatusUndelivered })
		srv.finish("thread-1", "")
		eventually(t, "c1 done", func() bool { return f.status("c1") == loopv1.StatusDone })
		if r := f.reports.last("c2"); r.Reason != loopv1.UndeliveredTurnEnded || startTurns(srv) != 1 {
			t.Fatalf("result %+v, history %v", r, srv.history())
		}
	})
}

// TestGroupReactionSteersOnlyTheFirstInputItFroze (IMPL-083 phase 5 R4-M-05): a group reaction steers its frozen turn only while that turn began
// with the input the reaction froze; a turn that began with another input ends the reaction undelivered as turn_ended, and the same input steers.
func TestGroupReactionSteersOnlyTheFirstInputItFroze(t *testing.T) {
	f := newLoopFixture(t, "", 0, nil)
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	eventually(t, "delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	srv := f.launcher.last()
	other := groupReaction("s1", "c2", 2, "turn-1")
	other.Input.SteerFirstOfTurn = "c9"
	f.send(t, other)
	eventually(t, "turn ended", func() bool { return f.status("c2") == loopv1.StatusUndelivered })
	if r := f.reports.last("c2"); r.Reason != loopv1.UndeliveredTurnEnded || slices.Contains(srv.history(), "steer:c2") {
		t.Fatalf("the reaction that froze another first input ended as %+v, history %v", r, srv.history())
	}
	same := groupReaction("s1", "c3", 3, "turn-1")
	same.Input.SteerFirstOfTurn = "c1"
	f.send(t, same)
	eventually(t, "steered", func() bool { return f.status("c3") == loopv1.StatusSteered })
	if startTurns(srv) != 1 {
		t.Fatalf("a steer started a turn: history %v", srv.history())
	}
}

// TestGroupReactionWithoutItsFirstInputIsRefused (FIN-MSG-08): a group reaction that names its turn and thread but not the input that began
// the turn is refused as invalid arguments before it reaches the server, with no steer and no turn of its own.
func TestGroupReactionWithoutItsFirstInputIsRefused(t *testing.T) {
	f := newLoopFixture(t, "", 0, nil)
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	eventually(t, "delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	srv := f.launcher.last()
	group := groupReaction("s1", "c2", 2, "turn-1")
	group.Manifest = profileManifest(group.Manifest.SystemPrompt, group.Manifest.Executor, loopv1.ToolProfileGroupText)
	group.Input.SteerThreadID = "thread-1"
	raw, err := json.Marshal(group)
	if err != nil {
		t.Fatal(err)
	}
	var refused []ports.HostCommandUpdate
	f.loops.Handle(context.Background(), ports.HostCommand{ID: "c2", Kind: loopv1.CommandInputTools, PrincipalID: "p", Args: raw},
		func(u ports.HostCommandUpdate) { refused = append(refused, u) })
	if len(refused) != 1 || refused[0].Reason != "invalid_args" || slices.Contains(srv.history(), "steer:c2") || startTurns(srv) != 1 {
		t.Fatalf("a group reaction with no first input: updates %+v, history %v", refused, srv.history())
	}
}

// TestAGroupBurstWaitsForARunningTurn (D-200 item 5): the idle turn of a group burst names no frozen turn; when another member's turn has
// started meanwhile it waits for that turn to end and then runs as a turn of its own, never steered into a turn of another right.
func TestAGroupBurstWaitsForARunningTurn(t *testing.T) {
	f := newLoopFixture(t, "", 0, nil)
	first := loopArgs("s1", "c1", 1, "d1")
	first.Manifest = profileManifest(first.Manifest.SystemPrompt, first.Manifest.Executor, loopv1.ToolProfileGroupText)
	f.send(t, first)
	eventually(t, "delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	srv := f.launcher.last()
	burst := loopArgs("s1", "c2", 2, "d1")
	burst.Manifest = first.Manifest
	burst.Input.Kind = loopv1.KindReaction
	f.send(t, burst)
	if f.status("c2") == loopv1.StatusSteered || slices.Contains(srv.history(), "steer:c2") {
		t.Fatalf("a burst joined another member's turn: %v", srv.history())
	}
	srv.finish("thread-1", "")
	eventually(t, "burst delivered", func() bool { return f.status("c2") == loopv1.StatusDelivered })
	if slices.Contains(srv.history(), "steer:c2") || startTurns(srv) != 2 {
		t.Fatalf("the burst did not run as a turn of its own: %v", srv.history())
	}
}
