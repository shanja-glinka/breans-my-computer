package workruntime

import (
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestTheContinuationOfATurnIsRecordedWithItsResult (IMPL-072 A1, T01): the report of a run of a task session says how the turn began, and the attempt
// keeps it before its result, in the same step; a report without it changes nothing of the kind.
func TestTheContinuationOfATurnIsRecordedWithItsResult(t *testing.T) {
	r, exec := cooperatorRig(t)
	st := r.st.states[testWorkID]
	st.Work.TaskSession = true
	for i := range st.Attempts {
		if st.Attempts[i].ExecutionRequestID == exec {
			st.Attempts[i].Snapshot.SessionKey = "ts-1"
		}
	}
	seen := ""
	inner := func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		for _, a := range s.Attempts {
			if a.ExecutionRequestID == exec {
				seen = a.Continuation
			}
		}
		return s, nil, nil, nil
	}
	rep := workstate.ExecutionReport{ExecutionRequestID: exec, Status: workstate.ExecutionSucceeded, Continuation: work.ContinuationResumed}
	next, evs, _, err := withContinuation("ref-cont", rep, inner)(st)
	if err != nil || seen != work.ContinuationResumed || len(evs) != 1 || evs[0].Kind != work.EventContinuationNoted {
		t.Fatalf("the continuation is not recorded before the result: %q, %v, %v", seen, evs, err)
	}
	for _, a := range next.Attempts {
		if a.ExecutionRequestID == exec && a.Continuation != work.ContinuationResumed {
			t.Fatalf("the attempt keeps %q", a.Continuation)
		}
	}
	rep.Continuation = ""
	if _, evs, _, _ := withContinuation("ref-none", rep, inner)(st); len(evs) != 0 {
		t.Fatalf("a report without a continuation journaled %v", evs)
	}
}
