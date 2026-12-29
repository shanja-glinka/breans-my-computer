package meetings

import (
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/meetingv1"
)

func TestComputerAdmissionUsesOnlyThePersonalToolBasis(t *testing.T) {
	const base = "https://meet.example.org/call-notes#"
	link := base + strings.Repeat("a", 43)
	pass := strings.Repeat("b", 43)
	parse := func(raw string) (Meeting, error) { return Meeting{Platform: "breans", Link: raw}, nil }
	meeting, _ := parse(link)
	basis := meetingv1.Link{URL: link, ComputerPass: pass}
	scope := meetingv1.PersonalScope("chat", "agent")
	if got, ok := computerAdmission(parse, scope, meeting, basis); !ok || got != base+pass {
		t.Fatal("did not exchange the reference before opening the browser")
	}
	if _, ok := computerAdmission(parse, meetingv1.WorkScope("other"), meeting, basis); ok {
		t.Fatal("unrelated scope")
	}
	for _, invalid := range []meetingv1.Link{{URL: link}, {URL: link, ComputerPass: strings.TrimPrefix(link, base)}, {URL: link + "x", ComputerPass: pass}} {
		if _, ok := computerAdmission(parse, scope, meeting, invalid); ok {
			t.Fatal("admitted without a matching computer credential")
		}
	}
}
