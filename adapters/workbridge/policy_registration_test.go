package workbridge

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

type policyStates struct {
	fixedStates
	change        workstate.ServicePolicyChange
	confirmations int
	reject        bool
	pending       bool
	refusal       string
}

func (s *policyStates) PolicyRegistration(_ context.Context, _, revision string) (workstate.ServicePolicyRegistration, bool, error) {
	if revision != s.st.Work.ConfigRevision {
		return workstate.ServicePolicyRegistration{}, false, nil
	}
	registration := workstate.ServicePolicyRegistration{Revision: revision, Change: s.change, RefusalCode: s.refusal}
	if !s.pending {
		registration.Digest = "sha256:" + strings.Repeat("b", 64)
	}
	return registration, true, nil
}

func (s *policyStates) ConfirmPolicyRegistration(_ context.Context, _, _ string, a workstate.ServicePolicyAck) error {
	if s.reject {
		return errors.New("stale acknowledgement")
	}
	if !reflect.DeepEqual(a.ServicePolicyChange, s.change) {
		return errors.New("wrong acknowledgement")
	}
	s.confirmations++
	s.pending = false
	return nil
}

func TestBridgeRequiresExactDurablePolicyAcknowledgement(t *testing.T) {
	change := workstate.ServicePolicyChange{PreviousRevision: "old", PreviousPolicyDigest: "sha256:" + strings.Repeat("a", 64), CooperatorTurnsPerHour: 120}
	states := &policyStates{change: change, pending: true}
	states.st = testState("new")
	ack := &workbridgev1.ServicePolicyAck{ServicePolicyChange: workbridgev1.ServicePolicyChange(change), PolicyDigest: "sha256:" + strings.Repeat("b", 64)}
	var omit, wrong bool
	srv, _ := newFakeCore(t, func(w http.ResponseWriter, c call) {
		if c.body["policyChange"] == nil {
			t.Error("durable policy request missing from signed registration")
		}
		reply := *ack
		if wrong {
			reply.PreviousRevision = "other"
		}
		out := workbridgev1.RegisterResponse{Header: wire.V1(), WorkID: "work-1", ConfigRevision: "new", ServiceLimits: &workbridgev1.ServiceLimits{CooperatorTurnsPerHour: 120}, PolicyAck: &reply}
		if omit {
			out.PolicyAck = nil
		}
		machinehttp.WriteJSON(w, http.StatusOK, out)
	})
	bridge, err := New(machinehttp.NewClient(srv.URL, time.Second, headerSigner{}), testHost, states)
	if err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []string{"missing", "wrong", "stale", "valid", "replay"} {
		states.pending = true
		omit = scenario == "missing"
		wrong = scenario == "wrong"
		states.reject = scenario == "stale"
		err := bridge.Register(context.Background(), states.st.Work)
		valid := scenario == "valid" || scenario == "replay"
		if (err == nil) != valid {
			t.Fatalf("%s: %v", scenario, err)
		}
	}
	if states.confirmations != 2 {
		t.Fatalf("confirmed invalid ACK: %d confirmations", states.confirmations)
	}
}

func TestPolicyRefusalHasItsOwnTerminalType(t *testing.T) {
	change := workstate.ServicePolicyChange{PreviousRevision: "old", PreviousPolicyDigest: "sha256:" + strings.Repeat("a", 64), CooperatorTurnsPerHour: 120}
	states := &policyStates{change: change, pending: true}
	states.st = testState("new")
	srv, _ := newFakeCore(t, func(w http.ResponseWriter, _ call) {
		machinehttp.WriteError(w, wire.NewError(wire.CodeInvalidRequest, ""))
	})
	err := newBridge(t, srv, states).Register(context.Background(), states.st.Work)
	refused, ok := errors.AsType[*workstate.PolicyRegistrationRefusedError](err)
	if !ok || refused.Reason != string(wire.CodeInvalidRequest) {
		t.Fatalf("policy registration error %v, want terminal policy refusal %q", err, wire.CodeInvalidRequest)
	}
	if _, generic := errors.AsType[*workstate.RefusedError](err); generic {
		t.Fatal("a policy refusal entered the generic path that fails open attempts")
	}
}

func TestRebindOmitsConfirmedPolicyAndHoldsUnresolvedPolicy(t *testing.T) {
	change := workstate.ServicePolicyChange{PreviousRevision: "old", PreviousPolicyDigest: "sha256:" + strings.Repeat("a", 64), CooperatorTurnsPerHour: 120}
	states := &policyStates{change: change, pending: true}
	states.st = testState("new")
	srv, calls := newFakeCore(t, func(w http.ResponseWriter, _ call) {
		machinehttp.WriteJSON(w, http.StatusOK, workbridgev1.RegisterResponse{Header: wire.V1(), WorkID: "work-1", ConfigRevision: "new"})
	})
	bridge := newBridge(t, srv, states)
	if err := bridge.Rebind(context.Background(), states.st.Work); err == nil || len(calls.calls) != 0 {
		t.Fatalf("pending policy rebind: err=%v calls=%d, want a local hold before Core", err, len(calls.calls))
	}
	states.pending = false
	if err := bridge.Rebind(context.Background(), states.st.Work); err != nil {
		t.Fatalf("confirmed policy rebind: %v", err)
	}
	if len(calls.calls) != 1 || calls.calls[0].body["rebind"] != true || calls.calls[0].body["policyChange"] != nil {
		t.Fatalf("confirmed policy rebind body: %+v", calls.calls)
	}
	if err := bridge.Register(context.Background(), states.st.Work); err != nil {
		t.Fatalf("ordinary retry after durable ACK but lost outbox ACK: %v", err)
	}
	if len(calls.calls) != 2 || calls.calls[1].body["policyChange"] != nil || calls.calls[1].body["rebind"] == true {
		t.Fatalf("ordinary confirmed revision retry body: %+v", calls.calls)
	}
}

func TestDurablePolicyRefusalPreventsAnotherNetworkEffect(t *testing.T) {
	states := &policyStates{pending: true, refusal: "policy_digest_mismatch"}
	states.st = testState("refused-policy")
	srv, calls := newFakeCore(t, func(w http.ResponseWriter, _ call) {
		// Core eligibility has changed since the first refusal; a second POST could now succeed.
		machinehttp.WriteJSON(w, http.StatusOK, workbridgev1.RegisterResponse{Header: wire.V1(), WorkID: "work-1", ConfigRevision: "refused-policy"})
	})
	bridge := newBridge(t, srv, states)
	for range 2 {
		err := bridge.Register(context.Background(), states.st.Work)
		refusal, ok := errors.AsType[*workstate.PolicyRegistrationRefusedError](err)
		if !ok || refusal.Reason != states.refusal || len(calls.calls) != 0 {
			t.Fatalf("durable refusal retry: err=%v network calls=%d", err, len(calls.calls))
		}
	}
}
