package workruntime

import (
	"context"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestScheduleReportsQueuedOncePerPostedRequest: a schedule that posts an execute request reports queued once, with the work, the
// attempt and the execution request it names. A later schedule that posts nothing, because the attempt is still open, reports nothing.
func TestScheduleReportsQueuedOncePerPostedRequest(t *testing.T) {
	r := newRig()
	r.register(t)
	r.accept(t, "accept-1", "msg-1")
	var got []TurnStage
	r.sched.WithStage(func(_ context.Context, s TurnStage) { got = append(got, s) })

	r.schedule(t)
	if len(got) != 1 {
		t.Fatalf("the first schedule reported %d stages, want one queued", len(got))
	}
	pending := r.pending(t)
	if len(pending) != 1 || pending[0].Outgoing.Kind != work.OutgoingExecute {
		t.Fatalf("outbox after schedule: %+v, want one execute request", pending)
	}
	s := got[0]
	if s.Surface != "work" || s.Route != "work" || s.Stage != "queued" {
		t.Fatalf("stage %+v, want work/work/queued", s)
	}
	attempt := r.st.states[testWorkID].Attempts[0]
	if len(s.Attrs) != 3 || attrString(s, "work_id") != testWorkID || attrString(s, "attempt_id") != attempt.ID || attrString(s, "execution_request_id") != pending[0].Outgoing.ExecutionRequestID {
		t.Fatalf("queued attrs %+v name another work, attempt or request", s.Attrs)
	}

	r.schedule(t)
	if len(got) != 1 {
		t.Fatalf("a schedule that posts nothing reported again: %d stages", len(got))
	}
}

// attrString returns the value of the attribute key of the stage as text, or "" when the stage has no such attribute.
func attrString(s TurnStage, key string) string {
	for _, a := range s.Attrs {
		if a.Key == key {
			return a.Value.String()
		}
	}
	return ""
}
