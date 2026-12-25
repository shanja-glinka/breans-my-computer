package workruntime

import (
	"context"
	"reflect"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

type policyRefusalRegistrar struct {
	code string
}

func (r *policyRefusalRegistrar) Register(context.Context, work.Work) error {
	return &workstate.PolicyRegistrationRefusedError{Reason: r.code}
}

type policyRefusalStore struct {
	*memStore
	workID, revision, code string
}

func (s *policyRefusalStore) RefusePolicyRegistration(_ context.Context, workID, revision, code string) error {
	s.workID, s.revision, s.code = workID, revision, code
	return nil
}

func TestDeliverRecordsPolicyRefusalWithoutFailingOpenAttempt(t *testing.T) {
	ctx := context.Background()
	r := newRig()
	r.register(t)
	r.send(t, "accept", "item-1", "alice", "write a summary")
	r.schedule(t)
	if res, err := r.deliver.Execute(ctx); err != nil || len(res.Failed) != 0 {
		t.Fatalf("start attempt: failed=%+v err=%v", res.Failed, err)
	}
	open := r.st.states[testWorkID]
	if len(open.Attempts) == 0 {
		t.Fatal("test setup did not create an open attempt")
	}

	policyWork := open.Work
	policyWork.ConfigRevision = "policy-120"
	if _, err := r.reg.Execute(ctx, RegisterWorkRequest{CommandID: "policy-command", Origin: threadcore.OriginHuman, Work: policyWork, Reconfigure: true}); err != nil {
		t.Fatal(err)
	}
	expectedAfterPolicy := r.st.states[testWorkID]
	store := &policyRefusalStore{memStore: r.st}
	deliver := NewDeliver(store, r.box, &policyRefusalRegistrar{code: "policy_digest_mismatch"}, r.exec, r.results)
	result, err := deliver.Execute(ctx)
	if err != nil || len(result.Failed) != 0 || result.Acked != 1 {
		t.Fatalf("policy refusal delivery: result=%+v err=%v", result, err)
	}
	if store.workID != testWorkID || store.revision != "policy-120" || store.code != "policy_digest_mismatch" {
		t.Fatalf("durable refusal recorded as %q/%q/%q", store.workID, store.revision, store.code)
	}
	if len(r.box.pending) != 0 {
		t.Fatalf("terminal refusal left the registration queued: %+v", r.box.pending)
	}
	if !reflect.DeepEqual(r.st.states[testWorkID], expectedAfterPolicy) {
		t.Fatal("terminal policy refusal failed or rewrote an already open attempt")
	}
	if !reflect.DeepEqual(r.st.states[testWorkID].Attempts, open.Attempts) {
		t.Fatal("terminal policy refusal changed an already open attempt")
	}
}

type confirmedPolicyRegistrar struct {
	registered []work.Work
}

func (r *confirmedPolicyRegistrar) Register(_ context.Context, w work.Work) error {
	r.registered = append(r.registered, w)
	return nil
}

func TestPushEventsReregistersConfirmedOpaquePolicyThroughOrdinaryRegistrar(t *testing.T) {
	r := newRig()
	r.register(t)
	current := r.st.states[testWorkID]
	current.Work.ConfigRevision = "policy-120"
	current.Work.Limits.CooperatorTurnsPerHour = 120
	r.st.states[testWorkID] = current
	journal := &fakeJournal{events: eventsWithPayload(1, 0), receipts: r.st}
	projector := &fakeProjector{replies: []pushReply{{err: workstate.ErrBindingMismatch}}}
	registrar := &confirmedPolicyRegistrar{}
	outcome, err := NewPushEvents(r.st, journal, registrar, projector).Execute(context.Background(), testWorkID)
	if err != nil || outcome.Remote != nil || outcome.Blocked || len(registrar.registered) != 1 || !reflect.DeepEqual(registrar.registered[0], current.Work) {
		t.Fatalf("ordinary opaque-policy re-registration: outcome=%+v registrations=%+v err=%v", outcome, registrar.registered, err)
	}
	if !reflect.DeepEqual(r.st.states[testWorkID], current) {
		t.Fatal("push recovery changed the confirmed policy state")
	}
}
