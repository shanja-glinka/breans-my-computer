package hostworker

import (
	"context"
	"errors"
	"slices"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
)

const handsOwnerStop = "owner_stop"

// stopConversationHands stops every tracked server that could act for the conversation.
func (l *AssistantLoops) stopConversationHands(ctx context.Context, conversation, reason string) error {
	var errs []error
	for _, s := range l.sessionSnapshot() {
		s.mu.Lock()
		match := s.st.ConversationID == conversation
		s.mu.Unlock()
		if match {
			errs = append(errs, l.stopHands(ctx, s, reason))
		}
	}
	return errors.Join(errs...)
}

// stopHands closes approval before interrupting the turn and requires proof of tree shutdown.
func (l *AssistantLoops) stopHands(ctx context.Context, s *loopSession, reason string) error {
	s.mu.Lock()
	if !s.st.Hands && len(s.handsServers) == 0 && !s.handsStopping && s.variableCall == nil && s.st.VariableBoot == "" {
		s.variableParents = nil
		s.mu.Unlock()
		return nil
	}
	markHandsStop(s, reason)
	epoch := s.handsEpoch
	variable := s.variableCall
	saveErr := l.save(s)
	s.mu.Unlock()

	if variable != nil {
		select {
		case <-variable.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	s.handsStopMu.Lock()
	defer s.handsStopMu.Unlock()
	s.handsLaunchMu.Lock()
	defer s.handsLaunchMu.Unlock()
	s.mu.Lock()
	if !s.handsStopping || s.handsEpoch != epoch {
		s.mu.Unlock()
		return nil
	}
	current := s.server
	unconfirmed := s.st.VariableBoot != ""
	thread, turn := s.st.ThreadID, s.st.ActiveTurn
	servers := slices.Clone(s.handsServers)
	s.mu.Unlock()

	if current != nil && current.hands && turn != "" {
		wait, cancel := context.WithTimeout(ctx, 3*time.Second)
		_ = current.srv.InterruptTurn(wait, thread, turn)
		waitHandsEnd(wait, s, turn)
		cancel()
	}
	var errs []error
	if unconfirmed {
		errs = append(errs, errors.New("registry command shutdown is not confirmed"))
	}
	for _, srv := range servers {
		errs = append(errs, l.closeHandsServer(ctx, s, srv))
	}
	if err := errors.Join(append(errs, saveErr)...); err != nil {
		return err
	}

	s.mu.Lock()
	if s.st.HandsStop != "" && s.st.ActiveTurn != "" {
		// The provider may omit its end event when the process tree is closed.
		s.events = append(s.events, loopEvent{
			Kind: ports.AgentTurnCompleted, ThreadID: s.st.ThreadID, TurnID: s.st.ActiveTurn, Status: "interrupted",
		})
	}
	s.handsStopping = false
	s.mu.Unlock()
	s.poke()
	return nil
}

// markHandsStop closes the call gate under the session lock.
func markHandsStop(s *loopSession, reason string) {
	if s.variableCall != nil {
		s.variableCall.cancel()
	}
	s.variableParents = nil
	s.st.VariableQuestion, s.st.VariableDigest = "", ""
	if !s.handsStopping {
		s.handsStopping, s.handsStopReason = true, reason
		s.handsEpoch++
	}
	s.st.HandsWord, s.st.HandsOpen = "", false
	if s.st.Hands && s.st.ActiveTurn != "" && s.handsEnding != s.st.ActiveTurn && s.st.HandsStop == "" {
		s.st.HandsStop = s.handsStopReason
	}
}

// breakHandsGate disables the failed binary and requests shutdown of its sessions.
func (l *AssistantLoops) breakHandsGate(source *loopServer) {
	if l.cfg.HandsLost != nil {
		l.cfg.HandsLost(source.executor, source.binaryDigest)
	}
	for _, s := range l.sessionSnapshot() {
		s.mu.Lock()
		match := slices.ContainsFunc(s.handsServers, func(srv *loopServer) bool {
			return srv.executor == source.executor && srv.binaryDigest == source.binaryDigest
		})
		if match {
			markHandsStop(s, loopv1.HandsGateLost)
			_ = l.save(s)
		}
		s.mu.Unlock()
		if match {
			s.poke()
		}
	}
}

// waitHandsEnd observes an end even when stopHands is called by the session's event loop.
func waitHandsEnd(ctx context.Context, s *loopSession, turn string) {
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		s.mu.Lock()
		ended := s.st.ActiveTurn != turn || slices.ContainsFunc(s.events, func(ev loopEvent) bool {
			return ev.gone == s.server && ev.gone != nil ||
				ev.Kind == ports.AgentTurnCompleted && ev.TurnID == turn
		})
		s.mu.Unlock()
		if ended {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// closeHandsServer keeps the server tracked until native descendants are proven gone.
func (l *AssistantLoops) closeHandsServer(ctx context.Context, s *loopSession, srv *loopServer) error {
	srv.handsProofMu.Lock()
	defer srv.handsProofMu.Unlock()
	if srv.handsProven {
		return nil
	}
	stop, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	tree, ok := srv.srv.(interface {
		EndTree(context.Context, time.Duration) error
	})
	if !ok {
		return errors.New("assistant server cannot prove native process shutdown")
	}
	if err := tree.EndTree(stop, 5*time.Second); err != nil {
		return err
	}
	srv.handsProven = true
	// The process proof is independent of the adapter's own resource cleanup.
	_ = srv.srv.Close()
	s.mu.Lock()
	s.handsServers = slices.DeleteFunc(s.handsServers, func(held *loopServer) bool { return held == srv })
	s.mu.Unlock()
	l.mu.Lock()
	if l.servers[srv.key] == srv {
		delete(l.servers, srv.key)
	}
	l.launched = slices.DeleteFunc(l.launched, func(held *loopServer) bool { return held == srv })
	l.mu.Unlock()
	return nil
}

// updateHands waits for running hands before the ceiling and proves their shutdown after it.
func (l *AssistantLoops) updateHands(ctx context.Context, expired bool) bool {
	ready := true
	for _, session := range l.sessionSnapshot() {
		session.mu.Lock()
		live := session.st.Hands && session.st.ActiveTurn != ""
		busy := live || session.handsStopping
		servers := len(session.handsServers) > 0
		session.handsUpdate = live
		session.mu.Unlock()
		if expired && (busy || servers) {
			ready = l.stopHands(ctx, session, loopv1.HandsProgramUpdated) == nil && ready
		} else if busy {
			ready = false
		}
	}
	return ready
}

// clearHandsUpdate returns the turn deadline to its ordinary reason if the update request vanished.
func (l *AssistantLoops) clearHandsUpdate() {
	for _, session := range l.sessionSnapshot() {
		session.mu.Lock()
		session.handsUpdate = false
		session.mu.Unlock()
	}
}
