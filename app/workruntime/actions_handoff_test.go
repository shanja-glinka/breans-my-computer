package workruntime

import (
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// handoffRig is a cooperator rig whose attempt was frozen with the schema kind in a work whose Core announced the journal and the handoff (IMPL-072).
func handoffRig(t *testing.T, kind string) (r *rig, exec string) { //nolint:nonamedreturns // two results of different meaning
	t.Helper()
	r, exec = journalRig(t, kind)
	st := r.st.states[testWorkID]
	st.Work.Handoff = true
	r.st.states[testWorkID] = st
	return r, exec
}

// TestTheHandoffIsOnlyInV3AndCoop4 (IMPL-072, D-148): a schema before the handoff refuses an action that carries one; v3 and coop4 take it, require it
// with continue and wait, and keep every action of the schema they extend.
func TestTheHandoffIsOnlyInV3AndCoop4(t *testing.T) {
	h := &workbridgev1.ActionHandoff{Done: "d", Next: "n"}
	for _, kind := range []string{"", work.SchemaKindV1, work.SchemaKindV2, work.SchemaKindCoop1, work.SchemaKindCoop2, work.SchemaKindCoop3, work.SchemaKindAmbient1} {
		if err := allowedBySchema(kind, workbridgev1.Action{Action: workbridgev1.ActionSubmit, Text: "x", Handoff: h}); err == nil {
			t.Errorf("schema %q takes a handoff", kind)
		}
	}
	for _, kind := range []string{work.SchemaKindV3, work.SchemaKindCoop4} {
		for _, name := range []string{workbridgev1.ActionContinue, workbridgev1.ActionWait} {
			if err := allowedBySchema(kind, workbridgev1.Action{Action: name}); work.RefusalCode(err) != work.CodeHandoffInvalid {
				t.Errorf("%s takes %s without a handoff: %v", kind, name, err)
			}
			if err := allowedBySchema(kind, workbridgev1.Action{Action: name, Handoff: h}); err != nil {
				t.Errorf("%s refuses %s with a handoff: %v", kind, name, err)
			}
		}
		if err := allowedBySchema(kind, workbridgev1.Action{Action: workbridgev1.ActionSubmit, Text: "x"}); err != nil {
			t.Errorf("%s requires a handoff with submit: %v", kind, err)
		}
	}
	// v3 extends v2 by the handoff alone; coop4 extends coop3 by the handoff, the exchange with another work (IMPL-072 A8) and the decisions about the
	// memory of a task, renew_session and session_policy (A2), the life of an exchange, and the two part-control actions gated by the engineering contract.
	for base, ext := range map[string]string{work.SchemaKindV2: work.SchemaKindV3, work.SchemaKindCoop3: work.SchemaKindCoop4} {
		b, _ := schemaRulesFor(base)
		e, ok := schemaRulesFor(ext)
		added := 0
		if ext == work.SchemaKindCoop4 {
			added = 8
			for _, name := range []string{workbridgev1.ActionMessageWork, workbridgev1.ActionAcceptExchange, workbridgev1.ActionAcceptExchangeResult, workbridgev1.ActionRefuseExchange, workbridgev1.ActionRenewSession, workbridgev1.ActionSessionPolicy, workbridgev1.ActionStopPart, workbridgev1.ActionReturnPart} {
				if !e.actions[name] {
					t.Errorf("coop4 lacks %s", name)
				}
			}
		}
		if !ok || !e.handoff || b.handoff || len(e.actions) != len(b.actions)+added || e.messages != b.messages {
			t.Errorf("%s does not extend %s as it should", ext, base)
		}
	}
}

// TestACoop4ContinueKeepsItsHandoff (IMPL-072 A4 step 5): the handoff and the continue are one transition; the attempt ends continued with the handoff
// kept, and a continue without one ends the turn as an invalid output with the code of the handoff, so the next turn is told why.
func TestACoop4ContinueKeepsItsHandoff(t *testing.T) {
	r, exec := handoffRig(t, work.SchemaKindCoop4)
	a := workbridgev1.Action{Action: workbridgev1.ActionContinue, Handoff: &workbridgev1.ActionHandoff{Done: "Read the plan.", Next: "Assign the parser.", Sources: []string{"item p1"}}}
	if _, err := r.report(t, exec, action(t, a)); err != nil {
		t.Fatal(err)
	}
	att := r.attemptOf(t, exec)
	if att.Outcome != work.OutcomeContinued || att.Handoff == nil || att.Handoff.Done != "Read the plan." || att.Handoff.AtMs == 0 {
		t.Fatalf("the turn ended %q with handoff %+v (%q %q)", att.Outcome, att.Handoff, att.FailureReason, att.RefusalCode)
	}

	r2, exec2 := handoffRig(t, work.SchemaKindCoop4)
	if _, err := r2.report(t, exec2, action(t, workbridgev1.Action{Action: workbridgev1.ActionContinue})); err != nil {
		t.Fatal(err)
	}
	if att := r2.attemptOf(t, exec2); att.Outcome != work.OutcomeFailed || att.RefusalCode != work.CodeHandoffInvalid || att.Handoff != nil {
		t.Fatalf("a continue without a handoff ended %q, code %q", att.Outcome, att.RefusalCode)
	}
}

// TestParseActionChecksTheHandoff: the wire bounds of the handoff, and the normal form keeps it with every kind.
func TestParseActionChecksTheHandoff(t *testing.T) {
	long := string(make([]byte, work.MaxHandoffFieldBytes+1))
	for name, h := range map[string]workbridgev1.ActionHandoff{
		"a text too long":  {Done: long, Next: "n"},
		"a NUL":            {Done: "a\x00", Next: "n"},
		"too many sources": {Done: "d", Next: "n", Sources: make([]string, work.MaxHandoffSources+1)},
	} {
		if _, err := parseAction(action(t, workbridgev1.Action{Action: workbridgev1.ActionContinue, Handoff: &h})); err == nil {
			t.Errorf("%s is a valid handoff", name)
		}
	}
	got, err := parseAction(action(t, workbridgev1.Action{Action: workbridgev1.ActionStatus, Text: "s", BasisSeq: 1, Handoff: &workbridgev1.ActionHandoff{Done: "d", Next: "n"}}))
	if err != nil || got.Handoff == nil || got.Handoff.Done != "d" {
		t.Fatalf("a status with a handoff normalized to %+v, %v", got, err)
	}
}
