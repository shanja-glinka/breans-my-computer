package hostworker

import (
	"context"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
)

// recoverProtected settles possibly delivered protected inputs from read-only history. The queue stays
// open after the outcome is durable even if its report has not reached Orchestrator yet.
func (l *AssistantLoops) recoverProtected(ctx context.Context, s *loopSession) bool {
	s.mu.Lock()
	if s.st.ActiveTurn != "" {
		s.mu.Unlock()
		return false
	}
	var checked []*loopInput
	var historyParent string
	var needHistory bool
	for _, in := range s.st.Inputs {
		if in.Check && !loopTerminal(in.Status) {
			checked = append(checked, in)
			if zeroWriteReason(in) == "" {
				historyParent = in.Args.Trace
				needHistory = true
			}
		}
	}
	thread, executor := s.st.ThreadID, s.st.Executor
	s.mu.Unlock()
	if len(checked) == 0 {
		return false
	}
	var messages map[string]orchestration.ThreadUserMessage
	if needHistory {
		messages = l.readProtectedHistory(loopTrace(ctx, historyParent), s, executor, thread)
	}
	s.mu.Lock()
	old := make([]loopInput, len(checked))
	oldSeq, oldDigest, oldDropped := s.st.LastSeq, s.st.Digest, s.st.Dropped
	for i, in := range checked {
		old[i] = *in
		in.Check = false
		in.Status, in.Reason = loopv1.StatusOutcomeUnknown, "turn_lost"
		if reason := zeroWriteReason(in); reason != "" {
			in.Status, in.Reason = loopv1.StatusUndelivered, reason
		} else if m, ok := messages[in.Args.Input.CommandID]; ok {
			in.ThreadID, in.TurnID = thread, m.TurnID
			if m.TurnStatus == "completed" {
				in.Status, in.Reason = loopv1.StatusDone, ""
			}
		}
		s.st.LastSeq = max(s.st.LastSeq, in.Args.Input.Seq)
	}
	// Force fresh bootstrap for the next current input while keeping the old thread identity on its outcome.
	l.retireThread(s)
	s.st.ThreadID, s.st.Digest = "", ""
	if err := l.save(s); err != nil {
		for i, in := range checked {
			*in = old[i]
		}
		s.st.ThreadID, s.st.Digest, s.st.LastSeq, s.st.Dropped = thread, oldDigest, oldSeq, oldDropped
		s.mu.Unlock()
		return true
	}
	s.mu.Unlock()
	l.clearLoopAttachments(s)
	return false
}

// zeroWriteReason distinguishes a durable zero-byte refusal from an incomplete or possibly delivered write.
// Caller holds the session lock.
func zeroWriteReason(in *loopInput) string {
	if len(in.Writes) == 0 {
		return ""
	}
	reason := "write_not_written"
	for _, w := range in.Writes {
		if w.Request.Outcome != loopv1.WriteNotWritten {
			return ""
		}
		if w.Reason != "" {
			reason = w.Reason
		}
	}
	return reason
}

func (l *AssistantLoops) readProtectedHistory(ctx context.Context, s *loopSession, executor, thread string) map[string]orchestration.ThreadUserMessage {
	if thread == "" {
		return nil
	}
	read, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	s.mu.Lock()
	hands := s.st.Hands
	s.mu.Unlock()
	server, err := l.serverForLogin(read, s, executor, true, &loopSetup{})
	if err != nil {
		return nil
	}
	defer func() {
		l.mu.Lock()
		unused := server.endUse()
		l.mu.Unlock()
		l.closeUnused(s, unused)
	}()
	history, ok := server.srv.(interface {
		ReadInputHistory(context.Context, string, string) ([]orchestration.ThreadUserMessage, error)
	})
	if !ok {
		return nil
	}
	messages, err := history.ReadInputHistory(read, thread, l.handsDir(s.key, hands))
	if err != nil {
		return nil
	}
	out := make(map[string]orchestration.ThreadUserMessage, len(messages))
	for _, m := range messages {
		out[m.ClientMessageID] = m
	}
	return out
}
