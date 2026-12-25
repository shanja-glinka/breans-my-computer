package workbridge

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
)

// TestRegisterHandsTheFrozenLimitsToTheSinkBeforeTheCapabilities (10E-0, K120): the limits the answer carries reach the
// sink for each confirmed registration, before the capabilities sink, and never when the answer has none; a failing sink
// leaves the registration unconfirmed.
func TestRegisterHandsTheFrozenLimitsToTheSinkBeforeTheCapabilities(t *testing.T) {
	var limits *workbridgev1.ServiceLimits
	srv, _ := newFakeCore(t, func(w http.ResponseWriter, _ call) {
		machinehttp.WriteJSON(w, http.StatusOK, workbridgev1.RegisterResponse{
			Header: wire.V1(), WorkID: "work-1", ConfigRevision: "7", CoreCapabilities: []string{workbridgev1.CapabilityWorkCoop}, ServiceLimits: limits,
		})
	})
	var order []string
	var got []workbridgev1.ServiceLimits
	var sinkErr error
	b, err := New(machinehttp.NewClient(srv.URL, 2*time.Second, headerSigner{}), testHost, fixedStates{st: testState("7")},
		WithServiceLimitsSink(func(_ context.Context, workID string, l workbridgev1.ServiceLimits) error {
			order = append(order, "limits:"+workID)
			got = append(got, l)
			return sinkErr
		}),
		WithCoreCapabilitiesSink(func(context.Context, string, []string) error {
			order = append(order, "caps")
			return nil
		}))
	if err != nil {
		t.Fatal(err)
	}
	w := testState("7").Work
	if err := b.Register(context.Background(), w); err != nil {
		t.Fatalf("register without limits: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("the sink was called for an answer without limits: %+v", got)
	}
	limits = &workbridgev1.ServiceLimits{CooperatorTurnsPerHour: 3, AnswerWindowMs: 5}
	order = nil
	if err := b.Register(context.Background(), w); err != nil {
		t.Fatalf("register: %v", err)
	}
	if len(got) != 1 || !reflect.DeepEqual(got[0], *limits) || len(order) != 2 || order[0] != "limits:work-1" || order[1] != "caps" {
		t.Fatalf("sink calls %+v, order %v", got, order)
	}
	sinkErr = errors.New("disk full")
	order = nil
	if err := b.Register(context.Background(), w); err == nil || len(order) != 1 {
		t.Fatalf("a failing limits sink confirmed the registration (%v, %v)", err, order)
	}
}

// TestLimitsMatchJudgesTheTurnTimeoutOfAChange (IMPL-071): a turn timeout the change names must be the one Core answered, a
// reset must show as none, and a change that names neither accepts whatever Core holds.
func TestLimitsMatchJudgesTheTurnTimeoutOfAChange(t *testing.T) {
	base := workbridgev1.ServicePolicyChange{CooperatorTurnsPerHour: 60}
	for name, c := range map[string]struct {
		change workbridgev1.ServicePolicyChange
		answer workbridgev1.ServiceLimits
		want   bool
	}{
		"names none, Core holds one": {base, workbridgev1.ServiceLimits{CooperatorTurnsPerHour: 60, TurnTimeoutMs: 600_000}, true},
		"set and answered":           {withTimeout(base, 600_000, false), workbridgev1.ServiceLimits{CooperatorTurnsPerHour: 60, TurnTimeoutMs: 600_000}, true},
		"set, answered another":      {withTimeout(base, 600_000, false), workbridgev1.ServiceLimits{CooperatorTurnsPerHour: 60, TurnTimeoutMs: 300_000}, false},
		"set, answered none":         {withTimeout(base, 600_000, false), workbridgev1.ServiceLimits{CooperatorTurnsPerHour: 60}, false},
		"reset and answered none":    {withTimeout(base, 0, true), workbridgev1.ServiceLimits{CooperatorTurnsPerHour: 60}, true},
		"reset, Core still holds":    {withTimeout(base, 0, true), workbridgev1.ServiceLimits{CooperatorTurnsPerHour: 60, TurnTimeoutMs: 600_000}, false},
	} {
		if got := limitsMatch(&c.answer, c.change); got != c.want {
			t.Errorf("%s: limitsMatch = %v, want %v", name, got, c.want)
		}
	}
}

func withTimeout(c workbridgev1.ServicePolicyChange, ms int64, reset bool) workbridgev1.ServicePolicyChange {
	c.TurnTimeoutMs, c.ResetTurnTimeout = ms, reset
	return c
}
