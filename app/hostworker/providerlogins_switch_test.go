package hostworker_test

import (
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/providerlogins"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// A turn that moves to another login after a limit leaves the last switch in the registry, and the report the owner sees names it with
// the reason (IMPL-084 D-192 §9). The first turn on the default login records no switch.
func TestTheSwitchAfterALimitIsRecordedAndReported(t *testing.T) {
	t.Parallel()
	f := newRouteFixture(t, &ports.ProviderLimitError{ResetAt: time.Unix(0, generation).Add(time.Hour)}, true)
	f.turn(t, "a1")
	if sw := f.reg.Report()[0].LastSwitch; sw != nil {
		t.Fatalf("the first turn recorded a switch: %+v", sw)
	}
	f.turn(t, "a2")
	report := f.reg.Report()
	if len(report) != 1 || report[0].LastSwitch == nil {
		t.Fatalf("report after the switch: %+v", report)
	}
	var def string
	for _, l := range f.reg.Logins("codex") {
		if l.Kind == providerlogins.KindDefault {
			def = l.ID
		}
	}
	sw := report[0].LastSwitch
	if sw.From != def || sw.To != routeWorkLogin || sw.Reason != providerlogins.ReasonLimit || sw.At.IsZero() {
		t.Fatalf("last switch %+v, want the default login to codex-work with reason limit", sw)
	}
}
