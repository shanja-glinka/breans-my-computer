package workruntime

import (
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// sessionRig is a cooperator turn of the schema coop4 in a work with sessions of tasks, whose item has the session ts-1.
func sessionRig(t *testing.T) (r *rig, exec, itemID string) { //nolint:nonamedreturns // three results of different meaning
	t.Helper()
	r, exec = handoffRig(t, work.SchemaKindCoop4)
	st := r.st.states[testWorkID]
	st.Work.TaskSession = true
	for i := range st.Attempts {
		if st.Attempts[i].ExecutionRequestID == exec {
			st.Attempts[i].Snapshot.SessionKey = "ts-1"
			itemID = st.Attempts[i].ItemID
		}
	}
	r.st.states[testWorkID] = st
	return r, exec, itemID
}

// TestTheCooperatorDecidesAboutTheMemoryOfATask (IMPL-072 A2, D-148 items 1 and 3): renew_session and session_policy are actions of coop4 only; each
// ends the turn of the cooperator as a continue, renew_session marks the task for a new session and session_policy keeps the policy of the work.
func TestTheCooperatorDecidesAboutTheMemoryOfATask(t *testing.T) {
	for _, kind := range []string{work.SchemaKindCoop3, work.SchemaKindV3} {
		if err := allowedBySchema(kind, workbridgev1.Action{Action: workbridgev1.ActionRenewSession, ItemID: "x"}); err == nil {
			t.Errorf("schema %q takes renew_session", kind)
		}
	}
	h := &workbridgev1.ActionHandoff{Done: "Read the signal.", Next: "Assign the rest."}
	r, exec, itemID := sessionRig(t)
	if _, err := r.report(t, exec, action(t, workbridgev1.Action{Action: workbridgev1.ActionRenewSession, ItemID: itemID, Handoff: h})); err != nil {
		t.Fatal(err)
	}
	if att := r.attemptOf(t, exec); att.Outcome != work.OutcomeContinued {
		t.Fatalf("renew_session ended %q (%q %q)", att.Outcome, att.FailureReason, att.RefusalCode)
	}
	if it, ok := r.st.states[testWorkID].Item(itemID); !ok || !it.RenewSession {
		t.Fatalf("the task is not marked: %+v", it)
	}

	r2, exec2, _ := sessionRig(t)
	if _, err := r2.report(t, exec2, action(t, workbridgev1.Action{Action: workbridgev1.ActionSessionPolicy, OnLimit: workbridgev1.OnLimitRenew, Handoff: h})); err != nil {
		t.Fatal(err)
	}
	if p := r2.st.states[testWorkID].Work.SessionPolicy; p != work.SessionOnLimitRenew {
		t.Fatalf("policy %q", p)
	}
	r3, exec3, _ := sessionRig(t)
	if _, err := r3.report(t, exec3, action(t, workbridgev1.Action{Action: workbridgev1.ActionSessionPolicy, OnLimit: "forget", Handoff: h})); err != nil {
		t.Fatal(err)
	}
	if att := r3.attemptOf(t, exec3); att.Outcome != work.OutcomeFailed || r3.st.states[testWorkID].Work.SessionPolicy != "" {
		t.Fatalf("a policy that is none ended %q", att.Outcome)
	}
}

// TestTheMeasuredContextIsRecordedWithTheResult (finding 3): the size of the context the CLI measured reaches the attempt in the step of its result.
func TestTheMeasuredContextIsRecordedWithTheResult(t *testing.T) {
	_, exec, _ := sessionRig(t)
	r, _, _ := sessionRig(t)
	st := r.st.states[testWorkID]
	seen, output := int64(0), int64(0)
	inner := func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		for _, a := range s.Attempts {
			if a.ExecutionRequestID == exec {
				seen, output = a.ContextTokens, a.OutputTokens
			}
		}
		return s, nil, nil, nil
	}
	// The output tokens of the turn go with the measurement (owner's finding P2 of 16 November).
	rep := workstate.ExecutionReport{ExecutionRequestID: exec, Status: workstate.ExecutionSucceeded, ContextTokens: 5_000, OutputTokens: 700}
	_, evs, _, err := withContinuation("ref-usage", rep, inner)(st)
	if err != nil || seen != 5_000 || output != 700 || len(evs) != 1 || evs[0].Kind != work.EventSessionUsageNoted {
		t.Fatalf("the measured context: %d and %d, %v, %v", seen, output, evs, err)
	}
}
